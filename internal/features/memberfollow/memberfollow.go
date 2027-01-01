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
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const Key = "member-follow"
const maxAttempts = 5
const remoteEnrollmentBlocked = "remote users are never invited"

type Feature struct {
	host *framework.Host
	wake chan struct{}
	log  zerolog.Logger

	markerMu    sync.Mutex
	publicCalls map[id.RoomID]bool
}

func New() *Feature {
	return &Feature{publicCalls: make(map[id.RoomID]bool)}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Space member follow",
		Description: "Add local members of a Space and its sub-Spaces to verified channels and declared sub-Spaces (private temporary rooms are excluded). Forced joins on Tuwunel, local invite fallback elsewhere; remote users are never invited.",
		Role:        framework.Owner,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	f.wake = make(chan struct{}, 1)
	f.log = host.Log()
	if err := host.CommandGroup(framework.CommandGroupSpec{Path: []string{"space", "member"}, Summary: "Enroll Space members in channels and sub-Spaces", Order: 50}); err != nil {
		return err
	}
	host.Subscribe(framework.Subscription{
		Name:    Key,
		Kinds:   framework.RoomChangeKinds(),
		Handler: func(context.Context, framework.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "member"}, Order: 10,
		Name:       "enable",
		Confirm:    "enable member enrollment in {target}",
		DirectOnly: true, Applicable: f.host.EnabledSpaceApplicability(false), Summary: "Enable member enrollment for a Space",
		Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
		Model: &framework.ModelHint{
			Name: "members_enable", Description: "Automatically add or invite local Space members into the Space's verified channels and sub-Spaces.",
			Examples: []string{"auto-enroll members in this Space", "enable member enrollment"},
		},
		Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "member"}, Order: 20,
		Name:       "disable",
		Confirm:    "disable member enrollment in {target}",
		DirectOnly: true, Applicable: f.host.EnabledSpaceApplicability(true), Summary: "Stop enrolling members (existing memberships stay)",
		Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
		Model: &framework.ModelHint{
			Name: "members_disable", Description: "Stop automatically enrolling Space members; existing memberships stay.",
			Examples: []string{"disable auto-enrollment"},
		},
		Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "member"}, Order: 30,
		Name:       "join",
		Confirm:    "add Space members to channels in {target}",
		DirectOnly: true, Applicable: f.host.EnabledSpaceApplicability(true), Summary: "Join all eligible local Space members, or one specified local user, into every verified channel and declared sub-Space",
		Targets: []framework.Kind{framework.KindSpace}, Default: true, Effect: framework.EffectChange,
		Model: &framework.ModelHint{
			Name: "members_join", Description: "Add or invite eligible local Space members into the Space's channels and sub-Spaces, optionally only one member.",
			Examples: []string{"add all members to the channels", "add alice to this Space's rooms"},
		},
		Parameters: []framework.Parameter{{
			Name: "user", Summary: "Optional local user ID or localpart; omit to join all eligible local Space members",
			ModelSummary: "Optional one Space member to add, as a username or user ID; omit to add all eligible members.",
			Type:         framework.ParameterUser,
		}},
		Handler: f.cmdJoin,
	}); err != nil {
		return err
	}
	return host.Command(framework.CommandSpec{
		Group: []string{"space", "member"}, Order: 40,
		Name:       "status",
		DirectOnly: true, HiddenFromChat: true, Summary: "Show enrollment state and mode",
		Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectReadOnly,
		Handler: f.cmdStatus,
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

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(framework.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	available, capErr := f.host.Members().ForcedJoinAvailable(ctx)
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Space member follow enabled for %s.\n%s", f.host.TargetLabel(c.Target), f.modeText(available, capErr))}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(framework.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Space member follow disabled for %s. Existing room memberships are unchanged.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	enabled, err := f.host.Enabled(framework.KindSpace, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	available, capErr := f.host.Members().ForcedJoinAvailable(ctx)
	return framework.Response{Text: fmt.Sprintf("Space member follow for %s\nEnabled: %t\nMode: %s", f.host.TargetLabel(c.Target), enabled, f.modeText(available, capErr))}, nil
}

// cmdJoin joins either one specified user or, when the user argument is
// omitted, all eligible members of the enabled Space and its verified
// sub-Spaces. A specified user does not need to be a Space member. Existing
// bans and explicit leaves are still respected. Only users on Butler's own
// homeserver are eligible. Forced joins are used on Tuwunel; invitations are
// the fallback for local users only. Remote users are never invited.
func (f *Feature) cmdJoin(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	enabled, err := f.host.Enabled(framework.KindSpace, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if !enabled {
		return framework.Response{}, errors.New("enable member follow for this Space first")
	}
	userArg := c.Arguments.String("user")
	if userArg == "" {
		cache := f.spaceCache(ctx, c.Target.ID)
		members := f.eligibleMembers(cache)
		if !cache.complete {
			return framework.Response{}, errors.New("the Space hierarchy is incomplete; try again when Matrix state is fully available")
		}
		queued, total, queueErr := f.enqueueSpaceCache(ctx, c.Target.ID, cache)
		f.Wake()
		text := fmt.Sprintf("Member-follow join queued for all eligible members in %s\nTargets: %d\nMembers: %d\nNewly queued: %d of %d",
			f.host.TargetLabel(c.Target), len(cache.targets), len(members), queued, total)
		if queueErr != nil {
			text += "\nSome jobs could not be queued: " + queueErr.Error()
		}
		return framework.Response{Text: text}, nil
	}
	userID, ok := framework.NormalizeUserID(userArg, string(f.host.UserID()))
	if !ok {
		return framework.Response{}, fmt.Errorf("%q is not a valid user ID or localpart", strings.TrimSpace(userArg))
	}
	if userID == f.host.UserID() {
		return framework.Response{}, fmt.Errorf("cannot join Butler itself")
	}
	if f.host.IsProtectedUser(userID) {
		return framework.Response{}, fmt.Errorf("%s is a protected server account and cannot be enrolled", userID)
	}
	if !f.enrollableUser(userID) {
		return framework.Response{}, fmt.Errorf("%s is not on Butler's homeserver; %s", userID, remoteEnrollmentBlocked)
	}
	cache := f.spaceCache(ctx, c.Target.ID)
	targets := cache.sortedTargets()
	if len(targets) == 0 {
		return framework.Response{}, fmt.Errorf("no verified joined channels or sub-Spaces found under %s", f.host.TargetLabel(c.Target))
	}
	canForce, capErr := f.host.Members().ForcedJoinAvailable(ctx)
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
		placementAllowed, restrictionErr := f.host.Moderation().AutoPlacementAllowed(joinCtx, roomID, userID)
		if restrictionErr != nil {
			log.Warn().Err(restrictionErr).Msg("member-follow moderation restriction check failed")
			failed++
			lastErr = restrictionErr
			continue
		}
		if !placementAllowed {
			log.Info().Msg("member-follow skipped by moderation restriction")
			skipped++
			continue
		}
		state, known, err := f.host.Rooms().RefreshMember(joinCtx, roomID, userID)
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
			} else if f.host.Members().IsCapabilityError(err) {
				f.host.Members().InvalidateForcedJoin()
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
		if err := f.host.Actions().Invite(joinCtx, roomID, userID, "Member-follow join"); err != nil {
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
		userID, f.host.TargetLabel(c.Target), mode, len(targets), forcedJoined, invited, already, skipped, failed)
	if lastErr != nil {
		text += "\nLast error: " + lastErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) run(ctx context.Context) {
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: 15 * time.Second,
		Initial:  time.Second,
		Debounce: 300 * time.Millisecond,
	}, func(cycleCtx context.Context) {
		if !f.host.Ready() {
			return
		}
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
		if st.TargetType != framework.KindSpace {
			continue
		}
		enabled[st.TargetID] = true
		if ctx.Err() != nil {
			return
		}
		cache := f.spaceCache(ctx, st.TargetID)
		caches[st.TargetID] = cache
		if cache.complete {
			_, _, _ = f.enqueueSpaceCache(ctx, st.TargetID, cache)
		}
	}
	f.cleanupJobs(ctx, enabled, caches)
}

func (f *Feature) cleanupJobs(ctx context.Context, enabled map[id.RoomID]bool, caches map[id.RoomID]*spaceCache) {
	jobs, err := f.jobs().List(ctx)
	if err != nil {
		f.log.Debug().Err(err).Msg("failed to load member jobs for cleanup")
		return
	}
	for _, job := range jobs {
		data, ok := jobPayload(job)
		if !ok {
			f.deleteJob(ctx, job, "job payload is invalid")
			continue
		}
		spaceID := id.RoomID(data.SpaceID)
		roomID := id.RoomID(data.RoomID)
		userID := id.UserID(data.UserID)
		if !f.enrollableUser(userID) {
			f.deleteJob(ctx, job, remoteEnrollmentBlocked)
			continue
		}
		cache, ok := caches[spaceID]
		if !enabled[spaceID] {
			f.deleteJob(ctx, job, "space or feature is no longer enabled")
			continue
		}
		if !ok || !cache.complete {
			// Unavailable or truncated hierarchy is not proof that the target
			// disappeared; keep the obligation for the next complete scan.
			continue
		}
		if !cache.targets[roomID] {
			if cache.unverified {
				if info, ok := f.host.Rooms().Info(roomID); !ok || info.Membership != event.MembershipJoin {
					// An untraversed child may hide this target; keep the job
					// until the hierarchy is fully verifiable.
					continue
				}
			}
			f.deleteJob(ctx, job, "target is no longer enabled")
			continue
		}
		eligible, err := f.memberOfSpaceTreeLive(ctx, userID, cache)
		if err != nil {
			log := f.jobLog(job)
			log.Warn().Err(err).Msg("member-follow eligibility refresh failed; keeping job")
			continue
		}
		if !eligible {
			f.deleteJob(ctx, job, "user is no longer a member of the Space tree")
		}
	}
}

// spaceCache is the followed subtree of an enabled Space: all joined
// sub-Spaces whose joined members are eligible, and all verified target
// channels and declared target sub-Spaces.
type spaceCache struct {
	targets    map[id.RoomID]bool
	spaces     []id.RoomID
	complete   bool
	unverified bool
}

func (c *spaceCache) sortedTargets() []id.RoomID {
	targets := make([]id.RoomID, 0, len(c.targets))
	for roomID := range c.targets {
		targets = append(targets, roomID)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i] < targets[j] })
	return targets
}

func (f *Feature) cachedPublicCall(roomID id.RoomID) (bool, bool) {
	f.markerMu.Lock()
	defer f.markerMu.Unlock()
	if f.publicCalls == nil {
		return false, false
	}
	value, ok := f.publicCalls[roomID]
	return value, ok
}

func (f *Feature) cachePublicCall(roomID id.RoomID, public bool) {
	f.markerMu.Lock()
	defer f.markerMu.Unlock()
	if f.publicCalls == nil || len(f.publicCalls) >= 4096 {
		f.publicCalls = make(map[id.RoomID]bool)
	}
	f.publicCalls[roomID] = public
}

func (f *Feature) spaceCache(ctx context.Context, spaceID id.RoomID) *spaceCache {
	c := &spaceCache{targets: make(map[id.RoomID]bool)}
	root, ok := f.host.Rooms().Info(spaceID)
	if !ok || !root.IsSpace() || root.Membership != event.MembershipJoin || f.host.Rooms().Protected(spaceID) {
		return c
	}
	c.spaces = append(c.spaces, spaceID)
	c.targets[spaceID] = true
	unverified := false
	walkComplete := f.host.Spaces().Walk(ctx, spaceID, func(item framework.WalkItem) bool {
		child := item.Child
		if !child.Known {
			unverified = true
			return false
		}
		if child.Info.Membership != event.MembershipJoin {
			return false
		}
		if !child.Reciprocal && framework.RequiresReciprocal(child.Info) {
			return false
		}
		if f.host.Rooms().Protected(child.RoomID) {
			return false
		}
		// Private Butler-managed temporary rooms are invite-managed and must
		// never be auto-enrolled with every Space member. Public temporary
		// rooms remain target channels so member-follow can enroll current and
		// future Space members. Permanent call rooms are always eligible.
		if child.Info.Kind() == framework.RoomTypeCall {
			public, cached := f.cachedPublicCall(child.RoomID)
			if !cached {
				content, marked, err := f.host.Rooms().StateEvent(ctx, child.RoomID, framework.TemporaryRoomMarkerType, "")
				if err != nil {
					f.log.Debug().Err(err).Str("room_id", string(child.RoomID)).Msg("deferring temporary-room check; skipping call room")
					return false
				}
				public = true
				if marked {
					marker, valid := framework.ParseTemporaryRoomMarker(content)
					if !valid || !marker.Public() {
						public = false
					}
				}
				f.cachePublicCall(child.RoomID, public)
			}
			if !public {
				return false
			}
		}
		if child.Info.IsSpace() {
			c.spaces = append(c.spaces, child.RoomID)
		}
		c.targets[child.RoomID] = true
		return child.Info.IsSpace()
	})
	c.complete = walkComplete
	c.unverified = unverified
	return c
}

// eligibleMembers returns the union of joined members from the root Space and
// every verified sub-Space. A user who only joined a sub-Space is therefore an
// eligible member of the parent feature as well.
func (f *Feature) eligibleMembers(cache *spaceCache) []id.UserID {
	seen := make(map[id.UserID]bool)
	out := make([]id.UserID, 0)
	for _, spaceID := range cache.spaces {
		for _, userID := range f.host.Rooms().JoinedMembers(spaceID) {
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
		if state, ok := f.host.Rooms().Member(spaceID, userID); ok && state.Membership == event.MembershipJoin {
			return true
		}
	}
	return false
}

func (f *Feature) memberOfSpaceTreeLive(ctx context.Context, userID id.UserID, cache *spaceCache) (bool, error) {
	for _, spaceID := range cache.spaces {
		state, known, err := f.host.Rooms().RefreshMember(ctx, spaceID, userID)
		if err != nil {
			return false, err
		}
		if known && state.Membership == event.MembershipJoin {
			return true, nil
		}
	}
	return false, nil
}

const jobsQueue = "enrollment"

type enrollmentJob struct {
	SpaceID string `json:"space_id"`
	RoomID  string `json:"room_id"`
	UserID  string `json:"user_id"`
}

type enrollmentResult struct {
	Mode string `json:"mode,omitempty"`
}

func (f *Feature) jobs() *framework.JobQueue { return f.host.Jobs(jobsQueue) }

func jobPayload(job framework.Job) (enrollmentJob, bool) {
	var data enrollmentJob
	if err := job.DecodePayload(&data); err != nil || data.SpaceID == "" || data.RoomID == "" || data.UserID == "" {
		return enrollmentJob{}, false
	}
	return data, true
}

func jobResultMode(job framework.Job) string {
	var result enrollmentResult
	_ = job.DecodeResult(&result)
	return result.Mode
}

func (f *Feature) enqueueSpaceCache(ctx context.Context, spaceID id.RoomID, cache *spaceCache) (queued, total int, err error) {
	targets := cache.sortedTargets()
	members := f.eligibleMembers(cache)
	existing := make(map[roomUser]struct{})
	jobs, err := f.jobs().List(ctx)
	if err != nil {
		f.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("failed to load member jobs")
		return 0, 0, err
	}
	for _, job := range jobs {
		data, ok := jobPayload(job)
		if !ok || data.SpaceID != string(spaceID) {
			continue
		}
		existing[roomUser{room: id.RoomID(data.RoomID), user: id.UserID(data.UserID)}] = struct{}{}
	}
	var firstErr error
	for _, userID := range members {
		for _, roomID := range targets {
			total++
			if _, exists := existing[roomUser{room: roomID, user: userID}]; exists {
				continue
			}
			created, err := f.enqueueJob(ctx, spaceID, roomID, userID)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if created {
				queued++
			}
		}
	}
	return queued, total, firstErr
}

type roomUser struct {
	room id.RoomID
	user id.UserID
}

func (f *Feature) enqueueJob(ctx context.Context, spaceID, roomID id.RoomID, userID id.UserID) (bool, error) {
	key := string(spaceID) + "|" + string(roomID) + "|" + string(userID)
	created, err := f.jobs().Enqueue(ctx, key, enrollmentJob{
		SpaceID: string(spaceID), RoomID: string(roomID), UserID: string(userID),
	}, 0)
	if err != nil {
		f.log.Debug().Err(err).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("failed to queue member enrollment job")
	}
	return created, err
}

func (f *Feature) processJobs(ctx context.Context) {
	if !f.host.Ready() {
		return
	}
	jobs, err := f.jobs().ClaimDue(ctx, time.Now().UTC(), 500, 10*time.Minute)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load member jobs")
		return
	}
	if len(jobs) == 0 {
		return
	}
	available, capErr := f.host.Members().ForcedJoinAvailable(ctx)
	treeCache := make(map[id.RoomID]*spaceCache)
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		f.processJob(ctx, job, &available, &capErr, treeCache)
	}
}

