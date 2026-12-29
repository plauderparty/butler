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

const Key = "bot-follow"

type Feature struct {
	host    *feature.Host
	wake    chan struct{}
	log     zerolog.Logger
	retries *retryTracker
}

func New() *Feature { return &Feature{retries: newRetryTracker()} }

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
	if f.retries == nil {
		f.retries = newRetryTracker()
	}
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
	return feature.Response{Text: fmt.Sprintf("Bot space follow for %s\nEnabled: %t\nJoin capability: %s\nManaged rooms: %d", c.Target.ID, enabled, capability, claimed)}, nil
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
	available, _ := f.host.ForcedJoin().Availability(ctx)
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace || ctx.Err() != nil {
			continue
		}
		available = f.reconcileSpace(ctx, st.TargetID, available)
	}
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
	maxDepth := f.host.Bot().Settings().SpaceMaxDepth
	if maxDepth <= 0 {
		maxDepth = f.host.Bot().Config().Matrix.SpaceMaxDepth
	}
	walk := &spaceWalker{
		f:               f,
		ctx:             ctx,
		spaceID:         spaceID,
		forcedAvailable: forcedAvailable,
		maxDepth:        maxDepth,
		records:         records,
		seen:            make(map[id.RoomID]bool),
		visited:         map[id.RoomID]bool{spaceID: true},
		complete:        true,
		queue:           []walkItem{{id: spaceID}},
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
			f.retries.Clear(retryKey{spaceID: spaceID, roomID: roomID})
		}
	}
	return walk.forcedAvailable
}

type walkItem struct {
	id    id.RoomID
	depth int
}

// spaceWalker reconciles one enabled Space and its complete nested subtree.
// Unknown children are joined first; their resulting state is then verified
// before they are claimed or traversed as sub-Spaces.
type spaceWalker struct {
	f               *Feature
	ctx             context.Context
	spaceID         id.RoomID
	forcedAvailable bool
	maxDepth        int
	records         map[id.RoomID]followRecord
	seen            map[id.RoomID]bool
	visited         map[id.RoomID]bool
	complete        bool
	queue           []walkItem
}

func (w *spaceWalker) run() {
	for len(w.queue) > 0 {
		if w.ctx.Err() != nil {
			return
		}
		cur := w.queue[0]
		w.queue = w.queue[1:]
		parent, ok := w.f.host.Bot().RoomInfo(cur.id)
		if !ok || parent.Membership != event.MembershipJoin || !parent.IsSpace() {
			continue
		}
		if cur.depth >= w.maxDepth {
			if len(parent.SpaceChildren) > 0 {
				w.complete = false
			}
			continue
		}
		for _, child := range w.f.host.Spaces().Children(cur.id) {
			if w.visited[child.RoomID] {
				continue
			}
			w.visited[child.RoomID] = true
			w.seen[child.RoomID] = true
			if w.followChild(cur.id, child) {
				w.queue = append(w.queue, walkItem{id: child.RoomID, depth: cur.depth + 1})
			}
		}
	}
}

// followChild returns true when child is a verified joined sub-Space whose
// children should be traversed.
func (w *spaceWalker) followChild(parentID id.RoomID, child spaces.Child) bool {
	if !child.Known {
		return w.followUnknown(parentID, child)
	}
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if matrix.IsHydrationBlocked(child.Info) {
		return w.retryHydration(parentID, child, key)
	}
	if child.Info.Membership == event.MembershipJoin {
		w.f.retries.Clear(key)
		return w.followJoined(parentID, child)
	}
	return w.followNotJoined(parentID, child, key)
}

