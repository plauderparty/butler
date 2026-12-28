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
	"github.com/plauderparty/butler/internal/spaces"
)

const Key = "bot-follow"

type Feature struct {
	host *feature.Host
	wake chan struct{}
	log  zerolog.Logger
}

func New() *Feature { return &Feature{} }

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
		Kinds:   []events.Kind{events.KindState, events.KindMember, events.KindSpaceChild, events.KindRoomUpgrade},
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
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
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
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Bot space follow disabled for %s. Existing room memberships are unchanged.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *feature.CommandContext) (feature.Response, error) {
	st, ok, err := f.host.Store().Get(Key, spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	enabled := ok && st.Enabled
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
	settings, err := f.host.Store().Enabled(Key)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load bot-follow settings")
		return
	}
	available, _ := f.host.ForcedJoin().Availability(ctx)
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace || ctx.Err() != nil {
			continue
		}
		f.reconcileSpace(ctx, st.TargetID, available)
	}
}

func (f *Feature) reconcileSpace(ctx context.Context, spaceID id.RoomID, forcedAvailable bool) {
	info, ok := f.host.Bot().RoomInfo(spaceID)
	if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() || info.OwnerKicked {
		return
	}
	existing, err := f.recordsForSpace(spaceID)
	if err != nil {
		f.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("failed to load bot-follow records")
		return
	}
	records := make(map[id.RoomID]followRecord, len(existing))
	for _, rec := range existing {
		records[rec.roomID] = rec
	}
	seen := make(map[id.RoomID]bool)
	complete := true
	type item struct {
		id    id.RoomID
		depth int
	}
	queue := []item{{id: spaceID}}
	visited := map[id.RoomID]bool{spaceID: true}
	maxDepth := f.host.Bot().Settings().SpaceMaxDepth
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return
		}
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxDepth {
			continue
		}
		parent, ok := f.host.Bot().RoomInfo(cur.id)
		if !ok || parent.Membership != event.MembershipJoin || !parent.IsSpace() {
			continue
		}
		for _, ref := range f.host.Spaces().Children(cur.id) {
			childID := ref.RoomID
			if visited[childID] {
				continue
			}
			visited[childID] = true
			seen[childID] = true
			child := ref.Info
			known := ref.Known
			reciprocal := ref.Reciprocal
			rec := records[childID]
			if known && child.Membership == event.MembershipJoin {
				if child.IsSpace() && !reciprocal {
					complete = false
				}
				if !reciprocal && (child.IsSpace() || (child.JoinRule != event.JoinRulePublic && child.JoinRule != event.JoinRuleRestricted)) {
					// Privileged management of non-public rooms and sub-Spaces
					// requires a reciprocal link so a Space cannot claim an
					// unrelated room.
					if rec.claimed {
						f.leaveManaged(ctx, spaceID, childID)
					} else {
						f.deleteRecord(rec)
					}
					continue
				}
				claimed := rec.claimed || child.JoinSource == matrix.JoinSourceFeatureBotFollow
				f.upsertRecord(spaceID, childID, child.IsSpace(), ref.Via, pb.FollowClaimed, claimed)
				if child.IsSpace() {
					queue = append(queue, item{id: childID, depth: cur.depth + 1})
				}
				continue
			}
			if child.OwnerKicked {
				continue
			}
			if child.UpgradedTo != "" {
				if rec.claimed {
					f.leaveManaged(ctx, spaceID, childID)
				}
				continue
			}
			if child.IsSpace() && !reciprocal {
				complete = false
			}
			if joinableRule(child.JoinRule) && (!child.IsSpace() || reciprocal) {
				f.upsertRecord(spaceID, childID, child.IsSpace(), ref.Via, pb.FollowNeedsInvite, rec.claimed)
				f.host.Bot().EnqueueJoin(matrix.JoinRequest{RoomID: childID, Via: ref.Via, Reason: "bot space follow", Source: matrix.JoinSourceFeatureBotFollow})
			} else if forcedAvailable && reciprocal && f.forcedJoinBot(ctx, childID) {
				if refreshed, ok := f.host.Bot().RoomInfo(childID); ok && refreshed.Membership == event.MembershipJoin {
					f.upsertRecord(spaceID, childID, refreshed.IsSpace(), ref.Via, pb.FollowClaimed, true)
					if refreshed.IsSpace() {
						queue = append(queue, item{id: childID, depth: cur.depth + 1})
					}
				}
			} else {
				if child.IsSpace() {
					complete = false
				}
				f.upsertRecord(spaceID, childID, child.IsSpace(), ref.Via, pb.FollowNeedsInvite, rec.claimed)
			}
		}
	}
	// Cleanup records whose child link disappeared or whose room was tombstoned.
	for roomID, rec := range records {
		if seen[roomID] {
			child, ok := f.host.Bot().RoomInfo(roomID)
			if ok && child.UpgradedTo != "" && rec.claimed {
				f.leaveManaged(ctx, spaceID, roomID)
			}
			continue
		}
		if !complete {
			// An incomplete tree walk (for example a temporarily unjoined
			// sub-Space) must never be interpreted as deletion.
			continue
		}
		if rec.claimed {
			f.leaveManaged(ctx, spaceID, roomID)
		} else {
			f.deleteRecord(rec)
		}
	}
}

