// SPDX-License-Identifier: GPL-3.0-or-later

// Package memberfollow implements the opt-in Space feature that enrolls
// current and future local Space members into verified channels and declared
// sub-Spaces. On Tuwunel this can force local joins; elsewhere it falls back
// to ordinary invitations for local users. Remote users are never invited.
// The effective mode is always reported when the feature is enabled or
// inspected.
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
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

const Key = "member-follow"
const maxAttempts = 5
const remoteEnrollmentBlocked = "remote users are never invited"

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
		Description: "Add local members of a Space and its sub-Spaces to verified channels and declared sub-Spaces. Forced joins on Tuwunel, local invite fallback elsewhere; remote users are never invited.",
		Role:        access.Owner,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	f.wake = make(chan struct{}, 1)
	f.log = host.Bot().Log().With().Str("component", "feature.member_follow").Logger()
	host.Subscribe(events.Subscription{
		Name:    Key,
		Kinds:   events.RoomChangeKinds(),
		Handler: func(context.Context, events.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	if err := host.Command(feature.CommandSpec{
		Name: "enable", Summary: "Enable member enrollment for a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Effect: feature.EffectChange, Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "disable", Summary: "Stop enrolling members (existing memberships stay)",
		Targets: []spaces.Kind{spaces.KindSpace}, Effect: feature.EffectChange, Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "join", Summary: "Join all eligible local Space members, or one specified local user, into every verified channel and declared sub-Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Default: true, Effect: feature.EffectChange,
		Parameters: []feature.Parameter{{Name: "user", Summary: "Optional local user ID or localpart; omit to join all eligible local Space members", Type: feature.ParameterUser}},
		Handler:    f.cmdJoin,
	}); err != nil {
		return err
	}
	return host.Command(feature.CommandSpec{
		Name: "status", Summary: "Show enrollment state and mode",
		Targets: []spaces.Kind{spaces.KindSpace}, Effect: feature.EffectReadOnly, Handler: f.cmdStatus,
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
		return "Forced join mode (Tuwunel homeserver admin API). Local members will be added automatically; remote users are never invited."
	}
	if err != nil {
		return "Invite-only mode (" + err.Error() + "). Butler will invite local members and each must accept; remote users are never invited."
	}
	return "Invite-only mode. Butler will invite local members and each must accept; remote users are never invited."
}

func (f *Feature) cmdEnable(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	f.Wake()
	return feature.Response{Text: fmt.Sprintf("Space member follow enabled for %s.\n%s", c.Target.ID, f.modeText(available, capErr))}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Space member follow disabled for %s. Existing room memberships are unchanged.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	enabled, err := f.host.Enabled(spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	return feature.Response{Text: fmt.Sprintf("Space member follow for %s\nEnabled: %t\nMode: %s", c.Target.ID, enabled, f.modeText(available, capErr))}, nil
}

// cmdJoin joins either one specified user or, when the user argument is
// omitted, all eligible members of the enabled Space and its verified
// sub-Spaces. A specified user does not need to be a Space member. Existing
// bans and explicit leaves are still respected. Only users on Butler's own
// homeserver are eligible. Forced joins are used on Tuwunel; invitations are
// the fallback for local users only. Remote users are never invited.
func (f *Feature) cmdJoin(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	userArg := c.Arguments.String("user")
	if userArg == "" {
		cache := f.spaceCache(ctx, c.Target.ID)
		members := f.eligibleMembers(cache)
		f.enqueueSpaceCache(c.Target.ID, cache)
		f.Wake()
		return feature.Response{Text: fmt.Sprintf("Member-follow join queued for all eligible members in %s\nTargets: %d\nMembers: %d",
			c.Target.ID, len(cache.targets), len(members))}, nil
	}
	userID, ok := matrixid.NormalizeUserID(userArg, matrixid.ServerName(string(f.host.Bot().UserID())))
	if !ok {
		return feature.Response{}, fmt.Errorf("%q is not a valid user ID or localpart", strings.TrimSpace(userArg))
	}
	if userID == f.host.Bot().UserID() {
		return feature.Response{}, fmt.Errorf("cannot join Butler itself")
	}
	if !f.enrollableUser(userID) {
		return feature.Response{}, fmt.Errorf("%s is not on Butler's homeserver; %s", userID, remoteEnrollmentBlocked)
	}
	cache := f.spaceCache(ctx, c.Target.ID)
	targets := cache.sortedTargets()
	if len(targets) == 0 {
		return feature.Response{}, fmt.Errorf("no verified joined channels or sub-Spaces found under %s", c.Target.ID)
	}
	canForce, capErr := f.host.ForcedJoin().Availability(ctx)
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
		log := f.targetLog(c.Target.ID, roomID, userID)
		state, known, err := f.host.Bot().RefreshMember(joinCtx, roomID, userID)
		if err != nil {
			log.Warn().Err(err).Msg("member-follow membership refresh failed")
			failed++
			lastErr = err
			continue
		}
		if known {
			switch state.Membership {
			case event.MembershipJoin:
				log.Debug().Msg("member-follow already joined")
				already++
				continue
			case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
				log.Info().Str("membership", string(state.Membership)).Msg("member-follow target skipped")
				skipped++
				continue
			case event.MembershipInvite:
				if !canForce {
					log.Debug().Msg("member-follow already invited")
					already++
					continue
				}
				alreadyInvited = true
			}
		}
		if canForce {
			if err := f.forceJoin(joinCtx, roomID, userID); err == nil {
				log.Info().Str("mode", "forced").Msg("member-follow enrollment complete")
				forcedJoined++
				continue
			} else if forcedjoin.IsCapabilityError(err) {
				f.host.ForcedJoin().Invalidate()
				canForce = false
				capErr = err
			} else {
				log.Warn().Err(err).Msg("member-follow forced join failed")
				failed++
				lastErr = err
				continue
			}
		}
		if alreadyInvited {
			log.Debug().Msg("member-follow already invited")
			already++
			continue
		}
		if err := f.host.Bot().InviteUser(joinCtx, roomID, userID, "Member-follow join"); err != nil {
			log.Warn().Err(err).Msg("member-follow invite failed")
			failed++
			lastErr = err
			continue
		}
		log.Info().Str("mode", "invite").Msg("member-follow enrollment complete")
		invited++
	}
	mode := "forced join (Tuwunel)"
	if !canForce && capErr != nil {
		mode = "invite fallback (" + capErr.Error() + ")"
	} else if !canForce {
		mode = "invite fallback"
	}
	text := fmt.Sprintf("Member-follow join for %s in %s\nMode: %s\nTargets: %d\nForce-joined: %d\nInvited: %d\nAlready joined/invited: %d\nSkipped (banned/left): %d\nFailed: %d",
		userID, c.Target.ID, mode, len(targets), forcedJoined, invited, already, skipped, failed)
	if lastErr != nil {
		text += "\nLast error: " + lastErr.Error()
	}
	return feature.Response{Text: text}, nil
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
	settings, err := f.host.EnabledSettings()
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
	f.cleanupJobs(ctx, enabled, caches)
}

func (f *Feature) cleanupJobs(ctx context.Context, enabled map[id.RoomID]bool, caches map[id.RoomID]*spaceCache) {
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionMemberJobs, "", "", 10000, 0)
	if err != nil {
		f.log.Debug().Err(err).Msg("failed to load member jobs for cleanup")
		return
	}
	for _, job := range records {
		spaceID := id.RoomID(job.GetString(pb.FieldJobSpaceID))
		roomID := id.RoomID(job.GetString(pb.FieldJobRoomID))
		userID := id.UserID(job.GetString(pb.FieldJobUserID))
		if !f.enrollableUser(userID) {
			f.deleteJob(job, remoteEnrollmentBlocked)
			continue
		}
		cache, ok := caches[spaceID]
		if !enabled[spaceID] || !ok || !cache.targets[roomID] {
			f.deleteJob(job, "space, target or feature is no longer enabled")
			continue
		}
		eligible, err := f.memberOfSpaceTreeLive(ctx, userID, cache)
		if err != nil {
			log := f.jobLog(job)
			log.Warn().Err(err).Msg("member-follow eligibility refresh failed; keeping job")
			continue
		}
		if !eligible {
			f.deleteJob(job, "user is no longer a member of the Space tree")
		}
	}
}

// spaceCache is the followed subtree of an enabled Space: all joined
// sub-Spaces whose joined members are eligible, and all verified target
// channels and declared target sub-Spaces.
type spaceCache struct {
	targets map[id.RoomID]bool
	spaces  []id.RoomID
}

func (c *spaceCache) sortedTargets() []id.RoomID {
	targets := make([]id.RoomID, 0, len(c.targets))
	for roomID := range c.targets {
		targets = append(targets, roomID)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	return targets
}

func (f *Feature) spaceCache(ctx context.Context, spaceID id.RoomID) *spaceCache {
	c := &spaceCache{targets: make(map[id.RoomID]bool)}
	root, ok := f.host.Bot().RoomInfo(spaceID)
	if !ok || !root.IsSpace() || root.Membership != event.MembershipJoin || f.host.Spaces().IsHomeserverAdminRoom(spaceID) {
		return c
	}
	c.spaces = append(c.spaces, spaceID)
	c.targets[spaceID] = true
	f.host.Spaces().Walk(ctx, spaceID, func(item spaces.WalkItem) bool {
		child := item.Child
		if !child.Known || child.Info.Membership != event.MembershipJoin {
			return false
		}
		if !child.Reciprocal && spaces.RequiresReciprocal(child.Info) {
			return false
		}
		if f.host.Spaces().IsHomeserverAdminRoom(child.RoomID) {
			return false
		}
		if child.Info.IsSpace() {
			c.spaces = append(c.spaces, child.RoomID)
		}
		c.targets[child.RoomID] = true
		return child.Info.IsSpace()
	})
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
			if seen[userID] || !f.enrollableUser(userID) {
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

func (f *Feature) memberOfSpaceTreeLive(ctx context.Context, userID id.UserID, cache *spaceCache) (bool, error) {
	if f.memberOfSpaceTree(userID, cache) {
		return true, nil
	}
	for _, spaceID := range cache.spaces {
		state, known, err := f.host.Bot().RefreshMember(ctx, spaceID, userID)
		if err != nil {
			return false, err
		}
		if known && state.Membership == event.MembershipJoin {
			return true, nil
		}
	}
	return false, nil
}

func (f *Feature) enqueueSpaceCache(spaceID id.RoomID, cache *spaceCache) {
	targets := cache.sortedTargets()
	members := f.eligibleMembers(cache)
	existing := make(map[roomUser]struct{})
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionMemberJobs,
		pb.Eq(pb.FieldJobSpaceID, "s"), "", 10000, 0, dbx.Params{"s": string(spaceID)})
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
		pb.Eq(pb.FieldStatus, "pending")+" || "+pb.Eq(pb.FieldStatus, "failed"),
		pb.FieldNextAttemptAt, 500, 0,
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
	spaceID := id.RoomID(job.GetString(pb.FieldJobSpaceID))
	roomID := id.RoomID(job.GetString(pb.FieldJobRoomID))
	userID := id.UserID(job.GetString(pb.FieldJobUserID))
	if !f.enrollableUser(userID) {
		f.deleteJob(job, remoteEnrollmentBlocked)
		return
	}
	enabled, err := f.host.Enabled(spaces.KindSpace, spaceID)
	if err != nil {
		f.retryJob(job, "", err)
		return
	}
	if !enabled {
		f.deleteJob(job, "feature is disabled")
		return
	}
	cache, cached := treeCache[spaceID]
	if !cached {
		cache = f.spaceCache(ctx, spaceID)
		treeCache[spaceID] = cache
	}
	eligible, err := f.memberOfSpaceTreeLive(ctx, userID, cache)
	if err != nil {
		f.retryJob(job, "membership", err)
		return
	}
	if !eligible {
		f.deleteJob(job, "user is no longer a member of the Space tree")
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
	state, known, err := f.host.Bot().RefreshMember(ctx, roomID, userID)
	if err != nil {
		f.retryJob(job, "membership", err)
		return
	}
	alreadyInvited := false
	if known {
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
	if *available {
		err := f.forceJoin(ctx, roomID, userID)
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
	log := f.jobLog(job).With().Int("attempts", attempts).Str("mode", mode).Logger()
	if attempts >= maxAttempts {
		job.Set(pb.FieldStatus, pb.JobSkipped)
		if saveErr := f.host.Bot().App().Save(job); saveErr != nil {
			f.log.Warn().Err(saveErr).Msg("failed to persist member job terminal state")
		}
		log.Warn().Err(err).Msg("member-follow job failed permanently")
		return
	}
	backoff := time.Duration(1<<min(attempts, 8)) * time.Minute
	job.Set(pb.FieldStatus, pb.JobFailed)
	job.Set(pb.FieldNextAttemptAt, time.Now().Add(backoff).UTC())
	if saveErr := f.host.Bot().App().Save(job); saveErr != nil {
		f.log.Warn().Err(saveErr).Msg("failed to persist member job retry")
	}
	log.Warn().Err(err).Dur("retry_in", backoff).Msg("member-follow job failed; retrying")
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
	log := f.jobLog(job)
	switch status {
	case pb.JobDone:
		if reason == "" && job.GetString(pb.FieldJobMode) == "" {
			log.Debug().Msg("member-follow member already joined")
			return
		}
		log.Info().Str("mode", job.GetString(pb.FieldJobMode)).Msg("member-follow enrollment complete")
	case pb.JobSkipped:
		log.Info().Str("reason", reason).Str("mode", job.GetString(pb.FieldJobMode)).Msg("member-follow job skipped")
	}
}

func (f *Feature) deleteJob(job *core.Record, reason string) {
	if err := f.host.Bot().App().Delete(job); err != nil {
		f.log.Debug().Err(err).Str("job_id", job.Id).Msg("failed to delete member job")
		return
	}
	log := f.jobLog(job)
	log.Info().Str("reason", reason).Msg("member-follow job deleted")
}

func (f *Feature) jobLog(job *core.Record) zerolog.Logger {
	return f.memberLog(
		job.GetString(pb.FieldJobSpaceID),
		job.GetString(pb.FieldJobRoomID),
		job.GetString(pb.FieldJobUserID),
	)
}

func (f *Feature) targetLog(spaceID id.RoomID, roomID id.RoomID, userID id.UserID) zerolog.Logger {
	return f.memberLog(string(spaceID), string(roomID), string(userID))
}

func (f *Feature) memberLog(spaceID, roomID, userID string) zerolog.Logger {
	return f.log.With().
		Str("space_id", spaceID).
		Str("room_id", roomID).
		Str("user_id", userID).
		Logger()
}

func (f *Feature) deferJob(job *core.Record, delay time.Duration) {
	job.Set(pb.FieldNextAttemptAt, time.Now().Add(delay).UTC())
	if err := f.host.Bot().App().Save(job); err != nil {
		f.log.Warn().Err(err).Msg("failed to defer member follow job")
	}
}

func (f *Feature) forceJoin(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	if err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, userID); err != nil {
		return err
	}
	state, known, err := f.host.Bot().RefreshMember(ctx, roomID, userID)
	if err != nil {
		return fmt.Errorf("verify forced join of %s in %s: %w", userID, roomID, err)
	}
	if !known {
		return fmt.Errorf("forced join did not add %s to %s", userID, roomID)
	}
	if state.Membership != event.MembershipJoin {
		return fmt.Errorf("forced join left %s with membership %s in %s", userID, state.Membership, roomID)
	}
	return nil
}

func (f *Feature) enrollableUser(userID id.UserID) bool {
	if userID == f.host.Bot().UserID() {
		return false
	}
	server := matrixid.ServerName(string(userID))
	return server != "" && server == matrixid.ServerName(string(f.host.Bot().UserID()))
}
