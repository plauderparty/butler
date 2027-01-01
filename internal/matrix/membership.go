// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// setMemberLocked updates the in-memory membership map and room member count.
// Callers must hold the room state lock (usually via mutateRoom).
func (b *Bot) setMemberLocked(info *RoomInfo, roomID id.RoomID, userID id.UserID, state MemberState) {
	if b.members[roomID] == nil {
		b.members[roomID] = make(map[id.UserID]MemberState)
	}
	prev, known := b.members[roomID][userID]
	b.members[roomID][userID] = state
	switch {
	case known && prev.Membership != event.MembershipJoin && state.Membership == event.MembershipJoin:
		info.MemberCount++
	case known && prev.Membership == event.MembershipJoin && state.Membership != event.MembershipJoin:
		if info.MemberCount > 0 {
			info.MemberCount--
		}
	case !known && state.Membership == event.MembershipJoin:
		info.MemberCount++
	}
}

func (b *Bot) deleteMemberLocked(info *RoomInfo, roomID id.RoomID, userID id.UserID) {
	members := b.members[roomID]
	if members == nil {
		return
	}
	prev, known := members[userID]
	if !known {
		return
	}
	delete(members, userID)
	if prev.Membership == event.MembershipJoin && info.MemberCount > 0 {
		info.MemberCount--
	}
}

// applyMemberSnapshot updates one member from an authoritative homeserver
// lookup. present=false removes a stale cached membership (no member event).
func (b *Bot) applyMemberSnapshot(roomID id.RoomID, userID id.UserID, state MemberState, present bool) {
	b.mutateRoom(roomID, func(info *RoomInfo) {
		if present {
			b.setMemberLocked(info, roomID, userID, state)
		} else {
			b.deleteMemberLocked(info, roomID, userID)
		}
	})
}

// RefreshMember fetches the current membership state of one user in a room
// from the homeserver and updates the disposable local projection. A user with no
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
	if b.membersComplete == nil {
		b.membersComplete = make(map[id.RoomID]bool)
	}
	b.mutateRoom(roomID, func(info *RoomInfo) {
		b.members[roomID] = next
		b.membersComplete[roomID] = true
		info.MemberCount = countJoinedMembers(next)
	})
	b.classifyDirectRoom(roomID)
}

func (b *Bot) markMembersComplete(roomID id.RoomID) {
	b.roomsMu.Lock()
	if b.membersComplete == nil {
		b.membersComplete = make(map[id.RoomID]bool)
	}
	b.membersComplete[roomID] = true
	b.roomsMu.Unlock()
}

// reconcileMemberCache refreshes membership from the homeserver once after a
// connection is established. Subsequent changes arrive through normal events.
func (b *Bot) reconcileMemberCache(ctx context.Context) error {
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	roomIDs := b.RoomIDs()
	joined := make([]id.RoomID, 0, len(roomIDs))
	for _, roomID := range roomIDs {
		if info, ok := b.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
			joined = append(joined, roomID)
		}
	}
	var firstErr error
	for _, roomID := range joined {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		roomCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		resp, err := cli.Members(roomCtx, roomID)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh room members")
			b.roomsMu.Lock()
			b.membersComplete[roomID] = false
			b.roomsMu.Unlock()
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if resp == nil {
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
	return firstErr
}
