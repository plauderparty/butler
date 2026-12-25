// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
)

// handleEvent is the single entry point for every synced event.
//
// mautrix dispatches an encrypted envelope first and then, after decryption,
// the plaintext event with the same event ID. The envelope is ignored here so
// exactly one delivery reaches the sink.
func (b *Bot) handleEvent(ctx context.Context, evt *event.Event) {
	if evt == nil {
		return
	}
	if evt.RoomID == "" {
		b.handleAccountData(ctx, evt)
		return
	}
	if evt.Type == event.EventEncrypted {
		return
	}
	// A temporary verification join must never execute commands or trigger
	// automation. State is still folded into the cache so the room does not
	// lose state events while verification is in progress, but state events
	// are not published and messages are ignored until the room is cleared.
	quarantined := b.inviteGuard != nil && b.inviteGuard.blocked(evt.RoomID)
	if quarantined {
		b.log.Debug().Str("room_id", string(evt.RoomID)).Str("event_id", string(evt.ID)).Msg("quarantined room event; mirroring state without automation")
	}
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
	// Never execute commands that arrived as part of the initial sync
	// history. State has already been mirrored above. Live appservice
	// transaction events carry their own explicit context marker.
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
		// Signal the sync loop so the batch is retried instead of silently
		// advancing the token. Never panic from this handler: it also runs in
		// cryptohelper's session-wait goroutine where nothing recovers.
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
			// Never re-panic: mautrix advances the sync token before dispatch,
			// so a panic would drop the rest of the batch.
			b.log.Error().Interface("panic", r).Str("event_id", string(evt.ID)).Msg("tool dispatch panicked")
			b.finishEvent(rec, "failed", fmt.Sprintf("panic: %v", r))
		}
	}()

	b.sink.HandleMatrixEvent(ctx, evt)
	b.finishEvent(rec, "done", "")
}

// isProcessable filters events that can carry a command or tool trigger.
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

func (b *Bot) handleAccountData(ctx context.Context, evt *event.Event) {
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
				info = &RoomInfo{RoomID: roomID, Type: "dm", IsDirect: true, AutoRejoin: b.cfg.Matrix.AutoRejoin}
				b.rooms[roomID] = info
				continue
			}
			info.IsDirect = true
			if info.Type == "" || info.Type == "room" {
				info.Type = "dm"
			}
		}
	}
	b.roomsMu.Unlock()
	b.log.Debug().Msg("refreshed direct chat map from account data")
}

// claimEvent inserts the event into the inbox ledger. fresh is false when the
// event was already processed, which makes homeserver retries idempotent.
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
		// A concurrent insert surfaces as a unique-constraint error; any other
		// failure must be retried, not silently dropped.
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

// RecordEvent is used by replay tooling and tests to feed a synthetic event
// through the same ledger.
func (b *Bot) RecordEvent(ctx context.Context, evt *event.Event) {
	b.handleEvent(ctx, evt)
}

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
	env := b.ContextFor(evt.Sender, evt)
	spaces := make([]id.RoomID, len(env.Spaces))
	copy(spaces, env.Spaces)
	var content json.RawMessage
	if raw, err := json.Marshal(evt.Content.Raw); err == nil {
		content = raw
	}
	stateKey := evt.StateKey
	b.bus.Publish(ctx, events.Event{
		ID:        string(evt.ID),
		Kind:      kind,
		RoomID:    evt.RoomID,
		SpaceIDs:  spaces,
		Actor:     evt.Sender,
		Type:      evt.Type,
		StateKey:  stateKey,
		Timestamp: time.UnixMilli(evt.Timestamp),
		RoomType:  env.Kind,
		IsDM:      env.IsDM,
		IsCall:    env.IsCall,
		IsThread:  env.IsThread,
		Encrypted: env.Encrypted,
		Content:   content,
	})
}

// RoomIDFromString is a small helper for callers that keep room IDs as text.
func RoomIDFromString(s string) id.RoomID { return id.RoomID(s) }
