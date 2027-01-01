// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) requestClose(ctx context.Context, rec RoomRecord, reason string) error {
	updated, err := f.updateRecord(ctx, id.UserID(rec.Owner), func(current *RoomRecord) (bool, error) {
		if current.RoomID != rec.RoomID {
			return false, errors.New("your temporary voice room changed; please try again")
		}
		if current.Closing {
			return false, nil
		}
		current.Closing = true
		current.CloseReason = reason
		return true, nil
	})
	if errors.Is(err, errRecordMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.closeRecord(ctx, updated, reason)
}

func (f *Feature) closeRecord(ctx context.Context, rec RoomRecord, reason string) error {
	roomID := id.RoomID(rec.RoomID)
	if !f.beginClose(roomID) {
		return nil
	}
	defer f.endClose(roomID)
	current, err := f.updateRecord(ctx, id.UserID(rec.Owner), func(current *RoomRecord) (bool, error) {
		if current.RoomID != string(roomID) || current.Closing {
			return false, nil
		}
		current.Closing = true
		current.CloseReason = reason
		return true, nil
	})
	if errors.Is(err, errRecordMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.RoomID != string(roomID) {
		return nil
	}
	if reason == "" {
		reason = current.CloseReason
	}
	if reason == "" {
		reason = "temporary voice room closed"
	}
	done, err := f.cleanupRoomResources(ctx, current, reason)
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("temporary voice room cleanup failed; will retry")
		return err
	}
	if !done {
		return nil
	}
	if err := f.deleteRecordIfRoom(ctx, id.UserID(current.Owner), roomID); err != nil {
		return err
	}
	f.log.Info().Str("room_id", string(roomID)).Str("owner", current.Owner).Str("reason", current.CloseReason).Msg("temporary voice room deleted")
	return nil
}

func (f *Feature) beginClose(roomID id.RoomID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closing[roomID] {
		return false
	}
	f.closing[roomID] = true
	return true
}

func (f *Feature) endClose(roomID id.RoomID) {
	f.mu.Lock()
	delete(f.closing, roomID)
	f.mu.Unlock()
}

func (f *Feature) unlinkSpace(ctx context.Context, roomID id.RoomID, destinationID string) error {
	if destinationID == "" {
		return nil
	}
	if err := f.host.Actions().RemoveSpaceLink(ctx, id.RoomID(destinationID), roomID); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Str("subspace_id", destinationID).Msg("failed to remove Space link for temporary voice room")
		return err
	}
	return nil
}

func (f *Feature) retireInactiveRecord(ctx context.Context, rec RoomRecord) {
	if err := f.unlinkSpace(ctx, id.RoomID(rec.RoomID), rec.DestinationID); err != nil {
		f.log.Warn().Err(err).Str("room_id", rec.RoomID).Msg("failed to remove inactive temporary voice room Space link")
	}
	if err := f.deleteRecordIfRoom(ctx, id.UserID(rec.Owner), id.RoomID(rec.RoomID)); err != nil {
		f.log.Warn().Err(err).Str("room_id", rec.RoomID).Msg("failed to delete inactive temporary voice room record")
	}
}

func kickable(membership event.Membership) bool {
	switch membership {
	case event.MembershipJoin, event.MembershipInvite, event.MembershipKnock:
		return true
	default:
		return false
	}
}

// cleanupRoomResources performs the idempotent destructive cleanup of a
// temporary room. It returns done=false without error when a bounded kick
// budget deferred the remaining work to a later cycle.
func (f *Feature) cleanupRoomResources(ctx context.Context, rec RoomRecord, reason string) (bool, error) {
	roomID := id.RoomID(rec.RoomID)
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		_ = f.unlinkSpace(ctx, roomID, rec.DestinationID)
		return true, nil
	}
	// Remove the Space link before kicking members so member-follow stops
	// managing the room. The room is still made inaccessible and Butler still
	// leaves if the link cannot be removed; the obligation stays retryable.
	if err := f.unlinkSpace(ctx, roomID, rec.DestinationID); err != nil {
		return false, fmt.Errorf("remove Space link: %w", err)
	}
	if err := f.host.Actions().SetRoomJoinRule(ctx, roomID, framework.JoinRuleInvite); err != nil {
		return false, fmt.Errorf("make room invite-only: %w", err)
	}
	return f.evictAndLeaveRoom(ctx, roomID, reason)
}

