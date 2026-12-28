// SPDX-License-Identifier: GPL-3.0-or-later

// Package access defines the small fixed role hierarchy used by features.
// Features hardcode the minimum role they require; there are no configurable
// grants or database-backed permission groups.
package access

import (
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

const (
	OwnerPowerLevel     = 100
	AdminPowerLevel     = 50
	ModeratorPowerLevel = 25
)

// RoomRole maps Matrix room power levels and the room creator to the fixed
// role hierarchy. Space hierarchy authority is resolved by the spaces package
// on top of this primitive.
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

func containsUser(list []id.UserID, actor id.UserID) bool {
	for _, u := range list {
		if u == actor {
			return true
		}
	}
	return false
}
