// SPDX-License-Identifier: GPL-3.0-or-later

// Package memberfollow implements the opt-in Space feature that enrolls all
// current and future Space members into verified channels and sub-Spaces.
// On Tuwunel this can force local joins; elsewhere it falls back to ordinary
// invitations, which users must accept. The effective mode is always reported
// when the feature is enabled or inspected.
package memberfollow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

const Key = "member-follow"
const maxAttempts = 5

type Feature struct {
	host *feature.Host
	wake chan struct{}
	log  zerolog.Logger
}

func New() *Feature { return &Feature{} }

func (f *Feature) Manifest() feature.Manifest {
	return feature.Manifest{
		Key:            Key,
		Name:           "Space member follow",
		Description:    "Add Space members to all verified channels and sub-Spaces. Forced joins on Tuwunel, invite fallback elsewhere.",
		Role:           access.Owner,
		DefaultEnabled: false,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	f.wake = make(chan struct{}, 1)
	f.log = host.Bot().Log().With().Str("component", "feature.member_follow").Logger()
	host.Subscribe(events.Subscription{
		Name:    Key,
		Kinds:   []events.Kind{events.KindState, events.KindMember, events.KindSpaceChild, events.KindRoomUpgrade},
		Handler: func(context.Context, events.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	if err := host.Command(feature.CommandSpec{
		Name: "enable", Usage: "!butler member-follow enable [--space <id|alias>]", Summary: "Enable member enrollment for a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "disable", Usage: "!butler member-follow disable [--space <id|alias>]", Summary: "Stop enrolling members (existing memberships stay)",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	return host.Command(feature.CommandSpec{
		Name: "status", Usage: "!butler member-follow status [--space <id|alias>]", Summary: "Show enrollment state and mode",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdStatus,
	})
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) modeText(available bool, err error) string {
	if available {
		return "Forced join mode (Tuwunel homeserver admin API). Local members will be added automatically."
	}
	if err != nil {
		return "Invite-only mode (" + err.Error() + "). Butler will invite members and each user must accept."
	}
	return "Invite-only mode. Butler will invite members and each user must accept."
}

func (f *Feature) cmdEnable(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	f.Wake()
	return feature.Response{Text: fmt.Sprintf("Space member follow enabled for %s.\n%s", c.Target.ID, f.modeText(available, capErr))}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Space member follow disabled for %s. Existing room memberships are unchanged.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	st, ok, err := f.host.Store().Get(Key, spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	return feature.Response{Text: fmt.Sprintf("Space member follow for %s\nEnabled: %t\nMode: %s", c.Target.ID, ok && st.Enabled, f.modeText(available, capErr))}, nil
}

func (f *Feature) run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	initial := time.NewTimer(time.Second)
	defer initial.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
		case <-ticker.C:
		case <-f.wake:
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
		f.reconcile(ctx)
		f.processJobs(ctx)
	}
}

func (f *Feature) reconcile(ctx context.Context) {
	settings, err := f.host.Store().Enabled(Key)
	if err != nil {
		return
	}
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace || ctx.Err() != nil {
			continue
		}
		f.enqueueSpace(ctx, st.TargetID)
	}
}

func (f *Feature) enqueueSpace(ctx context.Context, spaceID id.RoomID) {
	info, ok := f.host.Bot().RoomInfo(spaceID)
	if !ok || info.Membership != event.MembershipJoin || info.Kind() != "space" {
		return
	}
	nodes := f.host.Spaces().Tree(ctx, spaces.Target{Kind: spaces.KindSpace, ID: spaceID})
	members := f.host.Bot().JoinedMembers(spaceID)
	for _, userID := range members {
		if userID == f.host.Bot().UserID() {
			continue
		}
		if state, ok := f.host.Bot().Member(spaceID, userID); !ok || state.Membership != event.MembershipJoin {
			continue
		}
		for _, node := range nodes {
			if node.RoomID == spaceID || !node.Joined || !node.Verified {
				continue
			}
			f.ensureJob(spaceID, node.RoomID, userID)
		}
	}
}

func (f *Feature) ensureJob(spaceID, roomID id.RoomID, userID id.UserID) {
	app := f.host.Bot().App()
	if _, err := app.FindFirstRecordByFilter(pb.CollectionMemberJobs,
		"space_id = {:s} && room_id = {:r} && user_id = {:u}",
		map[string]any{"s": string(spaceID), "r": string(roomID), "u": string(userID)}); err == nil {
		return
	}
	// Existing membership outcomes are resolved before creating durable work.
	if state, ok := f.host.Bot().Member(roomID, userID); ok {
		switch state.Membership {
		case event.MembershipJoin, event.MembershipBan, event.MembershipLeave, event.MembershipKnock, event.MembershipInvite:
			return
		}
	}
	collection, err := app.FindCollectionByNameOrId(pb.CollectionMemberJobs)
	if err != nil {
		return
	}
	rec := newRecord(collection)
	rec.Set(pb.FieldJobSpaceID, string(spaceID))
	rec.Set(pb.FieldJobRoomID, string(roomID))
	rec.Set(pb.FieldJobUserID, string(userID))
	rec.Set(pb.FieldStatus, pb.JobPending)
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldNextAttemptAt, time.Now().UTC())
	if err := app.Save(rec); err != nil {
		f.log.Debug().Err(err).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("failed to queue member enrollment job")
	}
}

func (f *Feature) processJobs(ctx context.Context) {
	now := time.Now().UTC().Add(time.Second)
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionMemberJobs,
		"status = {:pending} || status = {:failed}", "next_attempt_at", 500, 0,
		map[string]any{"pending": pb.JobPending, "failed": pb.JobFailed})
	if err != nil {
		return
	}
	due := records[:0]
	for _, rec := range records {
		if at := pb.TimeOf(rec, pb.FieldNextAttemptAt); at.IsZero() || !at.After(now) {
			due = append(due, rec)
		}
	}
	records = due
	if len(records) == 0 {
		return
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	treeCache := make(map[id.RoomID]map[id.RoomID]bool)
	for _, job := range records {
		if ctx.Err() != nil {
			return
		}
		f.processJob(ctx, job, available, capErr, treeCache)
	}
}

func (f *Feature) processJob(ctx context.Context, job *coreRecord, available bool, capErr error, treeCache map[id.RoomID]map[id.RoomID]bool) {
	app := f.host.Bot().App()
	spaceID := id.RoomID(job.GetString(pb.FieldJobSpaceID))
	roomID := id.RoomID(job.GetString(pb.FieldJobRoomID))
	userID := id.UserID(job.GetString(pb.FieldJobUserID))
	enabled := false
	if st, ok, _ := f.host.Store().Get(Key, spaces.KindSpace, spaceID); ok && st.Enabled {
		enabled = true
	}
	if !enabled {
		f.deferJob(job, time.Hour)
		return
	}
	if state, ok := f.host.Bot().Member(spaceID, userID); !ok || state.Membership != event.MembershipJoin {
		_ = app.Delete(job)
		return
	}
	if f.host.Bot().IsQuarantined(roomID) {
		f.deferJob(job, time.Minute)
		return
	}
	targets, cached := treeCache[spaceID]
	if !cached {
		targets = make(map[id.RoomID]bool)
		for _, node := range f.host.Spaces().Tree(ctx, spaces.Target{Kind: spaces.KindSpace, ID: spaceID}) {
			if node.Verified && node.Joined && node.RoomID != spaceID {
				targets[node.RoomID] = true
			}
		}
		treeCache[spaceID] = targets
	}
	targetInfo, targetOK := f.host.Bot().RoomInfo(roomID)
	if !targetOK || !targets[roomID] || targetInfo.Membership != event.MembershipJoin {
		f.deferJob(job, time.Hour)
		return
	}
	if state, known := f.host.Bot().Member(roomID, userID); known {
		switch state.Membership {
		case event.MembershipJoin:
			f.finishJob(job, pb.JobDone, "", "")
			return
		case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
			f.finishJob(job, pb.JobSkipped, "user is not eligible: "+string(state.Membership), "")
			return
		case event.MembershipInvite:
			if available && f.localUser(userID) {
				// A forced join can convert an existing invite. Otherwise leave
				// the pending invitation untouched.
			} else {
				f.finishJob(job, pb.JobSkipped, "user already has an invite", "invite")
				return
			}
		}
	}
	if available && f.localUser(userID) {
		if err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, userID); err != nil {
			f.retryJob(ctx, job, "forced", err)
			return
		}
		f.finishJob(job, pb.JobDone, "", "forced")
		return
	}
	if err := f.host.Bot().InviteUser(ctx, roomID, userID, "Space member enrollment"); err != nil {
		f.retryJob(ctx, job, "invite", err)
		return
	}
	if !available && capErr != nil {
		f.log.Debug().Str("space_id", string(spaceID)).Msg("member follow using invite fallback")
	}
	f.finishJob(job, pb.JobDone, "", "invite")
}

