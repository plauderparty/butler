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

func (b *Bot) protectedRoomUsers() []id.UserID {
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
	for _, protected := range b.protectedRoomUsers() {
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
	info := b.rooms[roomID]
	cached := info != nil && info.Membership == event.MembershipJoin && len(b.members[roomID]) > 0
	b.roomsMu.RUnlock()
	if cached {
		return false, nil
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
	protectedUsers := b.protectedRoomUsers()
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
	protected := b.protectedRoomUsers()
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	members := b.members[roomID]
	if len(members) == 0 {
		// Newly created rooms can be acted on before their membership state is
		// hydrated. There is no cached evidence of a protected account yet;
		// membership events will seal the room as soon as they arrive.
		return false
	}
	for _, userID := range protected {
		state, known := members[userID]
		if known && sealsRoom(state.Membership) {
			return true
		}
	}
	return false
}