// evictAndLeaveRoom removes every other member and then makes Butler leave.
// It returns done=false without error when the bounded kick budget defers the
// remaining work.
func (f *Feature) evictAndLeaveRoom(ctx context.Context, roomID id.RoomID, reason string) (bool, error) {
	if f.host.Ready() {
		if err := f.host.Rooms().RefreshState(ctx, roomID, ""); err != nil {
			return false, fmt.Errorf("refresh room membership before cleanup: %w", err)
		}
	}
	members := f.host.Rooms().Members(roomID)
	users := make([]id.UserID, 0, len(members))
	for userID, state := range members {
		if userID == f.host.UserID() || !kickable(state.Membership) {
			continue
		}
		users = append(users, userID)
	}
	sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
	for _, userID := range users {
		if !f.kickLimit.Allow("kicks") {
			return false, nil
		}
		if err := f.host.Actions().KickUser(ctx, roomID, userID, reason); err != nil {
			live, known, checkErr := f.host.Rooms().RefreshMember(ctx, roomID, userID)
			if checkErr != nil {
				return false, fmt.Errorf("verify removal of %s: %w", userID, checkErr)
			}
			if known && kickable(live.Membership) {
				return false, fmt.Errorf("remove %s from room: %w", userID, err)
			}
		}
	}
	for userID, state := range f.host.Rooms().Members(roomID) {
		if userID != f.host.UserID() && kickable(state.Membership) {
			return false, nil
		}
	}
	if err := f.host.Actions().Leave(ctx, roomID, reason); err != nil {
		live, known, checkErr := f.host.Rooms().RefreshMember(ctx, roomID, f.host.UserID())
		if checkErr == nil && (!known || live.Membership != event.MembershipJoin) {
			return true, nil
		}
		return false, fmt.Errorf("leave room: %w", err)
	}
	return true, nil
}

func (f *Feature) reconcile(ctx context.Context) {
	f.reconcileOrphans(ctx)
	records, err := f.listRecords(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load temporary voice-room records")
		return
	}
	for _, rec := range records {
		if ctx.Err() != nil {
			return
		}
		if rec.Closing {
			if err := f.closeRecord(ctx, rec, rec.CloseReason); err != nil {
				f.log.Warn().Err(err).Str("room_id", rec.RoomID).Msg("retrying temporary voice room close failed")
			}
			continue
		}
		roomID := id.RoomID(rec.RoomID)
		info, ok := f.host.Rooms().Info(roomID)
		if ok && info.Membership != event.MembershipJoin {
			f.retireInactiveRecord(ctx, rec)
			continue
		}
		f.mu.Lock()
		refreshed := f.refreshed[roomID]
		f.mu.Unlock()
		startupReset := false
		if !refreshed {
			if err := f.host.Rooms().RefreshState(ctx, roomID, ""); err != nil {
				f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh temporary voice room state")
				continue
			}
			f.mu.Lock()
			f.refreshed[roomID] = true
			f.mu.Unlock()
			startupReset = true
			info, ok = f.host.Rooms().Info(roomID)
		}
		if !ok || info.Membership != event.MembershipJoin {
			f.retireInactiveRecord(ctx, rec)
			continue
		}
		now := f.now().UTC()
		active := f.host.Rooms().ActiveCallMembers(roomID, now)
		for userID := range active {
			if userID == f.host.UserID() {
				delete(active, userID)
			}
		}
		if len(active) > 0 {
			if rec.EmptySince != nil {
				if _, _, err := f.mutateRecordIfRoom(ctx, rec, func(current *RoomRecord) (bool, error) {
					if current.Closing || current.EmptySince == nil {
						return false, nil
					}
					current.EmptySince = nil
					return true, nil
				}); err != nil {
					f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to update voice room call activity")
				}
			}
			continue
		}
		if !f.host.Rooms().Fresh(roomID) {
			if err := f.host.Rooms().RefreshMetadata(ctx, roomID); err != nil {
				f.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("deferring voice room expiry until room metadata is fresh")
				continue
			}
		}
		if rec.EmptySince == nil || startupReset {
			empty := now
			updated, exists, err := f.mutateRecordIfRoom(ctx, rec, func(current *RoomRecord) (bool, error) {
				if current.Closing || (!startupReset && current.EmptySince != nil) {
					return false, nil
				}
				current.EmptySince = &empty
				return true, nil
			})
			if err != nil {
				f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to update voice room empty timestamp")
				continue
			}
			if !exists {
				continue
			}
			rec = updated
			continue
		}
		if rec.EmptySince == nil || now.Sub(*rec.EmptySince) < emptyGrace {
			continue
		}
		closing, exists, err := f.mutateRecordIfRoom(ctx, rec, func(current *RoomRecord) (bool, error) {
			if current.Closing {
				return false, nil
			}
			current.Closing = true
			current.CloseReason = "call empty for one minute"
			return true, nil
		})
		if err != nil {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to mark voice room closing")
			continue
		}
		if !exists {
			continue
		}
		if err := f.closeRecord(ctx, closing, closing.CloseReason); err != nil {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("temporary voice room expiry cleanup failed")
		}
	}
}

