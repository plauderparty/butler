// SPDX-License-Identifier: GPL-3.0-or-later

// Package botfollow implements the opt-in Space feature that keeps Butler in
// the channels and sub-Spaces of a Space. It records which memberships it
// created so removing or deleting a channel does not evict rooms Butler was
// independently invited to.
package botfollow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

const (
	Key                = "bot-follow"
	reasonNoVia        = "Space child has no via servers"
	reasonUnresolvable = "Space child room is unknown to the homeserver"
)

type Feature struct {
	host    *feature.Host
	wake    chan struct{}
	log     zerolog.Logger
	retries *retryTracker
	reasons *reasonTracker
}

func New() *Feature {
	return &Feature{retries: newRetryTracker(), reasons: newReasonTracker()}
}

func (f *Feature) Manifest() feature.Manifest {
	return feature.Manifest{
		Key:         Key,
		Name:        "Bot space follow",
		Description: "Automatically join Butler to new channels and sub-Spaces, and leave removed or deleted managed rooms.",
		Role:        access.Owner,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	f.wake = make(chan struct{}, 1)
	f.log = host.Bot().Log().With().Str("component", "feature.bot_follow").Logger()
	host.Subscribe(events.Subscription{
		Name:    Key,
		Kinds:   events.RoomChangeKinds(),
		Handler: func(context.Context, events.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	if err := host.Command(feature.CommandSpec{
		Name: "enable", Usage: "!butler bot-follow enable [--space <id|alias>]", Summary: "Enable automatic bot membership following for a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "disable", Usage: "!butler bot-follow disable [--space <id|alias>]", Summary: "Stop following future changes (existing rooms stay joined)",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	return host.Command(feature.CommandSpec{
		Name: "status", Usage: "!butler bot-follow status [--space <id|alias>]", Summary: "Show follow state and join capability",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdStatus,
	})
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) run(ctx context.Context) {
	feature.RunWatcher(ctx, f.wake, feature.WatcherOptions{
		Interval: time.Minute,
		Initial:  time.Second,
		Debounce: 300 * time.Millisecond,
	}, f.reconcile)
}

func (f *Feature) cmdEnable(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	available, err := f.host.ForcedJoin().Availability(ctx)
	mode := "Public and restricted channels will be joined automatically; invite-only/private channels remain unjoined until their owner invites Butler."
	if available {
		mode = "Forced joins are available on this Tuwunel homeserver; private channels and sub-Spaces can also be joined automatically."
	} else if err != nil {
		mode = "Forced joins are unavailable (" + err.Error() + "); Butler will join public/restricted rooms and leave private rooms for an owner invite."
	}
	f.Wake()
	return feature.Response{Text: fmt.Sprintf("Bot space follow enabled for %s. %s", c.Target.ID, mode)}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Bot space follow disabled for %s. Existing room memberships are unchanged.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	enabled, err := f.host.Enabled(spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	available, capErr := f.host.ForcedJoin().Availability(ctx)
	capability := "unavailable (" + capErrText(capErr) + ")"
	if available {
		capability = "forced joins available (Tuwunel)"
	}
	records, err := f.recordsForSpace(c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	claimed := 0
	for _, rec := range records {
		if rec.claimed {
			claimed++
		}
	}
	text := fmt.Sprintf("Bot space follow for %s\nEnabled: %t\nJoin capability: %s\nManaged rooms: %d",
		c.Target.ID, enabled, capability, claimed)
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
			text += fmt.Sprintf("\n- %s in %s (via: %s)", child.RoomID, parent, via)
		}
	}
	return feature.Response{Text: text}, nil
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
		if st.TargetType == spaces.KindSpace {
			enabled[st.TargetID] = true
		}
	}
	available, _ := f.host.ForcedJoin().Availability(ctx)
	available = f.joinEnabledParents(ctx, enabled, available)
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace || ctx.Err() != nil {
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
	for _, roomID := range f.host.Bot().RoomIDs() {
		info, ok := f.host.Bot().RoomInfo(roomID)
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
			if info, ok := f.host.Bot().RoomInfo(parent.RoomID); ok {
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
				if errors.Is(err, forcedjoin.ErrNotServerAdmin) {
					forcedAvailable = false
					f.host.ForcedJoin().Invalidate()
				}
				f.log.Debug().Err(err).Str("parent_space_id", string(parent.RoomID)).Str("space_id", string(roomID)).Msg("forced parent Space join failed")
			}
			f.retries.Defer(key)
			if f.host.Bot().EnqueueJoin(matrix.JoinRequest{
				RoomID: parent.RoomID,
				Via:    parent.Via,
				Reason: "bot space parent follow",
				Source: matrix.JoinSourceFeatureBotFollow,
			}) {
				f.log.Debug().Str("parent_space_id", string(parent.RoomID)).Str("space_id", string(roomID)).Strs("via", parent.Via).Msg("queued join for parent Space")
			}
		}
	}
	return forcedAvailable
}

func (f *Feature) reconcileSpace(ctx context.Context, spaceID id.RoomID, forcedAvailable bool) bool {
	info, ok := f.host.Bot().RoomInfo(spaceID)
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
		complete:        true,
	}
	walk.run()
	if ctx.Err() != nil {
		return walk.forcedAvailable
	}
	// Cleanup records whose child link disappeared or whose room was tombstoned.
	for roomID, rec := range records {
		if walk.seen[roomID] {
			child, ok := f.host.Bot().RoomInfo(roomID)
			if ok && child.UpgradedTo != "" && rec.claimed {
				f.leaveManaged(ctx, spaceID, roomID, "managed room was replaced by a tombstone")
			}
			continue
		}
		if !walk.complete {
			// An incomplete tree walk (for example a temporarily unjoined
			// sub-Space) must never be interpreted as deletion.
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
	complete        bool
}

func (w *spaceWalker) run() {
	if !w.f.host.Spaces().Walk(w.ctx, w.spaceID, func(item spaces.WalkItem) bool {
		w.seen[item.Child.RoomID] = true
		return w.followChild(item.ParentID, item.Child)
	}) {
		w.complete = false
	}
}

// followChild returns true when child is a verified joined sub-Space whose
// children should be traversed.
func (w *spaceWalker) followChild(parentID id.RoomID, child spaces.Child) bool {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if w.f.host.Spaces().IsHomeserverAdminRoom(child.RoomID) {
		// Relinquish any previous claim without leaving: the bot may have
		// been added to the server admin room manually to grant forced joins.
		w.f.upsertRecord(w.spaceID, child.RoomID, false)
		w.f.retries.Clear(key)
		w.logSkip(parentID, child, key, "homeserver admin room is never followed")
		return false
	}
	if !child.Known {
		return w.followUnknown(parentID, child)
	}
	if w.f.retries.ClearBlocked(key) {
		w.f.reasons.Clear(key)
	}
	if matrix.IsHydrationBlocked(child.Info) {
		return w.retryHydration(parentID, child, key)
	}
	if child.Info.Membership == event.MembershipJoin {
		w.f.retries.Clear(key)
		w.f.reasons.Clear(key)
		return w.followJoined(parentID, child)
	}
	return w.followNotJoined(parentID, child, key)
}

func (w *spaceWalker) followUnknown(parentID id.RoomID, child spaces.Child) bool {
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
		if matrix.IsRoomUnresolvableError(err) {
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

func (w *spaceWalker) followJoined(parentID id.RoomID, child spaces.Child) bool {
	info := child.Info
	rec := w.records[child.RoomID]
	if !child.Reciprocal && spaces.RequiresReciprocal(info) {
		// Privileged management of non-public channels requires a reciprocal
		// link so a Space cannot claim an unrelated private room. Sub-Spaces
		// are traversed from the followed parent's m.space.child declaration.
		key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
		w.logSkip(parentID, child, key, "private room lacks reciprocal Space link")
		if rec.claimed || info.JoinSource == matrix.JoinSourceFeatureBotFollow {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room is not verified by the Space")
		} else {
			w.f.deleteRecord(rec)
			w.f.reasons.Clear(key)
		}
		return false
	}
	claimed := rec.claimed || info.JoinSource == matrix.JoinSourceFeatureBotFollow
	if claimed && !rec.claimed {
		w.f.log.Info().Str("space_id", string(w.spaceID)).Str("room_id", string(child.RoomID)).Str("join_source", info.JoinSource).Msg("bot is following room")
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, claimed)
	return info.IsSpace()
}

func (w *spaceWalker) followNotJoined(parentID id.RoomID, child spaces.Child, key retryKey) bool {
	info := child.Info
	rec := w.records[child.RoomID]
	if info.OwnerKicked {
		w.logSkip(parentID, child, key, "owner kicked bot")
		return false
	}
	if info.UpgradedTo != "" {
		if rec.claimed {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room was upgraded")
		}
		w.logSkip(parentID, child, key, "room was upgraded")
		return false
	}
	if spaces.JoinableRule(info.JoinRules.Rule) {
		w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
		w.queueJoin(parentID, child)
		return false
	}
	canForce := child.Reciprocal || !spaces.RequiresReciprocal(info)
	if w.forcedAvailable && canForce && w.f.retries.Ready(key) {
		refreshed, err := w.forcedJoinChild(parentID, child, key)
		if err == nil {
			return w.followChild(parentID, refreshed)
		}
		if matrix.IsRoomUnresolvableError(err) {
			w.f.markUnresolvable(w.spaceID, parentID, child, key, rec.claimed)
			return false
		}
		w.f.retries.Defer(key)
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
	if info.IsSpace() {
		w.complete = false
	}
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

func (w *spaceWalker) retryHydration(parentID id.RoomID, child spaces.Child, key retryKey) bool {
	w.complete = false
	if !w.f.retries.Ready(key) {
		return false
	}
	if err := w.f.host.Bot().RefreshRoomState(w.ctx, child.RoomID, ""); err != nil {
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

func (w *spaceWalker) queueJoin(parentID id.RoomID, child spaces.Child) {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if !w.f.retries.Ready(key) {
		return
	}
	w.f.reasons.Clear(key)
	claimed := w.records[child.RoomID].claimed
	// Empty via is still a valid local join attempt: the homeserver may already
	// know the room even though Butler is not a member yet.
	w.f.retries.Defer(key)
	req := matrix.JoinRequest{
		RoomID: child.RoomID,
		Via:    child.Via,
		Reason: "bot space follow",
		Source: matrix.JoinSourceFeatureBotFollow,
	}
	req.OnFailure = func(err error) {
		if matrix.IsRoomUnresolvableError(err) {
			w.f.markUnresolvable(w.spaceID, parentID, child, key, claimed)
		}
	}
	if w.f.host.Bot().EnqueueJoin(req) {
		w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(child.RoomID)).Strs("via", child.Via).Msg("queued join for Space child")
	}
}

func (w *spaceWalker) forcedJoinChild(parentID id.RoomID, child spaces.Child, key retryKey) (spaces.Child, error) {
	roomID := child.RoomID
	w.f.reasons.Clear(key)
	if err := w.f.forcedJoinBot(w.ctx, roomID, child.Via); err != nil {
		if errors.Is(err, forcedjoin.ErrNotServerAdmin) {
			w.forcedAvailable = false
			w.f.host.ForcedJoin().Invalidate()
		}
		// ErrUnsupported from a single join is not allowed to disable forced
		// joins for sibling children: the capability probe is authoritative.
		if !matrix.IsRoomUnresolvableError(err) {
			w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Strs("via", child.Via).Msg("forced join failed for Space child")
		}
		return spaces.Child{}, err
	}
	refreshed, ok := w.f.host.Spaces().Child(parentID, roomID)
	if !ok || !refreshed.Known {
		err := fmt.Errorf("forced join succeeded for %s but refreshed child state is unavailable", roomID)
		w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Msg("failed to refresh child after forced join")
		return spaces.Child{}, err
	}
	w.f.retries.Clear(key)
	w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("parent_id", string(parentID)).Str("room_id", string(roomID)).Msg("forced join completed for Space child")
	return refreshed, nil
}

func (w *spaceWalker) logSkip(parentID id.RoomID, child spaces.Child, key retryKey, reason string) {
	w.f.logSkippedSpaceChild(w.spaceID, parentID, child, key, reason)
}

func (f *Feature) logSkippedSpaceChild(spaceID, parentID id.RoomID, child spaces.Child, key retryKey, reason string) {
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
func (f *Feature) markUnresolvable(spaceID, parentID id.RoomID, child spaces.Child, key retryKey, claimed bool) {
	f.upsertRecord(spaceID, child.RoomID, claimed)
	f.retries.Block(key, parentID, child.Via)
	f.logSkippedSpaceChild(spaceID, parentID, child, key, reasonUnresolvable)
}

func (f *Feature) forcedJoinBot(ctx context.Context, roomID id.RoomID, via []string) error {
	botID := f.host.Bot().UserID()
	if err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, botID, via...); err != nil {
		return err
	}
	if err := f.host.Bot().RefreshRoomState(ctx, roomID, matrix.JoinSourceFeatureBotFollow); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh state after forced bot join")
		return err
	}
	return nil
}

func (f *Feature) leaveManaged(ctx context.Context, spaceID, roomID id.RoomID, reason string) {
	info, ok := f.host.Bot().RoomInfo(roomID)
	if ok && info.Membership == event.MembershipJoin && !info.OwnerKicked && info.JoinSource == matrix.JoinSourceFeatureBotFollow {
		if !f.referencedByAnotherSpace(spaceID, roomID) {
			if err := f.host.Bot().LeaveRoom(ctx, roomID, reason); err != nil {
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
		if st.TargetType == spaces.KindSpace {
			enabled[st.TargetID] = true
		}
	}
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionBotFollow,
		pb.Eq(pb.FieldFollowRoomID, "room"), "", 1000, 0, map[string]any{"room": string(roomID)})
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to check other bot-follow spaces")
		return true
	}
	for _, rec := range records {
		spaceID := id.RoomID(rec.GetString(pb.FieldFollowSpaceID))
		if spaceID == excludeSpace || !enabled[spaceID] || !rec.GetBool(pb.FieldFollowClaimed) {
			continue
		}
		return true
	}
	return false
}

type followRecord struct {
	recID   string
	roomID  id.RoomID
	claimed bool
}

func (f *Feature) recordsForSpace(spaceID id.RoomID) ([]followRecord, error) {
	records, err := f.host.Bot().App().FindRecordsByFilter(pb.CollectionBotFollow,
		pb.Eq(pb.FieldFollowSpaceID, "s"), "", 1000, 0, map[string]any{"s": string(spaceID)})
	if err != nil {
		return nil, err
	}
	out := make([]followRecord, 0, len(records))
	for _, rec := range records {
		out = append(out, followRecord{recID: rec.Id, roomID: id.RoomID(rec.GetString(pb.FieldFollowRoomID)), claimed: rec.GetBool(pb.FieldFollowClaimed)})
	}
	return out, nil
}

var followTargetFilter = pb.And(
	pb.Eq(pb.FieldFollowSpaceID, "s"),
	pb.Eq(pb.FieldFollowRoomID, "r"),
)

func (f *Feature) record(spaceID, roomID id.RoomID) (followRecord, bool) {
	rec, err := f.host.Bot().App().FindFirstRecordByFilter(pb.CollectionBotFollow,
		followTargetFilter, dbx.Params{"s": string(spaceID), "r": string(roomID)})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load bot-follow record")
		}
		return followRecord{}, false
	}
	return followRecord{recID: rec.Id, roomID: roomID, claimed: rec.GetBool(pb.FieldFollowClaimed)}, true
}

func (f *Feature) upsertRecord(spaceID, roomID id.RoomID, claimed bool) {
	app := f.host.Bot().App()
	rec, created, err := recordutil.FindOrNew(app, pb.CollectionBotFollow,
		followTargetFilter, dbx.Params{"s": string(spaceID), "r": string(roomID)})
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load bot-follow record")
		return
	}
	if created {
		rec.Set(pb.FieldFollowSpaceID, string(spaceID))
		rec.Set(pb.FieldFollowRoomID, string(roomID))
	}
	rec.Set(pb.FieldFollowClaimed, claimed)
	if err := app.Save(rec); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to save bot-follow record")
	}
}

func (f *Feature) deleteRecord(rec followRecord) {
	if rec.recID == "" {
		return
	}
	app := f.host.Bot().App()
	row, err := app.FindRecordById(pb.CollectionBotFollow, rec.recID)
	if err != nil {
		return
	}
	if err := app.Delete(row); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(rec.roomID)).Msg("failed to delete bot-follow record")
	}
}
