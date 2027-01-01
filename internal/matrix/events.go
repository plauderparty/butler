// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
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
		b.stickyDecrypt.stash(evt)
		return
	}
	// State events are still folded so the projection can learn that a room
	// became protected. No protected-room content or actor ever reaches the
	// inbox, event bus, observers or command sink.
	if evt.Type != event.StateMember && b.IsProtectedUser(evt.Sender) {
		return
	}
	if b.IsProtectedRoom(evt.RoomID) && evt.Type != event.StateMember {
		return
	}
	quarantined := b.IsQuarantined(evt.RoomID)
	stickyMembership := evt.StateKey == nil && isRTCMemberEventType(evt.Type.Type)
	if evt.StateKey != nil {
		var previous event.Membership
		var member id.UserID
		if evt.Type == event.StateMember && evt.StateKey != nil {
			member = id.UserID(*evt.StateKey)
			if state, ok := b.Member(evt.RoomID, member); ok {
				previous = state.Membership
			}
		}
		b.applyStateGuarded(evt)
		if evt.Type == event.StateMember {
			b.rememberDirectInvite(evt)
			b.classifyDirectRoom(evt.RoomID)
		}
		if !quarantined {
			b.publishStateEventWithTransition(ctx, evt, previous, member)
		}
		if evt.Type == event.StateCreate && !b.RoomMetadataFresh(evt.RoomID) {
			b.markRoomMetadataStale(evt.RoomID)
		}
	} else if stickyMembership {
		changed := b.applyStickyCallMemberEvent(evt)
		if !quarantined && changed {
			b.publishEvent(ctx, events.KindCallMember, evt)
		}
	}
	if quarantined {
		return
	}
	if stickyMembership {
		return
	}
	if evt.Type == event.StateMember && evt.StateKey != nil &&
		*evt.StateKey == string(b.UserID()) && evt.Content.AsMember().Membership == event.MembershipInvite {
		b.publishEvent(ctx, events.KindInvite, evt)
	}
	if b.IsProtectedRoom(evt.RoomID) || b.IsProtectedUser(evt.Sender) {
		return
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
	if b.messageObserver != nil && !b.IsProtectedRoom(evt.RoomID) && !b.IsProtectedUser(evt.Sender) {
		b.messageObserver(ctx, evt)
	}
	b.publishEvent(ctx, events.KindMessage, evt)
	defer func() {
		if r := recover(); r != nil {
			b.log.Error().Interface("panic", r).Str("event_id", string(evt.ID)).Msg("command dispatch panicked")
			b.finishEvent(rec, pb.InboxFailed, fmt.Sprintf("panic: %v", r))
		}
	}()
	b.sink.HandleMatrixEvent(ctx, evt)
	b.finishEvent(rec, pb.InboxDone, "")
}

const inboxMaxAttempts = 3

func isProcessable(evt *event.Event) bool {
	switch evt.Type {
	case event.EventMessage, event.EventReaction:
		return true
	default:
		return false
	}
}

func (b *Bot) handleAccountData(evt *event.Event) {
	if evt.Type != event.AccountDataDirectChats || evt.Content.Raw == nil {
		return
	}
	b.applyDirectChatsRaw(evt.Content.Raw)
}

// loadDirectChats reads Butler's own m.direct account data before room
// projections are rebuilt from homeserver state. Missing or malformed account
// data is non-fatal; sync may deliver it later and structural DM detection
// still runs after member caches are loaded.
func (b *Bot) loadDirectChats(ctx context.Context) {
	cli := b.Client()
	if cli == nil {
		return
	}
	var raw map[string]any
	loadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := cli.GetAccountData(loadCtx, event.AccountDataDirectChats.Type, &raw)
	if err != nil {
		if !errors.Is(err, mautrix.MNotFound) {
			b.log.Debug().Err(err).Msg("failed to load m.direct account data")
		}
		return
	}
	b.applyDirectChatsRaw(raw)
}

func (b *Bot) applyDirectChatsRaw(raw map[string]any) {
	next := make(map[id.RoomID]bool)
	peers := make(map[id.RoomID]id.UserID)
	for key, value := range raw {
		rooms, ok := value.([]any)
		if !ok {
			// Malformed m.direct must not clear existing DM markers.
			return
		}
		for _, rawRoom := range rooms {
			room, ok := rawRoom.(string)
			if !ok {
				return
			}
			if room != "" {
				next[id.RoomID(room)] = true
				if key != "" {
					peers[id.RoomID(room)] = id.UserID(key)
				}
			}
		}
	}
	b.directMu.Lock()
	b.directRooms = next
	b.directPeers = peers
	b.directMu.Unlock()
	// Matrix account data is current state, not a separate durable list. Apply
	// it directly to known room projections and let later room events update
	// rooms discovered after this account-data event.
	b.roomsMu.Lock()
	for roomID, info := range b.rooms {
		if next[roomID] {
			info.IsDirect = true
			if info.Type == "" || info.Type == pb.RoomTypeRoom {
				info.Type = pb.RoomTypeDM
			}
		} else if info.IsDirect && info.Type == pb.RoomTypeDM {
			info.IsDirect = false
			info.Type = pb.RoomTypeRoom
		}
	}
	b.roomsMu.Unlock()
}

// IsDirectRoom reports whether the bot's account data currently marks roomID
// as a direct chat.
func (b *Bot) IsDirectRoom(roomID id.RoomID) bool {
	b.directMu.RLock()
	defer b.directMu.RUnlock()
	return b.directRooms[roomID]
}

