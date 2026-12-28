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
	"sort"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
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
		Key:         Key,
		Name:        "Space member follow",
		Description: "Add members of a Space and its sub-Spaces to verified channels/sub-Spaces. Forced joins on Tuwunel, invite fallback elsewhere.",
		Role:        access.Owner,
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
	if err := host.Command(feature.CommandSpec{
		Name: "join", Usage: "!butler member-follow [user] [--space <id|alias>]", Summary: "Join all eligible Space members, or one specified user, into every verified channel/sub-Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Default: true, Handler: f.cmdJoin,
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

// cmdJoin joins either one specified user or, when the user argument is
// omitted, all eligible members of the enabled Space and its verified
// sub-Spaces. A specified user does not need to be a Space member. Existing
// bans and explicit leaves are still respected. Forced joins are used on
// Tuwunel for local users; invitations are used as the fallback and for remote
// users.
func (f *Feature) cmdJoin(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	if len(c.Args) > 1 {
		return feature.Response{}, fmt.Errorf("usage: !butler member-follow [user]")
	}
	if len(c.Args) == 0 {
		cache := f.spaceCache(ctx, c.Target.ID)
		members := f.eligibleMembers(cache)
		f.enqueueSpaceCache(c.Target.ID, cache)
		f.Wake()
		return feature.Response{Text: fmt.Sprintf("Member-follow join queued for all eligible members in %s\nTargets: %d\nMembers: %d",
			c.Target.ID, len(cache.targets), len(members))}, nil
	}
	userID, ok := normalizeUserID(c.Args[0], matrix.ServerName(f.host.Bot().UserID()))
	if !ok {
		return feature.Response{}, fmt.Errorf("%q is not a valid user ID or localpart", strings.TrimSpace(c.Args[0]))
	}
	if userID == f.host.Bot().UserID() {
		return feature.Response{}, fmt.Errorf("cannot join Butler itself")
	}
	cache := f.spaceCache(ctx, c.Target.ID)
	if len(cache.targets) == 0 {
		return feature.Response{}, fmt.Errorf("no verified joined channels or sub-Spaces found under %s", c.Target.ID)
	}
	targets := make([]id.RoomID, 0, len(cache.targets))
	for roomID := range cache.targets {
		targets = append(targets, roomID)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	canForce := available && f.localUser(userID)
	joinCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	forcedJoined, invited, already, skipped, failed := 0, 0, 0, 0, 0
	var lastErr error
	for _, roomID := range targets {
		if joinCtx.Err() != nil {
			lastErr = joinCtx.Err()
			failed++
			break
		}
		alreadyInvited := false
		if state, known := f.host.Bot().Member(roomID, userID); known {
			switch state.Membership {
			case event.MembershipJoin:
				already++
				continue
			case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
				skipped++
				continue
			case event.MembershipInvite:
				if !canForce {
					already++
					continue
				}
				alreadyInvited = true
			}
		}
		if canForce {
			if err := f.host.ForcedJoin().JoinLocalUser(joinCtx, roomID, userID); err == nil {
				forcedJoined++
				continue
			} else if forcedjoin.IsCapabilityError(err) {
				f.host.ForcedJoin().Invalidate()
				canForce = false
				capErr = err
			} else {
				failed++
				lastErr = err
				continue
			}
		}
		if alreadyInvited {
			already++
			continue
		}
		if err := f.host.Bot().InviteUser(joinCtx, roomID, userID, "Member-follow join"); err != nil {
			failed++
			lastErr = err
			continue
		}
		invited++
	}
	mode := "forced join (Tuwunel)"
	if !canForce {
		if capErr != nil {
			mode = "invite fallback (" + capErr.Error() + ")"
		} else if !f.localUser(userID) {
			mode = "invite (remote user)"
		} else {
			mode = "invite fallback"
		}
	}
	text := fmt.Sprintf("Member-follow join for %s in %s\nMode: %s\nTargets: %d\nForce-joined: %d\nInvited: %d\nAlready joined/invited: %d\nSkipped (banned/left): %d\nFailed: %d",
		userID, c.Target.ID, mode, len(targets), forcedJoined, invited, already, skipped, failed)
	if lastErr != nil {
		text += "\nLast error: " + lastErr.Error()
	}
	return feature.Response{Text: text}, nil
}

// normalizeUserID accepts a full MXID, an @localpart with the bot's server,
// or a bare localpart. When the server is omitted, the bot's homeserver is
// used. A different explicit server is preserved so remote members who joined
// the Space can also be invited.
func normalizeUserID(raw, botServer string) (id.UserID, bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "@")
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", false
	}
	if idx := strings.Index(raw, ":"); idx >= 0 {
		local, server := raw[:idx], raw[idx+1:]
		if local == "" || server == "" || strings.Contains(local, "@") || strings.Contains(server, " ") {
			return "", false
		}
		return id.UserID("@" + local + ":" + server), true
	}
	if raw == "" || strings.Contains(raw, "@") || botServer == "" {
		return "", false
	}
	return id.UserID("@" + raw + ":" + botServer), true
}

func (f *Feature) run(ctx context.Context) {
	feature.RunWatcher(ctx, f.wake, feature.WatcherOptions{
		Interval: 15 * time.Second,
		Initial:  time.Second,
		Debounce: 300 * time.Millisecond,
	}, func(cycleCtx context.Context) {
		f.reconcile(cycleCtx)
		f.processJobs(cycleCtx)
	})
}

func (f *Feature) reconcile(ctx context.Context) {
	settings, err := f.host.Store().Enabled(Key)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load member-follow settings")
		return
	}
	enabled := make(map[id.RoomID]bool)
	caches := make(map[id.RoomID]*spaceCache)
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace {
			continue
		}
		enabled[st.TargetID] = true
		if ctx.Err() != nil {
			return
		}
		cache := f.spaceCache(ctx, st.TargetID)
		caches[st.TargetID] = cache
		f.enqueueSpaceCache(st.TargetID, cache)
	}
	f.cleanupJobs(enabled, caches)
}