func (w *spaceWalker) followUnknown(parentID id.RoomID, child spaces.Child) bool {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	rec := w.records[child.RoomID]
	if !w.f.retries.Ready(key) {
		w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
		return false
	}
	if w.forcedAvailable {
		if refreshed, err := w.forcedJoinChild(parentID, child.RoomID, key); err == nil {
			return w.followChild(parentID, refreshed)
		}
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
	if w.queueJoin(child) {
		return false
	}
	w.f.retries.Defer(key)
	return false
}

func (w *spaceWalker) followJoined(parentID id.RoomID, child spaces.Child) bool {
	info := child.Info
	rec := w.records[child.RoomID]
	if !child.Reciprocal && (info.IsSpace() || !joinableRule(info.JoinRule)) {
		// Privileged management of non-public rooms and sub-Spaces requires
		// a reciprocal link so a Space cannot claim an unrelated room.
		if rec.claimed || info.JoinSource == matrix.JoinSourceFeatureBotFollow {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room is not verified by the Space")
		} else {
			w.f.deleteRecord(rec)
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
		return false
	}
	if info.UpgradedTo != "" {
		if rec.claimed {
			w.f.leaveManaged(w.ctx, w.spaceID, child.RoomID, "managed room was upgraded")
		}
		return false
	}
	if joinableRule(info.JoinRule) && (!info.IsSpace() || child.Reciprocal) {
		w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
		w.queueJoin(child)
		return false
	}
	if w.forcedAvailable && child.Reciprocal && w.f.retries.Ready(key) {
		if refreshed, err := w.forcedJoinChild(parentID, child.RoomID, key); err == nil {
			return w.followChild(parentID, refreshed)
		}
		w.f.retries.Defer(key)
	}
	w.f.upsertRecord(w.spaceID, child.RoomID, rec.claimed)
	if info.IsSpace() && child.Reciprocal {
		w.complete = false
	}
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
	if refreshed, ok := w.f.host.Spaces().Child(parentID, child.RoomID); ok && refreshed.Known {
		return w.followChild(parentID, refreshed)
	}
	return false
}

func (w *spaceWalker) queueJoin(child spaces.Child) bool {
	key := retryKey{spaceID: w.spaceID, roomID: child.RoomID}
	if !w.f.retries.Ready(key) {
		return false
	}
	if len(child.Via) == 0 {
		w.f.log.Warn().Str("space_id", string(w.spaceID)).Str("room_id", string(child.RoomID)).Msg("cannot queue join for Space child without via servers")
		w.f.retries.Defer(key)
		return false
	}
	if !w.f.host.Bot().EnqueueJoin(matrix.JoinRequest{
		RoomID: child.RoomID,
		Via:    child.Via,
		Reason: "bot space follow",
		Source: matrix.JoinSourceFeatureBotFollow,
	}) {
		return false
	}
	w.f.retries.Defer(key)
	w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("room_id", string(child.RoomID)).Msg("queued join for Space child")
	return true
}

func (w *spaceWalker) forcedJoinChild(parentID, roomID id.RoomID, key retryKey) (spaces.Child, error) {
	if err := w.f.forcedJoinBot(w.ctx, roomID); err != nil {
		if errors.Is(err, forcedjoin.ErrNotServerAdmin) {
			w.forcedAvailable = false
			w.f.host.ForcedJoin().Invalidate()
		}
		// ErrUnsupported from a single join is not allowed to disable forced
		// joins for sibling children: the capability probe is authoritative.
		w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("room_id", string(roomID)).Msg("forced join failed for Space child")
		return spaces.Child{}, err
	}
	refreshed, ok := w.f.host.Spaces().Child(parentID, roomID)
	if !ok || !refreshed.Known {
		err := fmt.Errorf("forced join succeeded for %s but refreshed child state is unavailable", roomID)
		w.f.log.Warn().Err(err).Str("space_id", string(w.spaceID)).Str("room_id", string(roomID)).Msg("failed to refresh child after forced join")
		return spaces.Child{}, err
	}
	w.f.retries.Clear(key)
	w.f.log.Debug().Str("space_id", string(w.spaceID)).Str("room_id", string(roomID)).Msg("forced join completed for Space child")
	return refreshed, nil
}

func (f *Feature) forcedJoinBot(ctx context.Context, roomID id.RoomID) error {
	botID := f.host.Bot().UserID()
	if err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, botID); err != nil {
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
	f.retries.Clear(retryKey{spaceID: spaceID, roomID: roomID})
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

func joinableRule(rule event.JoinRule) bool {
	return rule == event.JoinRulePublic || rule == event.JoinRuleRestricted
}
