// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// walkSpace recursively joins the children of a space the bot has joined.
//
// Matrix cannot force a join into an invite-only room, so such children are
// recorded as needs_invite and retried when their join rule changes or an
// invite arrives. Public and restricted rooms are joined through the queue.
func (b *Bot) walkSpace(ctx context.Context, spaceID id.RoomID) error {
	settings := b.Settings()
	maxDepth := settings.SpaceMaxDepth
	if maxDepth <= 0 {
		maxDepth = b.cfg.Matrix.SpaceMaxDepth
	}

	type node struct {
		id    id.RoomID
		depth int
	}
	queue := []node{{id: spaceID}}
	visited := map[id.RoomID]struct{}{spaceID: {}}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.depth >= maxDepth {
			continue
		}

		from := ""
		for page := 0; page < 50; page++ {
			depth := 1 // direct children; sub-spaces are walked after joining
			resp, err := b.cli.Hierarchy(ctx, current.id, &mautrix.ReqHierarchy{Limit: 200, MaxDepth: &depth, From: from})
			if err != nil {
				return fmt.Errorf("hierarchy for %s: %w", current.id, err)
			}
			for _, child := range resp.Rooms {
				if _, seen := visited[child.RoomID]; seen {
					continue
				}
				visited[child.RoomID] = struct{}{}

				childType := pb.RoomTypeRoom
				if child.RoomType == event.RoomTypeSpace {
					childType = pb.RoomTypeSpace
				}
				via, order, suggested := childMeta(child, current.id)
				status, joinable := joinStatusForRule(child.JoinRule)
				b.upsertSpaceChild(current.id, child, childType, via, order, suggested, status)

				if joinable {
					b.joins.Enqueue(JoinRequest{
						RoomID:      child.RoomID,
						Source:      "space",
						ParentSpace: current.id,
						Via:         via,
						Reason:      "space hierarchy",
					})
					if childType == pb.RoomTypeSpace {
						// A sub-space is walked after its join completes. If it is
						// already joined (e.g. after a restart), walk it now.
						if info, ok := b.roomInfo(child.RoomID); ok && info.Membership == event.MembershipJoin {
							queue = append(queue, node{id: child.RoomID, depth: current.depth + 1})
						}
					}
				} else if childType == pb.RoomTypeSpace {
					b.log.Info().
						Str("space_id", string(child.RoomID)).
						Str("status", status).
						Msg("sub-space requires an invite")
				}
			}
			from = resp.NextBatch
			if from == "" {
				break
			}
		}
	}
	return nil
}

func joinStatusForRule(rule event.JoinRule) (string, bool) {
	switch rule {
	case event.JoinRulePublic, event.JoinRuleRestricted:
		return pb.JoinStatusPending, true
	case event.JoinRuleKnock:
		return pb.JoinStatusKnocked, false
	case event.JoinRuleInvite:
		return pb.JoinStatusNeedsInvite, false
	default:
		return pb.JoinStatusNeedsInvite, false
	}
}

func childMeta(child *mautrix.ChildRoomsChunk, parent id.RoomID) (via []string, order string, suggested bool) {
	for _, evt := range child.ChildrenState {
		if evt.Type != event.StateSpaceChild {
			continue
		}
		if evt.GetStateKey() != string(child.RoomID) {
			continue
		}
		_ = evt.Content.ParseRaw(event.StateSpaceChild)
		content := evt.Content.AsSpaceChild()
		order = content.Order
		suggested = content.Suggested
		via = content.Via
		break
	}
	if len(via) == 0 {
		if server := serverName(child.RoomID); server != "" {
			via = []string{server}
		} else {
			via = []string{serverName(parent)}
		}
	}
	return via, order, suggested
}

func (b *Bot) upsertSpaceChild(spaceID id.RoomID, child *mautrix.ChildRoomsChunk, childType string, via []string, order string, suggested bool, status string) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionSpaceChildren,
		"space_id = {:space} && child_id = {:child}",
		map[string]any{"space": string(spaceID), "child": string(child.RoomID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionSpaceChildren)
		if cerr != nil {
			return
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldSpaceID, string(spaceID))
		rec.Set(pb.FieldChildID, string(child.RoomID))
	}
	rec.Set(pb.FieldChildType, childType)
	rec.Set(pb.FieldVia, via)
	rec.Set(pb.FieldOrderKey, order)
	rec.Set(pb.FieldSuggested, suggested)
	if rec.GetString(pb.FieldJoinStatus) == "" || rec.GetString(pb.FieldJoinStatus) == pb.JoinStatusPending {
		rec.Set(pb.FieldJoinStatus, status)
	}
	if err := b.app.Save(rec); err != nil {
		b.log.Debug().Err(err).Str("child_id", string(child.RoomID)).Msg("failed to mirror space child")
	}
}

