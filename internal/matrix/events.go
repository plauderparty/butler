// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
)

// handleEvent is the single entry point for synced events.
func (b *Bot) handleEvent(ctx context.Context, evt *event.Event) {
	if evt == nil {
		return
	}
	if evt.RoomID == "" {
		b.handleAccountData(evt)
		return
	}
	if evt.Type == event.EventEncrypted {
		return
	}
	quarantined := b.IsQuarantined(evt.RoomID)
	if evt.Type.Class == event.StateEventType {
		b.applyStateGuarded(ctx, evt, quarantined)
		if !quarantined {
			b.publishStateEvent(ctx, evt)
		}
	}
	if quarantined {
		return
	}
	if evt.Type == event.StateMember && evt.StateKey != nil &&
		*evt.StateKey == string(b.UserID()) && evt.Content.AsMember().Membership == event.MembershipInvite {
		b.publishEvent(ctx, events.KindInvite, evt)
	}
	if evt.Sender == b.UserID() {
		return
	}
	if !isProcessable(evt) {
		return
	}
	if !hasLiveEventContext(ctx) {
		if since, _ := ctx.Value(mautrix.SyncTokenContextKey).(string); since == "" {
			return
		}
	}
	if b.sink == nil {
		return
	}
	rec, fresh, err := b.claimEvent(ctx, evt)
	if err != nil {
		b.log.Warn().Err(err).Str("event_id", string(evt.ID)).Msg("failed to claim event; retrying batch")
		b.syncErr.Store(err.Error())
		return
	}
	if !fresh {
		return
	}
	b.publishEvent(ctx, events.KindMessage, evt)
	defer func() {
		if r := recover(); r != nil {
			b.log.Error().Interface("panic", r).Str("event_id", string(evt.ID)).Msg("command dispatch panicked")
			b.finishEvent(rec, "failed", fmt.Sprintf("panic: %v", r))
		}
	}()
	b.sink.HandleMatrixEvent(ctx, evt)
	b.finishEvent(rec, "done", "")
}

func isProcessable(evt *event.Event) bool {
	if evt.Type.Class == event.MessageEventType {
		return true
	}
	switch evt.Type {
	case event.EventMessage, event.EventEncrypted:
		return true
	}
	return false
}

func (b *Bot) handleAccountData(evt *event.Event) {
	if evt.Type != event.AccountDataDirectChats {
		return
	}
	direct := evt.Content.AsDirectChats()
	if direct == nil {
		return
	}
	b.roomsMu.Lock()
	for _, rooms := range *direct {
		for _, roomID := range rooms {
			info := b.rooms[roomID]
			if info == nil {
				info = &RoomInfo{RoomID: roomID, Type: pb.RoomTypeDM, IsDirect: true}
				b.rooms[roomID] = info
				continue
			}
			info.IsDirect = true
			if info.Type == "" || info.Type == pb.RoomTypeRoom {
				info.Type = pb.RoomTypeDM
			}
		}
	}
	b.roomsMu.Unlock()
}

func (b *Bot) claimEvent(ctx context.Context, evt *event.Event) (rec *core.Record, fresh bool, err error) {
	source := "sync"
	if hasLiveEventContext(ctx) {
		source = "transaction"
	}
	existing, err := b.app.FindFirstRecordByFilter(pb.CollectionInbox,
		"event_id = {:id}", map[string]any{"id": string(evt.ID)})
	if err == nil {
		status := existing.GetString(pb.FieldStatus)
		if status == "done" || status == "skipped" {
			return existing, false, nil
		}
		existing.Set(pb.FieldStatus, "processing")
		existing.Set(pb.FieldAttempts, existing.GetInt(pb.FieldAttempts)+1)
		if err := b.app.Save(existing); err != nil {
			return nil, false, err
		}
		return existing, true, nil
	}
	collection, err := b.app.FindCollectionByNameOrId(pb.CollectionInbox)
	if err != nil {
		return nil, false, err
	}
	rec = core.NewRecord(collection)
	rec.Set(pb.FieldEventID, string(evt.ID))
	rec.Set(pb.FieldRoomID, string(evt.RoomID))
	rec.Set(pb.FieldEventType, evt.Type.Type)
	rec.Set(pb.FieldSender, string(evt.Sender))
	rec.Set(pb.FieldOriginServerTS, evt.Timestamp)
	rec.Set(pb.FieldSource, source)
	rec.Set(pb.FieldStatus, "processing")
	rec.Set(pb.FieldAttempts, 1)
	if raw, err := json.Marshal(evt); err == nil {
		var obj any
		if json.Unmarshal(raw, &obj) == nil {
			rec.Set(pb.FieldRaw, obj)
		}
	}
	if err := b.app.Save(rec); err != nil {
		if existing, ferr := b.app.FindFirstRecordByFilter(pb.CollectionInbox,
			"event_id = {:id}", map[string]any{"id": string(evt.ID)}); ferr == nil {
			return existing, false, nil
		}
		return nil, false, err
	}
	return rec, true, nil
}

