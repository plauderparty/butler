// SPDX-License-Identifier: GPL-3.0-or-later

// Package botfollow implements the opt-in Space feature that keeps Butler in
// the channels and sub-Spaces of a Space. It records which memberships it
// created so removing or deleting a channel does not evict rooms Butler was
// independently invited to.
package botfollow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key                = "bot-follow"
	reasonNoVia        = "Space child has no via servers"
	reasonUnresolvable = "Space child room is unknown to the homeserver"
)

type Feature struct {
	host    *framework.Host
	wake    chan struct{}
	log     zerolog.Logger
	retries *retryTracker
	reasons *reasonTracker
}

func New() *Feature {
	return &Feature{retries: newRetryTracker(), reasons: newReasonTracker()}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Bot space follow",
		Description: "Automatically join Butler to new channels and sub-Spaces, and leave removed or deleted managed rooms.",
		Role:        framework.Owner,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	f.wake = make(chan struct{}, 1)
	f.log = host.Log()
	if err := host.CommandGroup(framework.CommandGroupSpec{Path: []string{"space", "bot"}, Summary: "Automatically follow new Space children", Order: 40}); err != nil {
		return err
	}
	host.Subscribe(framework.Subscription{
		Name:    Key,
		Kinds:   framework.RoomChangeKinds(),
		Handler: func(context.Context, framework.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "bot"}, Order: 10,
		Name:       "enable",
		Confirm:    "enable bot follow for {target}",
		DirectOnly: true, Applicable: f.host.EnabledSpaceApplicability(false), Summary: "Enable automatic bot membership following for a Space",
		Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
		Model: &framework.ModelHint{
			Name: "follow_enable", Description: "Enable automatic bot following for a Space: Butler joins new channels and sub-Spaces and leaves removed ones.",
			Examples: []string{"follow new rooms in this Space", "enable bot follow"},
		},
		Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "bot"}, Order: 20,
		Name:       "disable",
		Confirm:    "disable bot follow for {target}",
		DirectOnly: true, Applicable: f.host.EnabledSpaceApplicability(true), Summary: "Stop following future changes (existing rooms stay joined)",
		Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
		Model: &framework.ModelHint{
			Name: "follow_disable", Description: "Disable automatic bot following for a Space; existing joined rooms stay joined.",
			Examples: []string{"stop following new rooms"},
		},
		Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	return host.Command(framework.CommandSpec{
		Group: []string{"space", "bot"}, Order: 30,
		Name:       "status",
		DirectOnly: true, HiddenFromChat: true, Summary: "Show follow state and join capability",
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

func (f *Feature) run(ctx context.Context) {
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: time.Minute,
		Initial:  time.Second,
		Debounce: 300 * time.Millisecond,
	}, func(cycleCtx context.Context) {
		if !f.host.Ready() {
			return
		}
		f.reconcile(cycleCtx)
	})
}

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(framework.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	available, err := f.host.Members().ForcedJoinAvailable(ctx)
	mode := "Public and restricted channels will be joined automatically; invite-only/private channels remain unjoined until their owner invites Butler."
	if available {
		mode = "Forced joins are available on this Tuwunel homeserver; private channels and sub-Spaces can also be joined automatically."
	} else if err != nil {
		mode = "Forced joins are unavailable (" + err.Error() + "); Butler will join public/restricted rooms and leave private rooms for an owner invite."
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Bot space follow enabled for %s. %s", f.host.TargetLabel(c.Target), mode)}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(framework.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Bot space follow disabled for %s. Existing room memberships are unchanged.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	enabled, err := f.host.Enabled(framework.KindSpace, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	available, capErr := f.host.Members().ForcedJoinAvailable(ctx)
	capability := "unavailable (" + capErrText(capErr) + ")"
	if available {
		capability = "forced joins available (Tuwunel)"
	}
	records, err := f.recordsForSpace(c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	claimed := 0
	for _, rec := range records {
		if rec.claimed {
			claimed++
		}
	}
	text := fmt.Sprintf("Bot space follow for %s\nEnabled: %t\nJoin capability: %s\nManaged rooms: %d",
		f.host.TargetLabel(c.Target), enabled, capability, claimed)
	unresolved := f.retries.UnresolvedForSpace(c.Target.ID)
	if len(unresolved) > 0 {
		text += fmt.Sprintf("\nUnresolved children: %d", len(unresolved))
		const maxUnresolved = 10
		for i, child := range unresolved {
			if i >= maxUnresolved {
				text += fmt.Sprintf("\n- ... and %d more", len(unresolved)-maxUnresolved)
				break
			}
			via := "none"
			if len(child.Via) > 0 {
				via = strings.Join(child.Via, ", ")
			}
			parent := child.ParentID
			if parent == "" {
				parent = c.Target.ID
			}
			text += fmt.Sprintf("\n- %s in %s (via: %s)",
				f.host.Label(framework.KindRoom, child.RoomID),
				f.host.Label(framework.KindSpace, parent), via)
		}
	}
	return framework.Response{Text: text}, nil
}

func capErrText(err error) string {
	if err == nil {
		return "not checked"
	}
	return err.Error()
}

func (f *Feature) reconcile(ctx context.Context) {
	settings, err := f.host.EnabledSettings()
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load bot-follow settings")
		return
	}
	enabled := make(map[id.RoomID]bool)
	for _, st := range settings {
		if st.TargetType == framework.KindSpace {
			enabled[st.TargetID] = true
		}
	}
	available, _ := f.host.Members().ForcedJoinAvailable(ctx)
	available = f.joinEnabledParents(ctx, enabled, available)
	for _, st := range settings {
		if st.TargetType != framework.KindSpace || ctx.Err() != nil {
			continue
		}
		available = f.reconcileSpace(ctx, st.TargetID, available)
	}
}

// joinEnabledParents climbs from any joined Space to enabled parent Spaces so
// a manually joined sub-Space cannot leave Butler outside its enabled tree.
func (f *Feature) joinEnabledParents(ctx context.Context, enabled map[id.RoomID]bool, forcedAvailable bool) bool {
	queue := make([]id.RoomID, 0)
	queued := make(map[id.RoomID]bool)
	for _, roomID := range f.host.Rooms().IDs() {
		info, ok := f.host.Rooms().Info(roomID)
		if ok && info.Membership == event.MembershipJoin && info.IsSpace() {
			queue = append(queue, roomID)
			queued[roomID] = true
		}
	}
	attempted := make(map[id.RoomID]bool)
	for len(queue) > 0 && ctx.Err() == nil {
		roomID := queue[0]
		queue = queue[1:]
		for _, parent := range f.host.Spaces().Parents(roomID) {
			if !enabled[parent.RoomID] {
				continue
			}
			if info, ok := f.host.Rooms().Info(parent.RoomID); ok {
				if info.Membership == event.MembershipJoin {
					if !queued[parent.RoomID] {
						queued[parent.RoomID] = true
						queue = append(queue, parent.RoomID)
					}
					continue
				}
				if info.OwnerKicked || info.UpgradedTo != "" {
					continue
				}
			}
			if attempted[parent.RoomID] {
				continue
			}
			attempted[parent.RoomID] = true
			key := retryKey{spaceID: parent.RoomID, roomID: parent.RoomID}
			if !f.retries.Ready(key) {
				continue
			}
			if forcedAvailable {
				err := f.forcedJoinBot(ctx, parent.RoomID, parent.Via)
				if err == nil {
					f.retries.Clear(key)
					if !queued[parent.RoomID] {
						queued[parent.RoomID] = true
						queue = append(queue, parent.RoomID)
					}
					continue
				}
				if f.host.Members().IsNotServerAdmin(err) {
					forcedAvailable = false
					f.host.Members().InvalidateForcedJoin()
				}
				f.log.Debug().Err(err).Str("parent_space_id", string(parent.RoomID)).Str("space_id", string(roomID)).Msg("forced parent Space join failed")
			}
			f.retries.Defer(key)
			if f.host.Actions().EnqueueJoin(framework.JoinRequest{
				RoomID: parent.RoomID,
				Via:    parent.Via,
				Reason: "bot space parent follow",
				Source: framework.JoinSourceBotFollow,
			}) {
				f.log.Debug().Str("parent_space_id", string(parent.RoomID)).Str("space_id", string(roomID)).Strs("via", parent.Via).Msg("queued join for parent Space")
			}
		}
	}
	return forcedAvailable
}

func (f *Feature) reconcileSpace(ctx context.Context, spaceID id.RoomID, forcedAvailable bool) bool {
	info, ok := f.host.Rooms().Info(spaceID)
	if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() || info.OwnerKicked {
		return forcedAvailable
	}
	existing, err := f.recordsForSpace(spaceID)
	if err != nil {
		f.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("failed to load bot-follow records")
		return forcedAvailable
	}
	records := make(map[id.RoomID]followRecord, len(existing))
	for _, rec := range existing {
		records[rec.roomID] = rec
	}
	walk := &spaceWalker{
		f:               f,
		ctx:             ctx,
		spaceID:         spaceID,
		forcedAvailable: forcedAvailable,
		records:         records,
		seen:            make(map[id.RoomID]bool),
		deferred:        make(map[id.RoomID]bool),
		complete:        true,
	}
	walk.run()
	if ctx.Err() != nil {
		return walk.forcedAvailable
	}
	// Cleanup records whose child link disappeared or whose room was tombstoned.
	for roomID, rec := range records {
		if walk.seen[roomID] {
			child, ok := f.host.Rooms().Info(roomID)
			if ok && child.UpgradedTo != "" && rec.claimed {
				f.leaveManaged(ctx, spaceID, roomID, "managed room was replaced by a tombstone")
			}
			continue
		}
		if walk.reachesDeferred(roomID, 0) {
			// The record may live below an untraversed or temporarily
			// unavailable sub-Space; never interpret that as deletion.
			continue
		}
		if rec.claimed {
			f.leaveManaged(ctx, spaceID, roomID, "managed room was removed from Space")
		} else {
			f.deleteRecord(rec)
			key := retryKey{spaceID: spaceID, roomID: roomID}
			f.retries.Clear(key)
			f.reasons.Clear(key)
		}
	}
	return walk.forcedAvailable
}

// spaceWalker reconciles one enabled Space and its complete nested subtree.
// Unknown children are joined first; their resulting state is then verified
// before they are claimed or traversed as sub-Spaces.
type spaceWalker struct {
	f               *Feature
	ctx             context.Context
	spaceID         id.RoomID
	forcedAvailable bool
	records         map[id.RoomID]followRecord
	seen            map[id.RoomID]bool
	deferred        map[id.RoomID]bool
	complete        bool
}

func (w *spaceWalker) run() {
	if !w.f.host.Spaces().Walk(w.ctx, w.spaceID, func(item framework.WalkItem) bool {
		w.seen[item.Child.RoomID] = true
		return w.followChild(item.ParentID, item.Child)
	}) {
		w.complete = false
	}
}

// followChild returns true when child is a verified joined sub-Space whose
// children should be traversed.
func (w *spaceWalker) followChild(parentID id.RoomID, child framework.Child) bool {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if w.f.host.Rooms().Protected(child.RoomID) {
		// Relinquish any previous claim without leaving: the bot may have
		// been added to the server admin room manually to grant forced joins.
		w.markDeferredSpace(child)
		w.f.upsertRecord(w.spaceID, child.RoomID, false)
		w.f.retries.Clear(key)
		w.logSkip(parentID, child, key, "protected room is never followed")
		return false
	}
	if !child.Known {
		w.deferred[child.RoomID] = true
		w.complete = false
		return w.followUnknown(parentID, child)
	}
	if w.f.retries.ClearBlocked(key) {
		w.f.reasons.Clear(key)
	}
	if framework.IsHydrationBlocked(child.Info) {
		return w.retryHydration(parentID, child, key)
	}
	if child.Info.Membership == event.MembershipJoin {
		w.f.retries.Clear(key)
		w.f.reasons.Clear(key)
		return w.followJoined(parentID, child)
	}
	return w.followNotJoined(parentID, child, key)
}

func (w *spaceWalker) followUnknown(parentID id.RoomID, child framework.Child) bool {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	rec := w.records[child.RoomID]
	if blockedParent, failedVia, blocked := w.f.retries.Unresolvable(key); blocked {
		if blockedParent == parentID && slices.Equal(failedVia, child.Via) && !w.f.retries.Ready(key) {
			w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
			w.logSkip(parentID, child, key, reasonUnresolvable)
			return false
		}
		// The Space's routing metadata changed or the long recovery interval
		// elapsed; retry immediately.
		w.f.retries.Clear(key)
		w.f.reasons.Clear(key)
	}
	if !w.f.retries.Ready(key) {
		w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
		w.logSkip(parentID, child, key, "join backoff active")
		return false
	}
	if w.forcedAvailable {
		refreshed, err := w.forcedJoinChild(parentID, child, key)
		if err == nil {
			return w.followChild(parentID, refreshed)
		}
		if framework.IsRoomUnresolvableError(err) {
			w.f.markUnresolvable(w.spaceID, parentID, child, key, rec.claimed)
			return false
		}
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
	if len(child.Via) == 0 {
		w.logSkip(parentID, child, key, reasonNoVia)
	}
	w.queueJoin(parentID, child)
	return false
}

func (w *spaceWalker) followJoined(parentID id.RoomID, child framework.Child) bool {
	info := child.Info
	rec := w.records[child.RoomID]
	if !child.Reciprocal && framework.RequiresReciprocal(info) {
		// Privileged management of non-public channels requires a reciprocal
		// link so a Space cannot claim an unrelated private room. Sub-Spaces
		// are traversed from the followed parent's m.space.child declaration.
		key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
		w.logSkip(parentID, child, key, "private room lacks reciprocal Space link")
		if rec.claimed || info.JoinSource == framework.JoinSourceBotFollow {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room is not verified by the Space")
		} else {
			w.f.deleteRecord(rec)
			w.f.reasons.Clear(key)
		}
		return false
	}
	claimed := rec.claimed || info.JoinSource == framework.JoinSourceBotFollow
	if claimed && !rec.claimed {
		w.f.log.Info().Str("space_id", string(w.spaceID)).Str("room_id", string(child.RoomID)).Str("join_source", info.JoinSource).Msg("bot is following room")
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, claimed)
	return info.IsSpace()
}

func (w *spaceWalker) followNotJoined(parentID id.RoomID, child framework.Child, key retryKey) bool {
	info := child.Info
	rec := w.records[child.RoomID]
	if info.OwnerKicked {
		w.markDeferredSpace(child)
		w.logSkip(parentID, child, key, "owner kicked bot")
		return false
	}
	if info.UpgradedTo != "" {
		w.markDeferredSpace(child)
		if rec.claimed {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room was upgraded")
		}
		w.logSkip(parentID, child, key, "room was upgraded")
		return false
	}
	if framework.JoinableRule(info.JoinRules.Rule) {
		w.markDeferredSpace(child)
		w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
		w.queueJoin(parentID, child)
		return false
	}
	canForce := child.Reciprocal || !framework.RequiresReciprocal(info)
	if w.forcedAvailable && canForce && w.f.retries.Ready(key) {
		refreshed, err := w.forcedJoinChild(parentID, child, key)
		if err == nil {
			return w.followChild(parentID, refreshed)
		}
		if framework.IsRoomUnresolvableError(err) {
			w.f.markUnresolvable(w.spaceID, parentID, child, key, rec.claimed)
			return false
		}
		w.f.retries.Defer(key)
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
	w.markDeferredSpace(child)
	reason := "join not attempted"
	switch {
	case !w.f.retries.Ready(key):
		reason = "join backoff active"
	case len(child.Via) == 0:
		reason = reasonNoVia
	case !canForce:
		reason = "private room lacks reciprocal Space link"
	case !w.forcedAvailable:
		reason = "forced joins unavailable"
	}
	w.logSkip(parentID, child, key, reason)
	return false
}

// markDeferredSpace marks the walk incomplete when a known sub-Space could not
// be traversed. Records below an untraversed Space must never be interpreted as
// removed from the followed Space.
func (w *spaceWalker) markDeferredSpace(child framework.Child) {
	if child.Known && child.Info.IsSpace() {
		w.deferred[child.RoomID] = true
		w.complete = false
		return
	}
	if !child.Known {
		w.deferred[child.RoomID] = true
		w.complete = false
	}
}

// reachesDeferred reports whether a managed room sits below an untraversed
// child using current structural parent links only. It does not persist or
// invent hierarchy.
func (w *spaceWalker) reachesDeferred(roomID id.RoomID, depth int) bool {
	return w.reachesDeferredSeen(roomID, depth, make(map[id.RoomID]bool))
}

func (w *spaceWalker) reachesDeferredSeen(roomID id.RoomID, depth int, seen map[id.RoomID]bool) bool {
	if depth > w.f.host.Spaces().MaxDepth() || seen[roomID] {
		return false
	}
	seen[roomID] = true
	for _, parent := range w.f.host.Spaces().Parents(roomID) {
		if w.deferred[parent.RoomID] {
			return true
		}
		if w.reachesDeferredSeen(parent.RoomID, depth+1, seen) {
			return true
		}
	}
	return false
}

func (w *spaceWalker) retryHydration(parentID id.RoomID, child framework.Child, key retryKey) bool {
	w.complete = false
	if !w.f.retries.Ready(key) {
		return false
	}
	if err := w.f.host.Rooms().RefreshState(w.ctx, child.RoomID, ""); err != nil {
		w.f.retries.Defer(key)
		w.f.log.Debug().Err(err).Str("space_id", string(w.spaceID)).Str("room_id", string(child.RoomID)).Msg("failed to refresh joined Space child state")
		return false
	}
	w.f.retries.Clear(key)
	w.f.reasons.Clear(key)
	if refreshed, ok := w.f.host.Spaces().Child(parentID, child.RoomID); ok && refreshed.Known {
		return w.followChild(parentID, refreshed)
	}
	return false
}

func (w *spaceWalker) queueJoin(parentID id.RoomID, child framework.Child) {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if !w.f.retries.Ready(key) {
		return
	}
	w.f.reasons.Clear(key)
	claimed := w.records[child.RoomID].claimed
	// Empty via is still a valid local join attempt: the homeserver may already
	// know the room even though Butler is not a member yet.
	w.f.retries.Defer(key)
	req := framework.JoinRequest{
		RoomID: child.RoomID,
		Via:    child.Via,
		Reason: "bot space follow",
		Source: framework.JoinSourceBotFollow,
	}
	req.OnFailure = func(err error) {
		if framework.IsRoomUnresolvableError(err) {
			w.f.markUnresolvable(w.spaceID, parentID, child, key, claimed)
		}
	}
	if w.f.host.Actions().EnqueueJoin(req) {
		w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(child.RoomID)).Strs("via", child.Via).Msg("queued join for Space child")
	}
}

func (w *spaceWalker) forcedJoinChild(parentID id.RoomID, child framework.Child, key retryKey) (framework.Child, error) {
	roomID := child.RoomID
	w.f.reasons.Clear(key)
	if err := w.f.forcedJoinBot(w.ctx, roomID, child.Via); err != nil {
		if w.f.host.Members().IsNotServerAdmin(err) {
			w.forcedAvailable = false
			w.f.host.Members().InvalidateForcedJoin()
		}
		// ErrUnsupported from a single join is not allowed to disable forced
		// joins for sibling children: the capability probe is authoritative.
		if !framework.IsRoomUnresolvableError(err) {
			w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Strs("via", child.Via).Msg("forced join failed for Space child")
		}
		return framework.Child{}, err
	}
	refreshed, ok := w.f.host.Spaces().Child(parentID, roomID)
	if !ok || !refreshed.Known {
		err := fmt.Errorf("forced join succeeded for %s but refreshed child state is unavailable", w.f.host.Label(framework.KindRoom, roomID))
		w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Msg("failed to refresh child after forced join")
		return framework.Child{}, err
	}
	w.f.retries.Clear(key)
	w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Msg("forced join completed for Space child")
	return refreshed, nil
}

func (w *spaceWalker) logSkip(parentID id.RoomID, child framework.Child, key retryKey, reason string) {
	w.f.logSkippedSpaceChild(w.spaceID, parentID, child, key, reason)
}

func (f *Feature) logSkippedSpaceChild(spaceID, parentID id.RoomID, child framework.Child, key retryKey, reason string) {
	if !f.reasons.Changed(key, reason) {
		return
	}
	info := child.Info
	evt := f.log.Info().
		Str("space_id", string(spaceID)).
		Str("room_id", string(child.RoomID)).
		Str("reason", reason).
		Bool("known", child.Known).
		Bool("reciprocal", child.Reciprocal).
		Strs("via", child.Via).
		Str("membership", string(info.Membership)).
		Str("join_rule", string(info.JoinRules.Rule)).
		Bool("is_space", info.IsSpace()).
		Bool("owner_kicked", info.OwnerKicked).
		Str("upgraded_to", string(info.UpgradedTo))
	if parentID != "" {
		evt = evt.Str("parent_id", string(parentID))
	}
	evt.Msg("skipped Space child")
}

// markUnresolvable records an explicit home-server room resolution failure for
// a Space child without queueing another join or retrying aggressively.
func (f *Feature) markUnresolvable(spaceID, parentID id.RoomID, child framework.Child, key retryKey, claimed bool) {
	f.upsertRecord(spaceID, child.RoomID, claimed)
	f.retries.Block(key, parentID, child.Via)
	f.logSkippedSpaceChild(spaceID, parentID, child, key, reasonUnresolvable)
}

func (f *Feature) forcedJoinBot(ctx context.Context, roomID id.RoomID, via []string) error {
	botID := f.host.UserID()
	if err := f.host.Members().JoinLocalUser(ctx, roomID, botID, via...); err != nil {
		return err
	}
	if err := f.host.Rooms().RefreshState(ctx, roomID, framework.JoinSourceBotFollow); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh state after forced bot join")
		return err
	}
	return nil
}

func (f *Feature) leaveManaged(ctx context.Context, spaceID, roomID id.RoomID, reason string) {
	info, ok := f.host.Rooms().Info(roomID)
	if ok && info.Membership == event.MembershipJoin && !info.OwnerKicked && info.JoinSource == framework.JoinSourceBotFollow {
		if !f.referencedByAnotherSpace(spaceID, roomID) {
			if err := f.host.Actions().Leave(ctx, roomID, reason); err != nil {
				f.log.Warn().Err(err).Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Msg("failed to leave managed room")
				return
			}
			f.log.Info().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("reason", reason).Msg("left managed room")
		}
	}
	if rec, ok := f.record(spaceID, roomID); ok {
		f.deleteRecord(rec)
	}
	key := retryKey{spaceID: spaceID, roomID: roomID}
	f.retries.Clear(key)
	f.reasons.Clear(key)
}

func (f *Feature) referencedByAnotherSpace(excludeSpace, roomID id.RoomID) bool {
	settings, err := f.host.EnabledSettings()
	if err != nil {
		return true
	}
	enabled := map[id.RoomID]bool{}
	for _, st := range settings {
		if st.TargetType == framework.KindSpace {
			enabled[st.TargetID] = true
		}
	}
	ctx, cancel := f.docContext()
	defer cancel()
	docs, err := f.followDocs().List(ctx)
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to check other bot-follow spaces")
		return true
	}
	for _, raw := range docs {
		var doc followDoc
		if err := json.Unmarshal(raw.Value, &doc); err != nil {
			continue
		}
		spaceID := id.RoomID(doc.SpaceID)
		if spaceID == excludeSpace || !enabled[spaceID] || !doc.Claimed || id.RoomID(doc.RoomID) != roomID {
			continue
		}
		return true
	}
	return false
}

type followRecord struct {
	key     string
	roomID  id.RoomID
	claimed bool
}

type followDoc struct {
	SpaceID string `json:"space_id"`
	RoomID  string `json:"room_id"`
	Claimed bool   `json:"claimed"`
}

func followDocKey(spaceID, roomID id.RoomID) string {
	return string(spaceID) + "|" + string(roomID)
}

func (f *Feature) followDocs() *framework.FeatureDocuments {
	return f.host.Documents("bot-follow-targets")
}

func (f *Feature) docContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (f *Feature) recordsForSpace(spaceID id.RoomID) ([]followRecord, error) {
	ctx, cancel := f.docContext()
	defer cancel()
	docs, err := f.followDocs().List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]followRecord, 0, len(docs))
	for _, raw := range docs {
		var doc followDoc
		if err := json.Unmarshal(raw.Value, &doc); err != nil || doc.SpaceID != string(spaceID) {
			continue
		}
		out = append(out, followRecord{key: raw.Key, roomID: id.RoomID(doc.RoomID), claimed: doc.Claimed})
	}
	return out, nil
}