func (b *Bot) claimEvent(ctx context.Context, evt *event.Event) (rec *core.Record, fresh bool, err error) {
	source := pb.InboxSourceSync
	if hasLiveEventContext(ctx) {
		source = pb.InboxSourceTransaction
	}
	record, created, err := recordutil.FindOrNew(b.app, pb.CollectionInbox,
		pb.Eq(pb.FieldEventID, "id"), dbx.Params{"id": string(evt.ID)})
	if err != nil {
		return nil, false, err
	}
	if !created {
		status := record.GetString(pb.FieldStatus)
		if status == pb.InboxDone || status == pb.InboxSkipped || status == pb.InboxFailed {
			return record, false, nil
		}
		attempts := record.GetInt(pb.FieldAttempts)
		if attempts >= inboxMaxAttempts {
			record.Set(pb.FieldStatus, pb.InboxFailed)
			record.Set(pb.FieldLastError, "exceeded inbox processing attempt limit")
			if saveErr := b.app.Save(record); saveErr != nil {
				return nil, false, saveErr
			}
			return record, false, nil
		}
		record.Set(pb.FieldStatus, pb.InboxProcessing)
		record.Set(pb.FieldAttempts, attempts+1)
		if err := b.app.Save(record); err != nil {
			return nil, false, err
		}
		return record, true, nil
	}
	rec = record
	rec.Set(pb.FieldEventID, string(evt.ID))
	rec.Set(pb.FieldRoomID, string(evt.RoomID))
	rec.Set(pb.FieldEventType, evt.Type.Type)
	rec.Set(pb.FieldSender, string(evt.Sender))
	rec.Set(pb.FieldOriginServerTS, evt.Timestamp)
	rec.Set(pb.FieldSource, source)
	rec.Set(pb.FieldStatus, pb.InboxProcessing)
	rec.Set(pb.FieldAttempts, 1)
	if err := b.app.Save(rec); err != nil {
		if existing, ferr := b.app.FindFirstRecordByFilter(pb.CollectionInbox,
			pb.Eq(pb.FieldEventID, "id"), map[string]any{"id": string(evt.ID)}); ferr == nil {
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
	rec.Set(pb.FieldLastError, truncateErrorMessage(lastErr))
	rec.Set(pb.FieldProcessedAt, pb.Now())
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Str("event_id", rec.GetString(pb.FieldEventID)).Msg("failed to finish inbox event")
	}
}

func (b *Bot) publishStateEvent(ctx context.Context, evt *event.Event) {
	b.publishStateEventWithTransition(ctx, evt, "", "")
}

func (b *Bot) publishStateEventWithTransition(ctx context.Context, evt *event.Event, previous event.Membership, member id.UserID) {
	b.publishEventWithMembership(ctx, stateEventKind(evt), evt, previous, member)
}

func stateEventKind(evt *event.Event) events.Kind {
	switch {
	case isRTCSlotStateEventType(evt.Type.Type) || isLegacyCallMemberStateEventType(evt.Type.Type):
		return events.KindCallMember
	case evt.Type == event.StateMember:
		return events.KindMember
	case evt.Type == event.StateSpaceChild:
		return events.KindSpaceChild
	case evt.Type == event.StateTombstone:
		return events.KindRoomUpgrade
	default:
		return events.KindState
	}
}

func (b *Bot) publishEvent(ctx context.Context, kind events.Kind, evt *event.Event) {
	b.publishEventWithMembership(ctx, kind, evt, "", "")
}

func (b *Bot) publishEventWithMembership(ctx context.Context, kind events.Kind, evt *event.Event, previous event.Membership, member id.UserID) {
	if b.bus == nil || evt == nil {
		return
	}
	if b.IsProtectedRoom(evt.RoomID) {
		// The membership change that sealed the room must still wake snapshot
		// consumers, but no content or actor from the room reaches features.
		if evt.Type == event.StateMember {
			// No room ID, actor or content is exposed; this only wakes snapshot
			// rebuilders so the newly sealed room disappears from derived views.
			b.bus.Publish(ctx, events.Event{Kind: events.KindRoomMetadata, Timestamp: time.Now()})
		}
		return
	}
	info, _ := b.roomInfo(evt.RoomID)
	var content json.RawMessage
	if raw, err := json.Marshal(evt.Content.Raw); err == nil {
		content = raw
	}
	stateKey := evt.StateKey
	eventMembership := event.Membership("")
	if evt.Type == event.StateMember {
		eventMembership = evt.Content.AsMember().Membership
		if member == "" && stateKey != nil {
			member = id.UserID(*stateKey)
		}
	}
	b.bus.Publish(ctx, events.Event{
		ID:                 string(evt.ID),
		Kind:               kind,
		RoomID:             evt.RoomID,
		Actor:              evt.Sender,
		Type:               evt.Type,
		StateKey:           stateKey,
		Timestamp:          time.UnixMilli(evt.Timestamp),
		RoomType:           info.Kind(),
		IsDM:               info.IsDM(),
		Encrypted:          info.Encrypted,
		Replayed:           hasReplayEventContext(ctx),
		Content:            content,
		PreviousMembership: previous,
		Membership:         eventMembership,
		Member:             member,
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

// Members returns a copy of the cached membership states for a room.
func (b *Bot) Members(roomID id.RoomID) map[id.UserID]MemberState {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	out := make(map[id.UserID]MemberState, len(b.members[roomID]))
	for userID, state := range b.members[roomID] {
		out[userID] = state
	}
	return out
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

func (b *Bot) applyStickyCallMemberEvent(evt *event.Event) bool {
	var changed bool
	b.mutateRoom(evt.RoomID, func(info *RoomInfo) {
		changed = applyStickyCallMember(info, evt, time.Now())
	})
	return changed
}

// UpdateRoomMeta applies an internal bookkeeping change to the disposable cache.
func (b *Bot) UpdateRoomMeta(roomID id.RoomID, fn func(*RoomInfo)) {
	b.mutateRoom(roomID, fn)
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