func (b *Bot) finishEvent(rec *core.Record, status, lastErr string) {
	if rec == nil {
		return
	}
	rec.Set(pb.FieldStatus, status)
	rec.Set(pb.FieldLastError, lastErr)
	rec.Set(pb.FieldProcessedAt, pb.Now())
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Str("event_id", rec.GetString(pb.FieldEventID)).Msg("failed to finish inbox event")
	}
}

func (b *Bot) RecordEvent(ctx context.Context, evt *event.Event) { b.handleEvent(ctx, evt) }

func (b *Bot) publishStateEvent(ctx context.Context, evt *event.Event) {
	kind := events.KindState
	switch evt.Type {
	case event.StateMember:
		kind = events.KindMember
	case event.StateSpaceChild:
		kind = events.KindSpaceChild
	case event.StateTombstone:
		kind = events.KindRoomUpgrade
	}
	b.publishEvent(ctx, kind, evt)
}

func (b *Bot) publishEvent(ctx context.Context, kind events.Kind, evt *event.Event) {
	if b.bus == nil || evt == nil {
		return
	}
	info, _ := b.roomInfo(evt.RoomID)
	var content json.RawMessage
	if raw, err := json.Marshal(evt.Content.Raw); err == nil {
		content = raw
	}
	stateKey := evt.StateKey
	b.bus.Publish(ctx, events.Event{
		ID:        string(evt.ID),
		Kind:      kind,
		RoomID:    evt.RoomID,
		Actor:     evt.Sender,
		Type:      evt.Type,
		StateKey:  stateKey,
		Timestamp: time.UnixMilli(evt.Timestamp),
		RoomType:  info.Kind(),
		IsDM:      info.IsDirect || info.Kind() == pb.RoomTypeDM,
		Encrypted: info.Encrypted,
		Content:   content,
	})
}

func (b *Bot) roomInfo(roomID id.RoomID) (RoomInfo, bool) {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	info, ok := b.rooms[roomID]
	if !ok {
		return RoomInfo{}, false
	}
	return cloneRoomInfo(info), true
}

// RoomInfo returns a copy of the cached room snapshot.
func (b *Bot) RoomInfo(roomID id.RoomID) (RoomInfo, bool) { return b.roomInfo(roomID) }

// Member returns the cached membership state of a user in a room.
func (b *Bot) Member(roomID id.RoomID, userID id.UserID) (MemberState, bool) {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	members := b.members[roomID]
	if members == nil {
		return MemberState{}, false
	}
	state, ok := members[userID]
	return state, ok
}

// JoinedMembers returns the local cached set of joined user IDs in a room.
func (b *Bot) JoinedMembers(roomID id.RoomID) []id.UserID {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	out := make([]id.UserID, 0)
	for userID, state := range b.members[roomID] {
		if state.Membership == event.MembershipJoin {
			out = append(out, userID)
		}
	}
	return out
}

// ActiveCallCount counts distinct users with an unexpired m.call.member state.
func (b *Bot) ActiveCallCount(roomID id.RoomID, now time.Time) int {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	info := b.rooms[roomID]
	if info == nil {
		return 0
	}
	count := 0
	for _, member := range info.CallMembers {
		if member.ExpiresAt.After(now) {
			count++
		}
	}
	return count
}

// UpdateRoomMeta applies an internal bookkeeping change and persists it.
func (b *Bot) UpdateRoomMeta(roomID id.RoomID, fn func(*RoomInfo)) {
	snap := b.mutateRoom(roomID, fn)
	b.persistRoom(snap)
}

// RoomIDs returns all cached room IDs in deterministic order.
func (b *Bot) RoomIDs() []id.RoomID {
	b.roomsMu.RLock()
	out := make([]id.RoomID, 0, len(b.rooms))
	for roomID := range b.rooms {
		out = append(out, roomID)
	}
	b.roomsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