func (f *Feature) record(spaceID, roomID id.RoomID) (followRecord, bool) {
	ctx, cancel := f.docContext()
	defer cancel()
	raw, ok, err := f.followDocs().GetRaw(ctx, followDocKey(spaceID, roomID))
	if err != nil || !ok {
		if err != nil {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load bot-follow record")
		}
		return followRecord{}, false
	}
	var doc followDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return followRecord{}, false
	}
	return followRecord{key: followDocKey(spaceID, roomID), roomID: roomID, claimed: doc.Claimed}, true
}

func (f *Feature) upsertRecord(spaceID, roomID id.RoomID, claimed bool) {
	ctx, cancel := f.docContext()
	defer cancel()
	if !claimed {
		// Unclaimed children are disposable Matrix observations. Only the
		// ownership claim itself is durable.
		if err := f.followDocs().Delete(ctx, followDocKey(spaceID, roomID)); err != nil {
			f.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to clear unclaimed bot-follow record")
		}
		return
	}
	err := f.followDocs().Put(ctx, followDocKey(spaceID, roomID), followDoc{
		SpaceID: string(spaceID), RoomID: string(roomID), Claimed: true,
	})
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to save bot-follow record")
	}
}

func (f *Feature) deleteRecord(rec followRecord) {
	if rec.key == "" {
		return
	}
	ctx, cancel := f.docContext()
	defer cancel()
	if err := f.followDocs().Delete(ctx, rec.key); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(rec.roomID)).Msg("failed to delete bot-follow record")
	}
}
