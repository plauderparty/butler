// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrixid"
)

// protectedRoomUsers returns the exact accounts whose presence seals a room.
// The local homeserver's @conduit account is always included: it is the
// server operator and must never be exposed to feature logic. Additional
// accounts may be configured explicitly, but display names and localparts
// alone are never trusted.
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
		if !known {
			continue
		}
		if state.Membership == event.MembershipJoin || state.Membership == event.MembershipInvite {
			return true
		}
	}
	return false
}