func (f *Feature) retryJob(ctx context.Context, job *coreRecord, mode string, err error) {
	attempts := job.GetInt(pb.FieldAttempts) + 1
	job.Set(pb.FieldAttempts, attempts)
	job.Set(pb.FieldLastError, err.Error())
	job.Set(pb.FieldJobMode, mode)
	// Capability loss should be re-probed, not cached for the full TTL.
	if isCapabilityError(err) {
		f.host.ForcedJoin().Invalidate()
	}
	if attempts >= maxAttempts {
		job.Set(pb.FieldStatus, pb.JobSkipped)
		if saveErr := f.host.Bot().App().Save(job); saveErr != nil {
			f.log.Warn().Err(saveErr).Msg("failed to persist member job terminal state")
		}
		return
	}
	backoff := time.Duration(1<<min(attempts, 8)) * time.Minute
	job.Set(pb.FieldStatus, pb.JobFailed)
	job.Set(pb.FieldNextAttemptAt, time.Now().Add(backoff).UTC())
	if saveErr := f.host.Bot().App().Save(job); saveErr != nil {
		f.log.Warn().Err(saveErr).Msg("failed to persist member job retry")
	}
	_ = ctx
}

func isCapabilityError(err error) bool {
	return strings.Contains(err.Error(), forcedjoin.ErrNotServerAdmin.Error()) ||
		strings.Contains(err.Error(), forcedjoin.ErrUnsupported.Error())
}

func (f *Feature) finishJob(job *coreRecord, status, reason, mode string) {
	job.Set(pb.FieldStatus, status)
	job.Set(pb.FieldLastError, reason)
	if mode != "" {
		job.Set(pb.FieldJobMode, mode)
	}
	if err := f.host.Bot().App().Save(job); err != nil {
		f.log.Warn().Err(err).Msg("failed to save member job result")
	}
}

func (f *Feature) deferJob(job *coreRecord, delay time.Duration) {
	job.Set(pb.FieldNextAttemptAt, time.Now().Add(delay).UTC())
	_ = f.host.Bot().App().Save(job)
}

func (f *Feature) localUser(userID id.UserID) bool {
	return domain(userID) != "" && domain(userID) == domain(f.host.Bot().UserID())
}

func domain(mxid any) string {
	s := fmt.Sprint(mxid)
	idx := strings.LastIndex(s, ":")
	if idx < 0 || idx == len(s)-1 {
		return ""
	}
	return s[idx+1:]
}
