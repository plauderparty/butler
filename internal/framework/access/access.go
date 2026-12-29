// SPDX-License-Identifier: GPL-3.0-or-later

// Package access translates Matrix room power levels into the fixed role
// hierarchy used by Butler. Room authority always comes from the Matrix room
// state: the creator and power levels are the source of truth, and no
// database-backed grants exist.
package access

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
)

type Role uint8

const (
	Member Role = iota
	Moderator
	Admin
	Owner
)

func (r Role) AtLeast(required Role) bool { return r >= required }

func (r Role) String() string {
	switch r {
	case Owner:
		return "owner"
	case Admin:
		return "admin"
	case Moderator:
		return "moderator"
	default:
		return "member"
	}
}

// Conventional power-level thresholds. They are derived from a room's
// m.room.power_levels state, not stored in the bot database.
const (
	OwnerPowerLevel     = 100
	AdminPowerLevel     = 50
	ModeratorPowerLevel = 25
)

// RoomRole maps Matrix power levels and the room creator to the fixed role
// hierarchy. Space hierarchy authority is resolved by the spaces package on
// top of this primitive.
func RoomRole(info matrix.RoomInfo, actor id.UserID) Role {
	if actor == "" {
		return Member
	}
	if info.Creator == actor || containsUser(info.AdditionalCreators, actor) {
		return Owner
	}
	level := info.ActorPowerLevel(actor)
	switch {
	case level >= OwnerPowerLevel:
		return Owner
	case level >= AdminPowerLevel:
		return Admin
	case level >= ModeratorPowerLevel:
		return Moderator
	default:
		return Member
	}
}

// CanSendEvent mirrors Matrix event authorization: the actor's power level
// must meet the level required for the event type in m.room.power_levels.
// State events fall back to state_default and message events to
// events_default, exactly like Matrix clients and servers do.
func CanSendEvent(info matrix.RoomInfo, actor id.UserID, typ event.Type) bool {
	if actor == "" || info.PowerLevels == nil {
		return false
	}
	if info.Creator == actor || containsUser(info.AdditionalCreators, actor) {
		return true
	}
	return info.ActorPowerLevel(actor) >= info.PowerLevels.GetEventLevel(typ)
}

// CanInvite reports whether the actor may invite users into the room.
func CanInvite(info matrix.RoomInfo, actor id.UserID) bool {
	if actor == "" || info.PowerLevels == nil {
		return false
	}
	if info.Creator == actor || containsUser(info.AdditionalCreators, actor) {
		return true
	}
	return info.ActorPowerLevel(actor) >= info.PowerLevels.Invite()
}

// CanKick reports whether the actor may kick or ban users from the room.
func CanKick(info matrix.RoomInfo, actor id.UserID) bool {
	if actor == "" || info.PowerLevels == nil {
		return false
	}
	if info.Creator == actor || containsUser(info.AdditionalCreators, actor) {
		return true
	}
	level := info.ActorPowerLevel(actor)
	return level >= info.PowerLevels.Kick() && level >= info.PowerLevels.Ban()
}

func containsUser(list []id.UserID, actor id.UserID) bool {
	for _, u := range list {
		if u == actor {
			return true
		}
	}
	return false
}
