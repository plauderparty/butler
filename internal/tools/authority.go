// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

// targetRoomAdmin enforces authority in the room being acted on, not in the
// room where the command was typed. Without this check a room admin could
// leave, join or approve invites for unrelated rooms.
func targetRoomAdmin(inv *Invocation, roomID id.RoomID) (matrix.RoomInfo, error) {
	if hasOwnerRole(inv.Decision.Roles) {
		info, _ := inv.Bot.RoomInfo(roomID)
		return info, nil
	}
	info, ok := inv.Bot.RoomInfo(roomID)
	if !ok {
		return matrix.RoomInfo{}, UsageError("the bot has no state for %s; only an owner can act on it", roomID)
	}
	settings := inv.Bot.Settings()
	if info.ActorPowerLevel(inv.Actor) < settings.AdminPowerLevel {
		return matrix.RoomInfo{}, UsageError("you need room admin power in %s for this action", roomID)
	}
	return info, nil
}

// targetSpaceAdmin additionally requires the target to be a space.
func targetSpaceAdmin(inv *Invocation, roomID id.RoomID) (matrix.RoomInfo, error) {
	info, err := targetRoomAdmin(inv, roomID)
	if err != nil {
		return info, err
	}
	if info.Kind() != pb.RoomTypeSpace {
		return info, UsageError("%s is not a space", roomID)
	}
	return info, nil
}

// requireJoinedTarget ensures the bot is actually in the target room before a
// membership-changing action.
func requireJoinedTarget(inv *Invocation, roomID id.RoomID) (matrix.RoomInfo, error) {
	info, err := targetRoomAdmin(inv, roomID)
	if err != nil {
		return info, err
	}
	if info.Membership != event.MembershipJoin {
		return info, UsageError("the bot is not joined to %s", roomID)
	}
	return info, nil
}