func (f *Feature) forcedJoinBot(ctx context.Context, roomID id.RoomID) bool {
	botID := f.host.Bot().UserID()
	if err := f.host.ForcedJoin().JoinLocalUser(ctx, roomID, botID); err != nil {
		f.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("forced bot join failed")
		return false
	}
	if err := f.host.Bot().RefreshRoomState(ctx, roomID, matrix.JoinSourceFeatureBotFollow); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh state after forced bot join")
		return false
	}
	return true
}

func (f *Feature) leaveManaged(ctx context.Context, spaceID, roomID id.RoomID) {
	info, ok := f.host.Bot().RoomInfo(roomID)
	if ok && info.Membership == event.MembershipJoin && !info.OwnerKicked && info.JoinSource == matrix.JoinSourceFeatureBotFollow {
		if !f.referencedByAnotherSpace(spaceID, roomID) {
			if err := f.host.Bot().LeaveRoom(ctx, roomID, "managed channel removed from Space"); err != nil {
				f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to leave managed room")
				return
			}
			f.log.Info().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Msg("left removed or deleted managed room")
		}
	}
	if rec, ok := f.record(spaceID, roomID); ok {
		f.deleteRecord(rec)
	}
}

func (f *Feature) referencedByAnotherSpace(excludeSpace, roomID id.RoomID) bool {
	settings, err := f.host.Store().Enabled(Key)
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
		"room_id = {:room}", "", 1000, 0, map[string]any{"room": string(roomID)})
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
		"space_id = {:s}", "", 1000, 0, map[string]any{"s": string(spaceID)})
	if err != nil {
		return nil, err
	}
	out := make([]followRecord, 0, len(records))
	for _, rec := range records {
		out = append(out, followRecord{recID: rec.Id, roomID: id.RoomID(rec.GetString(pb.FieldFollowRoomID)), claimed: rec.GetBool(pb.FieldFollowClaimed)})
	}
	return out, nil
}

func (f *Feature) record(spaceID, roomID id.RoomID) (followRecord, bool) {
	rec, err := f.host.Bot().App().FindFirstRecordByFilter(pb.CollectionBotFollow,
		"space_id = {:s} && room_id = {:r}", dbx.Params{"s": string(spaceID), "r": string(roomID)})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load bot-follow record")
		}
		return followRecord{}, false
	}
	return followRecord{recID: rec.Id, roomID: roomID, claimed: rec.GetBool(pb.FieldFollowClaimed)}, true
}

func (f *Feature) upsertRecord(spaceID, roomID id.RoomID, isSpace bool, via []string, status string, claimed bool) {
	app := f.host.Bot().App()
	rec, created, err := recordutil.FindOrNew(app, pb.CollectionBotFollow,
		"space_id = {:s} && room_id = {:r}", dbx.Params{"s": string(spaceID), "r": string(roomID)})
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load bot-follow record")
		return
	}
	if created {
		rec.Set(pb.FieldFollowSpaceID, string(spaceID))
		rec.Set(pb.FieldFollowRoomID, string(roomID))
	}
	rec.Set(pb.FieldFollowIsSpace, isSpace)
	if err := recordutil.SetJSON(rec, pb.FieldFollowVia, via); err != nil {
		f.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to encode bot-follow via")
	}
	rec.Set(pb.FieldFollowStatus, status)
	rec.Set(pb.FieldFollowClaimed, claimed)
	rec.Set(pb.FieldFollowUpdated, time.Now().UTC())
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