func (f *Feature) processJob(ctx context.Context, job framework.Job, available *bool, capErr *error, treeCache map[id.RoomID]*spaceCache) {
	data, ok := jobPayload(job)
	if !ok {
		f.deleteJob(ctx, job, "job payload is invalid")
		return
	}
	spaceID := id.RoomID(data.SpaceID)
	roomID := id.RoomID(data.RoomID)
	userID := id.UserID(data.UserID)
	if !f.enrollableUser(userID) {
		f.deleteJob(ctx, job, remoteEnrollmentBlocked)
		return
	}
	enabled, err := f.host.Enabled(framework.KindSpace, spaceID)
	if err != nil {
		f.retryJob(ctx, job, "", err)
		return
	}
	if !enabled {
		f.deleteJob(ctx, job, "feature is disabled")
		return
	}
	cache, cached := treeCache[spaceID]
	if !cached {
		cache = f.spaceCache(ctx, spaceID)
		treeCache[spaceID] = cache
	}
	eligible, err := f.memberOfSpaceTreeLive(ctx, userID, cache)
	if err != nil {
		f.retryJob(ctx, job, "membership", err)
		return
	}
	if !eligible {
		f.deleteJob(ctx, job, "user is no longer a member of the Space tree")
		return
	}
	placementAllowed, restrictionErr := f.host.Moderation().AutoPlacementAllowed(ctx, roomID, userID)
	if restrictionErr != nil {
		f.retryJob(ctx, job, "moderation restriction", restrictionErr)
		return
	}
	if !placementAllowed {
		f.finishJob(ctx, job, framework.JobSkipped, "a moderation kick restriction applies", "")
		return
	}
	if f.host.Rooms().Quarantined(roomID) {
		f.deferJob(ctx, job, time.Minute)
		return
	}
	targetInfo, targetOK := f.host.Rooms().Info(roomID)
	if !targetOK || !cache.targets[roomID] || targetInfo.Membership != event.MembershipJoin {
		f.deferJob(ctx, job, time.Hour)
		return
	}
	state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
	if err != nil {
		f.retryJob(ctx, job, "membership", err)
		return
	}
	alreadyInvited := false
	if known {
		switch state.Membership {
		case event.MembershipJoin:
			f.finishJob(ctx, job, framework.JobDone, "", "")
			return
		case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
			f.finishJob(ctx, job, framework.JobSkipped, "user is not eligible: "+string(state.Membership), "")
			return
		case event.MembershipInvite:
			alreadyInvited = true
		}
	}
	if *available {
		err := f.forceJoin(ctx, roomID, userID)
		if err == nil {
			f.finishJob(ctx, job, framework.JobDone, "", "forced")
			return
		}
		if !f.host.Members().IsCapabilityError(err) {
			f.retryJob(ctx, job, "forced", err)
			return
		}
		f.host.Members().InvalidateForcedJoin()
		*available = false
		*capErr = err
		if alreadyInvited {
			f.finishJob(ctx, job, framework.JobSkipped, "user already has an invite", "invite")
			return
		}
	}
	if alreadyInvited {
		f.finishJob(ctx, job, framework.JobSkipped, "user already has an invite", "invite")
		return
	}
	if err := f.host.Actions().Invite(ctx, roomID, userID, "Space member enrollment"); err != nil {
		f.retryJob(ctx, job, "invite", err)
		return
	}
	if !*available && *capErr != nil {
		f.log.Debug().Str("space_id", string(spaceID)).Msg("member follow using invite fallback")
	}
	f.finishJob(ctx, job, framework.JobDone, "", "invite")
}