// handleSpaceChild reacts to a new m.space.child event. New children of an
// already-joined space are joined; children of spaces the bot is not in are
// ignored.
func (b *Bot) handleSpaceChild(ctx context.Context, evt *event.Event, space RoomInfo) {
	if evt.StateKey == nil {
		return
	}
	if !b.Settings().SpaceAutoJoin {
		return
	}
	// m.space.child is only valid in space rooms, so the create event may not
	// have been processed yet during an initial sync. Trust the event type.
	if space.Membership != event.MembershipJoin {
		return
	}
	childID := id.RoomID(*evt.StateKey)
	if childID == "" {
		return
	}
	content := evt.Content.AsSpaceChild()
	via := content.Via
	if len(via) == 0 {
		via = []string{serverName(childID)}
	}

	b.upsertChildEvent(evt.RoomID, childID, via, content.Order, content.Suggested)
	b.joins.Enqueue(JoinRequest{
		RoomID:      childID,
		Source:      "space",
		ParentSpace: evt.RoomID,
		Via:         via,
		Reason:      "new space child",
	})
}

func (b *Bot) upsertChildEvent(spaceID, childID id.RoomID, via []string, order string, suggested bool) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionSpaceChildren,
		"space_id = {:space} && child_id = {:child}",
		map[string]any{"space": string(spaceID), "child": string(childID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionSpaceChildren)
		if cerr != nil {
			return
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldSpaceID, string(spaceID))
		rec.Set(pb.FieldChildID, string(childID))
		rec.Set(pb.FieldChildType, pb.RoomTypeRoom)
		rec.Set(pb.FieldJoinStatus, pb.JoinStatusPending)
	}
	rec.Set(pb.FieldVia, via)
	rec.Set(pb.FieldOrderKey, order)
	rec.Set(pb.FieldSuggested, suggested)
	if err := b.app.Save(rec); err != nil {
		b.log.Debug().Err(err).Msg("failed to persist new space child")
	}

	b.roomsMu.Lock()
	b.spaces[childID] = appendUniqueRoom(b.spaces[childID], spaceID)
	b.roomsMu.Unlock()
}

// LeaveSpaceChildren leaves every child room that is no longer reachable from
// another joined space. Disabled by default via space_leave_children.
func (b *Bot) LeaveSpaceChildren(ctx context.Context, spaceID id.RoomID) {
	if !b.Settings().SpaceLeaveChildren {
		return
	}
	records, err := b.app.FindRecordsByFilter(pb.CollectionSpaceChildren,
		"space_id = {:space} && join_status = {:joined}", "", 500, 0,
		map[string]any{"space": string(spaceID), "joined": pb.JoinStatusJoined})
	if err != nil {
		return
	}
	for _, rec := range records {
		childID := id.RoomID(rec.GetString(pb.FieldChildID))
		if childID == "" || childID == spaceID {
			continue
		}
		if b.hasOtherJoinedParent(ctx, childID, spaceID) {
			continue
		}
		if err := b.LeaveRoom(ctx, childID, "parent space left"); err != nil {
			b.log.Warn().Err(err).Str("room_id", string(childID)).Msg("failed to leave space child")
		}
	}
}

func (b *Bot) hasOtherJoinedParent(_ context.Context, childID, exclude id.RoomID) bool {
	records, err := b.app.FindRecordsByFilter(pb.CollectionSpaceChildren,
		"child_id = {:child} && join_status = {:joined}", "", 50, 0,
		map[string]any{"child": string(childID), "joined": pb.JoinStatusJoined})
	if err != nil {
		return false
	}
	for _, rec := range records {
		spaceID := id.RoomID(rec.GetString(pb.FieldSpaceID))
		if spaceID == exclude {
			continue
		}
		if info, ok := b.roomInfo(spaceID); ok && info.Membership == event.MembershipJoin {
			return true
		}
	}
	return false
}

// LeaveRoom leaves a room and updates the mirror.
func (b *Bot) LeaveRoom(ctx context.Context, roomID id.RoomID, reason string) error {
	b.markIntentionalLeave(roomID)
	leaveCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := b.cli.LeaveRoom(leaveCtx, roomID, &mautrix.ReqLeave{Reason: reason}); err != nil {
		return err
	}
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
		info.Membership = event.MembershipLeave
		if reason != "" {
			info.BlockedReason = reason
		}
	})
	b.persistRoom(snap)
	return nil
}

func serverName(idLike any) string {
	var s string
	switch v := idLike.(type) {
	case id.RoomID:
		s = string(v)
	case id.UserID:
		s = string(v)
	case string:
		s = v
	case id.RoomAlias:
		s = string(v)
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return s[i+1:]
		}
	}
	return ""
}

// WalkSpace joins all permitted children of a space.
func (b *Bot) WalkSpace(ctx context.Context, spaceID id.RoomID) error {
	return b.walkSpace(ctx, spaceID)
}

// StartSpaceWalk runs a hierarchy walk in the background, de-duplicated per
// space. It is safe to call from event handlers.
func (b *Bot) StartSpaceWalk(spaceID id.RoomID) {
	if spaceID == "" {
		return
	}
	b.walkMu.Lock()
	if _, running := b.walking[spaceID]; running {
		b.walkMu.Unlock()
		return
	}
	b.walking[spaceID] = struct{}{}
	b.walkMu.Unlock()

	go func() {
		defer func() {
			b.walkMu.Lock()
			delete(b.walking, spaceID)
			b.walkMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := b.walkSpace(ctx, spaceID); err != nil {
			b.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("space walk failed")
		}
	}()
}
