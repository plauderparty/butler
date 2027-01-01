// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrixid"
)

// protectedRoomUsers returns the exact accounts whose presence seals a room.
// The local homeserver's @conduit account is always included: it is the
// server operator and must never be exposed to feature logic. Additional
// accounts may be configured explicitly, but display names and localparts
// alone are never trusted.
func sealsRoom(membership event.Membership) bool {
	return membership == event.MembershipJoin || membership == event.MembershipInvite
}

func (b *Bot) buildProtectedUsers() []id.UserID {
	seen := make(map[id.UserID]bool)
	out := make([]id.UserID, 0, len(b.cfg.Matrix.ProtectedUsers)+1)
	add := func(raw string) {
		userID := id.UserID(raw)
		if userID == "" || seen[userID] {
			return
		}
		seen[userID] = true
		out = append(out, userID)
	}
	server := b.cfg.Matrix.ServerName
	if server == "" {
		server = matrixid.ServerName(string(b.UserID()))
	}
	if server != "" {
		add("@conduit:" + server)
	}
	for _, userID := range b.cfg.Matrix.ProtectedUsers {
		add(userID)
	}
	return out
}

// IsProtectedUser reports whether userID is one of the exact accounts whose
// room membership seals a room. It exposes only a boolean, never the configured
// account list.
func (b *Bot) IsProtectedUser(userID id.UserID) bool {
	if userID == "" {
		return false
	}
	for _, protected := range b.protectedUsers {
		if protected == userID {
			return true
		}
	}
	return false
}

// HasProtectedMember verifies protected-account membership for a room that may
// not be in Butler's joined-room cache (for example a public child discovered
// through Space hierarchy). It returns an error when membership cannot be
// verified so callers can fail closed. The check only reads membership, never
// room content.
func (b *Bot) HasProtectedMember(ctx context.Context, roomID id.RoomID) (bool, error) {
	if roomID == "" {
		return false, errors.New("room id is required")
	}
	if b.IsProtectedRoom(roomID) {
		return true, nil
	}
	b.roomsMu.RLock()
	complete := b.membersComplete[roomID]
	b.roomsMu.RUnlock()
	if complete {
		return b.IsProtectedRoom(roomID), nil
	}
	cli := b.Client()
	if cli == nil {
		return false, errors.New("matrix client is not connected")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := cli.Members(checkCtx, roomID)
	if err != nil {
		return false, err
	}
	if resp == nil {
		return false, errors.New("homeserver returned an empty member list")
	}
	protectedUsers := b.protectedUsers
	protected := make(map[id.UserID]struct{}, len(protectedUsers))
	for _, userID := range protectedUsers {
		protected[userID] = struct{}{}
	}
	for _, evt := range resp.Chunk {
		if evt == nil || evt.StateKey == nil {
			continue
		}
		if _, ok := protected[id.UserID(*evt.StateKey)]; !ok {
			continue
		}
		membership, _ := evt.Content.Raw["membership"].(string)
		if sealsRoom(event.Membership(membership)) {
			return true, nil
		}
	}
	return false, nil
}

// IsProtectedRoom reports whether any protected account is joined to or
// invited into roomID. Both states fail closed because an invited account can
// accept without another event from Butler. The check reads only membership,
// never room content.
func (b *Bot) IsProtectedRoom(roomID id.RoomID) bool {
	if roomID == "" {
		return false
	}
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	members := b.members[roomID]
	for _, userID := range b.protectedUsers {
		state, known := members[userID]
		if known && sealsRoom(state.Membership) {
			return true
		}
	}
	if members == nil || len(members) == 0 {
		// An unknown room has no cached evidence yet; callers that operate on
		// unjoined/discovered rooms must verify membership live.
		return false
	}
	info := b.rooms[roomID]
	if info != nil && info.Membership == event.MembershipJoin && !b.membersComplete[roomID] {
		// A partial cache cannot prove the room is free of protected accounts.
		return true
	}
	return false
}