func (f *Feature) cleanupJobs(enabled map[id.RoomID]bool, caches map[id.RoomID]*spaceCache) {
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionMemberJobs, "", "", 10000, 0)
	if err != nil {
		f.log.Debug().Err(err).Msg("failed to load member jobs for cleanup")
		return
	}
	for _, job := range records {
		spaceID := id.RoomID(job.GetString(pb.FieldJobSpaceID))
		roomID := id.RoomID(job.GetString(pb.FieldJobRoomID))
		userID := id.UserID(job.GetString(pb.FieldJobUserID))
		cache, ok := caches[spaceID]
		if !enabled[spaceID] || !ok || !cache.targets[roomID] || !f.memberOfSpaceTree(userID, cache) {
			if err := f.host.Bot().App().Delete(job); err != nil {
				f.log.Debug().Err(err).Str("job_id", job.Id).Msg("failed to delete stale member job")
			}
		}
	}
}

// spaceCache is the verified subtree of an enabled Space: all joined
// sub-Spaces whose joined members are eligible, and all verified target rooms.
type spaceCache struct {
	targets map[id.RoomID]bool
	spaces  []id.RoomID
}

func (f *Feature) spaceCache(ctx context.Context, spaceID id.RoomID) *spaceCache {
	c := &spaceCache{targets: make(map[id.RoomID]bool)}
	nodes := f.host.Spaces().Tree(ctx, spaces.Target{Kind: spaces.KindSpace, ID: spaceID})
	for _, node := range nodes {
		if !node.Verified || !node.Joined {
			continue
		}
		if node.Kind == spaces.KindSpace {
			c.spaces = append(c.spaces, node.RoomID)
		}
		if node.RoomID != spaceID {
			c.targets[node.RoomID] = true
		}
	}
	return c
}