func (f *Feature) retryJob(ctx context.Context, job framework.Job, mode string, err error) {
	attempts := job.Attempts + 1
	job.Attempts = attempts
	job.LastError = err.Error()
	job.Result = marshalResult(enrollmentResult{Mode: mode})
	if f.host.Members().IsCapabilityError(err) {
		f.host.Members().InvalidateForcedJoin()
	}
	log := f.jobLog(job).With().Int("attempts", attempts).Str("mode", mode).Logger()
	if attempts >= maxAttempts {
		if delErr := f.jobs().Delete(ctx, job.ID); delErr != nil {
			f.log.Warn().Err(delErr).Msg("failed to settle member job after permanent failure")
		}
		log.Warn().Err(err).Msg("member-follow job failed permanently")
		return
	}
	backoff := time.Duration(1<<min(attempts, 8)) * time.Minute
	job.Status = framework.JobFailed
	job.NextAttemptAt = time.Now().Add(backoff).UTC()
	if saveErr := f.jobs().Save(ctx, job); saveErr != nil {
		f.log.Warn().Err(saveErr).Msg("failed to persist member job retry")
	}
	log.Warn().Err(err).Dur("retry_in", backoff).Msg("member-follow job failed; retrying")
}

func marshalResult(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func (f *Feature) finishJob(ctx context.Context, job framework.Job, status, reason, mode string) {
	job.Status = status
	job.LastError = reason
	if mode != "" {
		job.Result = marshalResult(enrollmentResult{Mode: mode})
	}
	if err := f.jobs().Settle(ctx, job.ID); err != nil {
		f.log.Warn().Err(err).Msg("failed to settle member job")
	}
	log := f.jobLog(job)
	switch status {
	case framework.JobDone:
		if reason == "" && jobResultMode(job) == "" {
			log.Debug().Msg("member-follow member already joined")
			return
		}
		log.Info().Str("mode", jobResultMode(job)).Msg("member-follow enrollment complete")
	case framework.JobSkipped:
		log.Info().Str("reason", reason).Str("mode", jobResultMode(job)).Msg("member-follow job skipped")
	}
}

func (f *Feature) deleteJob(ctx context.Context, job framework.Job, reason string) {
	if err := f.jobs().Delete(ctx, job.ID); err != nil {
		f.log.Debug().Err(err).Str("job_id", job.ID).Msg("failed to delete member job")
		return
	}
	log := f.jobLog(job)
	log.Info().Str("reason", reason).Msg("member-follow job deleted")
}

func (f *Feature) jobLog(job framework.Job) zerolog.Logger {
	data, _ := jobPayload(job)
	return f.memberLog(data.SpaceID, data.RoomID, data.UserID)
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

func (f *Feature) deferJob(ctx context.Context, job framework.Job, delay time.Duration) {
	job.NextAttemptAt = time.Now().Add(delay).UTC()
	if err := f.jobs().Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Msg("failed to defer member follow job")
	}
}

func (f *Feature) forceJoin(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	if err := f.host.Members().JoinLocalUser(ctx, roomID, userID); err != nil {
		return err
	}
	state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
	if err != nil {
		return fmt.Errorf("verify forced join of %s in %s: %w", userID, f.host.Label(framework.KindRoom, roomID), err)
	}
	if !known {
		return fmt.Errorf("forced join did not add %s to %s", userID, f.host.Label(framework.KindRoom, roomID))
	}
	if state.Membership != event.MembershipJoin {
		return fmt.Errorf("forced join left %s with membership %s in %s", userID, state.Membership, f.host.Label(framework.KindRoom, roomID))
	}
	return nil
}

func (f *Feature) enrollableUser(userID id.UserID) bool {
	if userID == f.host.UserID() || f.host.IsProtectedUser(userID) {
		return false
	}
	server := framework.ServerName(string(userID))
	return server != "" && server == framework.ServerName(string(f.host.UserID()))
}
