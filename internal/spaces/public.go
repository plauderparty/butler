// SPDX-License-Identifier: GPL-3.0-or-later

package spaces

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
)

// JoinRuleState is the room metadata needed to decide whether a room is
// publicly joinable. Allows lists the rooms (normally Spaces) accepted by
// restricted and knock_restricted join rules.
type JoinRuleState struct {
	Rule    event.JoinRule
	Allows  []id.RoomID
	IsSpace bool
}

// JoinRuleStateFromRoomInfo converts a cached room mirror entry.
func JoinRuleStateFromRoomInfo(info matrix.RoomInfo) JoinRuleState {
	return JoinRuleState{
		Rule:    info.JoinRule,
		Allows:  append([]id.RoomID(nil), info.JoinRuleAllows...),
		IsSpace: info.IsSpace(),
	}
}

// JoinRuleResolver looks up join-rule metadata for a room. Implementations
// must return false when the room is unknown; public joinability fails closed.
type JoinRuleResolver func(id.RoomID) (JoinRuleState, bool)

// PubliclyJoinable reports whether a room can be joined without an invite.
// Public rooms qualify directly. Restricted and knock_restricted rooms qualify
// when one of their allowed Spaces is itself publicly joinable: anyone can join
// that Space and then satisfy the membership condition. Invite-only and pure
// knock rooms do not qualify, and unknown or cyclic references fail closed.
func PubliclyJoinable(roomID id.RoomID, resolve JoinRuleResolver) bool {
	if roomID == "" || resolve == nil {
		return false
	}
	type queuedRoom struct {
		id     id.RoomID
		viaRef bool
	}
	queue := []queuedRoom{{id: roomID}}
	visited := make(map[id.RoomID]struct{})
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if _, seen := visited[cur.id]; seen {
			continue
		}
		visited[cur.id] = struct{}{}
		state, ok := resolve(cur.id)
		if !ok {
			continue
		}
		if cur.viaRef && !state.IsSpace {
			// Allowed membership references only spaces. A non-space or
			// unknown reference must not make a restricted room public.
			continue
		}
		switch state.Rule {
		case event.JoinRulePublic:
			return true
		case event.JoinRuleRestricted, event.JoinRuleKnockRestricted:
			for _, allowed := range state.Allows {
				if allowed == "" || allowed == cur.id {
					continue
				}
				queue = append(queue, queuedRoom{id: allowed, viaRef: true})
			}
		}
	}
	return false
}
