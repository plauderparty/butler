// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// setMemberLocked updates the in-memory membership map and room member count.
// Callers must hold the room state lock (usually via mutateRoom).
func (b *Bot) setMemberLocked(info *RoomInfo, roomID id.RoomID, userID id.UserID, state MemberState) (prev MemberState, known bool, countChanged bool) {
	if b.members[roomID] == nil {
		b.members[roomID] = make(map[id.UserID]MemberState)
	}
	prev, known = b.members[roomID][userID]
	b.members[roomID][userID] = state
	switch {
	case known && prev.Membership != event.MembershipJoin && state.Membership == event.MembershipJoin:
		info.MemberCount++
		return prev, known, true
	case known && prev.Membership == event.MembershipJoin && state.Membership != event.MembershipJoin:
		if info.MemberCount > 0 {
			info.MemberCount--
		}
		return prev, known, true
	case !known && state.Membership == event.MembershipJoin:
		info.MemberCount++
		return prev, known, true
	default:
		return prev, known, false
	}
}

func (b *Bot) deleteMemberLocked(info *RoomInfo, roomID id.RoomID, userID id.UserID) (prev MemberState, known bool, countChanged bool) {
	members := b.members[roomID]
	if members == nil {
		return MemberState{}, false, false
	}
	prev, known = members[userID]
	if !known {
		return MemberState{}, false, false
	}
	delete(members, userID)
	if prev.Membership == event.MembershipJoin && info.MemberCount > 0 {
		info.MemberCount--
		countChanged = true
	}
	return prev, true, countChanged
}

func cloneMemberStates(in map[id.UserID]MemberState) map[id.UserID]MemberState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[id.UserID]MemberState, len(in))
	for userID, state := range in {
		out[userID] = state
	}
	return out
}

func (b *Bot) saveMemberMirror(u MemberUpdate) error {
	b.memberMirrorMu.Lock()
	defer b.memberMirrorMu.Unlock()
	if err := b.upsertMemberRecord(u); err != nil {
		return err
	}
	return b.upsertUserRecord(u)
}

func (b *Bot) removeMemberMirror(roomID id.RoomID, userID id.UserID) error {
	b.memberMirrorMu.Lock()
	defer b.memberMirrorMu.Unlock()
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionRoomMembers,
		pb.And(pb.Eq(pb.FieldRoom, "room"), pb.Eq(pb.FieldUserID, "user")),
		dbx.Params{"room": string(roomID), "user": string(userID)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return b.app.Delete(rec)
}

func (b *Bot) mirrorMember(roomID id.RoomID, userID id.UserID, state MemberState, info RoomInfo) {
	err := b.saveMemberMirror(MemberUpdate{
		RoomID:      roomID,
		UserID:      userID,
		Membership:  state.Membership,
		DisplayName: state.DisplayName,
		PowerLevel:  info.ActorPowerLevel(userID),
	})
	if err != nil {
		b.log.Debug().Err(err).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("failed to mirror member")
	}
}

func (b *Bot) removeMirroredMember(roomID id.RoomID, userID id.UserID) {
	if err := b.removeMemberMirror(roomID, userID); err != nil {
		b.log.Debug().Err(err).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("failed to remove mirrored member")
	}
}

// applyMemberSnapshot updates one member from an authoritative homeserver
// lookup. present=false removes a stale cached membership (no member event).
func (b *Bot) applyMemberSnapshot(roomID id.RoomID, userID id.UserID, state MemberState, present bool) {
	var prev MemberState
	var known, countChanged bool
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
		if present {
			prev, known, countChanged = b.setMemberLocked(info, roomID, userID, state)
		} else {
			prev, known, countChanged = b.deleteMemberLocked(info, roomID, userID)
		}
	})
	if countChanged {
		b.persistRoom(snap)
	}
	if !present {
		if known {
			b.removeMirroredMember(roomID, userID)
		}
		return
	}
	if !known || prev != state {
		b.mirrorMember(roomID, userID, state, snap)
	}
}

// RefreshMember fetches the current membership state of one user in a room
// from the homeserver and updates the local cache and mirror. A user with no
// member state event is reported as unknown and removed from the cache.
func (b *Bot) RefreshMember(ctx context.Context, roomID id.RoomID, userID id.UserID) (MemberState, bool, error) {
	if roomID == "" || userID == "" {
		return MemberState{}, false, errors.New("room and user are required")
	}
	cli := b.Client()
	if cli == nil {
		return MemberState{}, false, errors.New("matrix client is not connected")
	}
	var content event.MemberEventContent
	if err := cli.StateEvent(ctx, roomID, event.StateMember, string(userID), &content); err != nil {
		if errors.Is(err, mautrix.MNotFound) {
			b.applyMemberSnapshot(roomID, userID, MemberState{}, false)
			return MemberState{}, false, nil
		}
		return MemberState{}, false, err
	}
	if content.Membership == "" {
		return MemberState{}, false, errors.New("homeserver returned an empty membership state")
	}
	state := MemberState{Membership: content.Membership, DisplayName: content.Displayname}
	b.applyMemberSnapshot(roomID, userID, state, true)
	return state, true, nil
}

func (b *Bot) replaceRoomMembers(roomID id.RoomID, next map[id.UserID]MemberState) {
	if next == nil {
		next = make(map[id.UserID]MemberState)
	}
	var old map[id.UserID]MemberState
	countChanged := false
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
		old = cloneMemberStates(b.members[roomID])
		b.members[roomID] = next
		count := countJoinedMembers(next)
		countChanged = count != info.MemberCount
		info.MemberCount = count
	})
	if countChanged {
		b.persistRoom(snap)
	}
	for userID, state := range next {
		prev, known := old[userID]
		if known && prev == state {
			continue
		}
		b.mirrorMember(roomID, userID, state, snap)
	}
	for userID := range old {
		if _, ok := next[userID]; !ok {
			b.removeMirroredMember(roomID, userID)
		}
	}
}

// reconcileMemberCache refreshes membership from the homeserver once after a
// connection is established. Subsequent changes arrive through normal events.
func (b *Bot) reconcileMemberCache(ctx context.Context) {
	cli := b.Client()
	if cli == nil {
		return
	}
	roomIDs := b.RoomIDs()
	joined := make([]id.RoomID, 0, len(roomIDs))
	for _, roomID := range roomIDs {
		if info, ok := b.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
			joined = append(joined, roomID)
		}
	}
	for _, roomID := range joined {
		if ctx.Err() != nil {
			return
		}
		roomCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		resp, err := cli.Members(roomCtx, roomID)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh room members")
			continue
		}
		next := make(map[id.UserID]MemberState, len(resp.Chunk))
		for _, evt := range resp.Chunk {
			if evt == nil || evt.StateKey == nil || *evt.StateKey == "" {
				continue
			}
			content := evt.Content.AsMember()
			if content == nil || content.Membership == "" {
				continue
			}
			next[id.UserID(*evt.StateKey)] = MemberState{
				Membership:  content.Membership,
				DisplayName: content.Displayname,
			}
		}
		b.replaceRoomMembers(roomID, next)
	}
}