// eligibleMembers returns the union of joined members from the root Space and
// every verified sub-Space. A user who only joined a sub-Space is therefore an
// eligible member of the parent feature as well.
func (f *Feature) eligibleMembers(cache *spaceCache) []id.UserID {
	seen := make(map[id.UserID]bool)
	out := make([]id.UserID, 0)
	for _, spaceID := range cache.spaces {
		for _, userID := range f.host.Bot().JoinedMembers(spaceID) {
			if userID == f.host.Bot().UserID() || seen[userID] {
				continue
			}
			if state, ok := f.host.Bot().Member(spaceID, userID); !ok || state.Membership != event.MembershipJoin {
				continue
			}
			seen[userID] = true
			out = append(out, userID)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (f *Feature) memberOfSpaceTree(userID id.UserID, cache *spaceCache) bool {
	for _, spaceID := range cache.spaces {
		if state, ok := f.host.Bot().Member(spaceID, userID); ok && state.Membership == event.MembershipJoin {
			return true
		}
	}
	return false
}

func (f *Feature) enqueueSpaceCache(spaceID id.RoomID, cache *spaceCache) {
	targets := make([]id.RoomID, 0, len(cache.targets))
	for roomID := range cache.targets {
		targets = append(targets, roomID)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	members := f.eligibleMembers(cache)
	existing := make(map[roomUser]struct{})
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionMemberJobs,
		"space_id = {:s}", "", 10000, 0, dbx.Params{"s": string(spaceID)})
	if err != nil {
		f.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("failed to load member jobs")
		return
	}
	for _, rec := range records {
		existing[roomUser{
			room: id.RoomID(rec.GetString(pb.FieldJobRoomID)),
			user: id.UserID(rec.GetString(pb.FieldJobUserID)),
		}] = struct{}{}
	}
	for _, userID := range members {
		for _, roomID := range targets {
			if _, exists := existing[roomUser{room: roomID, user: userID}]; exists {
				continue
			}
			// Existing membership outcomes are resolved before creating durable work.
			if state, ok := f.host.Bot().Member(roomID, userID); ok {
				switch state.Membership {
				case event.MembershipJoin, event.MembershipBan, event.MembershipLeave, event.MembershipKnock, event.MembershipInvite:
					continue
				}
			}
			f.createJob(spaceID, roomID, userID)
		}
	}
}

type roomUser struct {
	room id.RoomID
	user id.UserID
}

func (f *Feature) createJob(spaceID, roomID id.RoomID, userID id.UserID) {
	app := f.host.Bot().App()
	collection, err := app.FindCollectionByNameOrId(pb.CollectionMemberJobs)
	if err != nil {
		return
	}
	rec := core.NewRecord(collection)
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
		f.log.Warn().Err(err).Msg("failed to load member jobs")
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
	treeCache := make(map[id.RoomID]*spaceCache)
	for _, job := range records {
		if ctx.Err() != nil {
			return
		}
		f.processJob(ctx, job, &available, &capErr, treeCache)
	}
}

func (f *Feature) processJob(ctx context.Context, job *core.Record, available *bool, capErr *error, treeCache map[id.RoomID]*spaceCache) {
	app := f.host.Bot().App()
	spaceID := id.RoomID(job.GetString(pb.FieldJobSpaceID))
	roomID := id.RoomID(job.GetString(pb.FieldJobRoomID))
	userID := id.UserID(job.GetString(pb.FieldJobUserID))
	st, stOK, stErr := f.host.Store().Get(Key, spaces.KindSpace, spaceID)
	if stErr != nil {
		f.retryJob(job, "", stErr)
		return
	}
	if !stOK || !st.Enabled {
		if err := app.Delete(job); err != nil {
			f.log.Debug().Err(err).Str("job_id", job.Id).Msg("failed to delete disabled member job")
		}
		return
	}
	cache, cached := treeCache[spaceID]
	if !cached {
		cache = f.spaceCache(ctx, spaceID)
		treeCache[spaceID] = cache
	}
	if !f.memberOfSpaceTree(userID, cache) {
		if err := app.Delete(job); err != nil {
			f.log.Debug().Err(err).Str("job_id", job.Id).Msg("failed to delete ineligible member job")
		}
		return
	}
	if f.host.Bot().IsQuarantined(roomID) {
		f.deferJob(job, time.Minute)
		return
	}
	targetInfo, targetOK := f.host.Bot().RoomInfo(roomID)
	if !targetOK || !cache.targets[roomID] || targetInfo.Membership != event.MembershipJoin {
		f.deferJob(job, time.Hour)
		return
	}
	alreadyInvited := false
	if state, known := f.host.Bot().Member(roomID, userID); known {
		switch state.Membership {
		case event.MembershipJoin:
			f.finishJob(job, pb.JobDone, "", "")
			return
		case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
			f.finishJob(job, pb.JobSkipped, "user is not eligible: "+string(state.Membership), "")
			return
		case event.MembershipInvite:
			alreadyInvited = true
		}
	}
	if *available && f.localUser(userID) {
		err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, userID)
		if err == nil {
			f.finishJob(job, pb.JobDone, "", "forced")
			return
		}
		if !forcedjoin.IsCapabilityError(err) {
			f.retryJob(job, "forced", err)
			return
		}
		f.host.ForcedJoin().Invalidate()
		*available = false
		*capErr = err
		if alreadyInvited {
			f.finishJob(job, pb.JobSkipped, "user already has an invite", "invite")
			return
		}
	}
	if alreadyInvited {
		f.finishJob(job, pb.JobSkipped, "user already has an invite", "invite")
		return
	}
	if err := f.host.Bot().InviteUser(ctx, roomID, userID, "Space member enrollment"); err != nil {
		f.retryJob(job, "invite", err)
		return
	}
	if !*available && *capErr != nil {
		f.log.Debug().Str("space_id", string(spaceID)).Msg("member follow using invite fallback")
	}
	f.finishJob(job, pb.JobDone, "", "invite")
}

func (f *Feature) retryJob(job *core.Record, mode string, err error) {
	attempts := job.GetInt(pb.FieldAttempts) + 1
	job.Set(pb.FieldAttempts, attempts)
	job.Set(pb.FieldLastError, err.Error())
	job.Set(pb.FieldJobMode, mode)
	// Capability loss should be re-probed, not cached for the full TTL.
	if forcedjoin.IsCapabilityError(err) {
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
}

func (f *Feature) finishJob(job *core.Record, status, reason, mode string) {
	job.Set(pb.FieldStatus, status)
	job.Set(pb.FieldLastError, reason)
	if mode != "" {
		job.Set(pb.FieldJobMode, mode)
	}
	if err := f.host.Bot().App().Save(job); err != nil {
		f.log.Warn().Err(err).Msg("failed to save member job result")
	}
}

func (f *Feature) deferJob(job *core.Record, delay time.Duration) {
	job.Set(pb.FieldNextAttemptAt, time.Now().Add(delay).UTC())
	if err := f.host.Bot().App().Save(job); err != nil {
		f.log.Warn().Err(err).Msg("failed to defer member follow job")
	}
}

func (f *Feature) localUser(userID id.UserID) bool {
	return matrix.ServerName(userID) != "" && matrix.ServerName(userID) == matrix.ServerName(f.host.Bot().UserID())
}