// reconcileOrphans scans bot-created call rooms once after startup for the
// feature marker. A record missing because of a crash between room creation
// and persistence is adopted, so it still expires and cannot squat capacity.
func (f *Feature) reconcileOrphans(ctx context.Context) {
	f.mu.Lock()
	if f.scanned {
		f.mu.Unlock()
		return
	}
	f.mu.Unlock()
	records, err := f.listRecords(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to list voice-room records for orphan scan")
		return
	}
	byRoom := make(map[id.RoomID]bool, len(records))
	byOwner := make(map[id.UserID]RoomRecord, len(records))
	for _, rec := range records {
		byRoom[id.RoomID(rec.RoomID)] = true
		byOwner[id.UserID(rec.Owner)] = rec
	}
	complete := true
	for _, roomID := range f.host.Rooms().IDs() {
		if ctx.Err() != nil {
			return
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Kind() != framework.RoomTypeCall || info.Membership != event.MembershipJoin {
			continue
		}
		if info.Creator != "" && info.Creator != f.host.UserID() {
			continue
		}
		if byRoom[roomID] {
			continue
		}
		content, found, err := f.host.Rooms().StateEvent(ctx, roomID, framework.TemporaryRoomMarkerType, "")
		if err != nil {
			complete = false
			f.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to read voice-room marker")
			continue
		}
		if !found {
			continue
		}
		rec, ok := parseMarker(roomID, content)
		if !ok {
			continue
		}
		now := f.now().UTC()
		rec.EmptySince = &now
		if existing, exists := byOwner[id.UserID(rec.Owner)]; exists {
			if existing.RoomID != rec.RoomID {
				// The owner already has a newer active room. Clean up the
				// orphan without overwriting the owner's record.
				if done, err := f.cleanupRoomResources(ctx, rec, "duplicate temporary voice room recovered"); err != nil {
					complete = false
					f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to clean duplicate temporary voice room")
				} else if done {
					f.log.Info().Str("room_id", string(roomID)).Msg("cleaned duplicate unreferenced temporary voice room")
				} else {
					complete = false
				}
			}
			continue
		}
		if err := f.putRecord(ctx, rec); err != nil {
			f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to adopt orphan temporary voice room")
			continue
		}
		byRoom[roomID] = true
		byOwner[id.UserID(rec.Owner)] = rec
		f.log.Info().Str("room_id", string(roomID)).Str("owner", rec.Owner).Msg("adopted orphan temporary voice room")
	}
	if complete {
		f.mu.Lock()
		f.scanned = true
		f.mu.Unlock()
	}
}
