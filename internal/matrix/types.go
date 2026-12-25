// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// RoomInfo is the in-memory mirror of the state the bot cares about. It is
// backed by the matrix_rooms collection and refreshed from every state event.
type RoomInfo struct {
	RoomID      id.RoomID
	Alias       id.RoomAlias
	Name        string
	Topic       string
	Type        string // room | space | dm | call
	IsDirect    bool
	Encrypted   bool
	Algorithm   id.Algorithm
	JoinRule    event.JoinRule
	Membership  event.Membership
	PowerLevels *event.PowerLevelsEventContent
	// Creator state is kept for privileged room versions where creators hold
	// admin power even without an explicit power_levels entry.
	CreateKnown        bool
	Creator            id.UserID
	AdditionalCreators []id.UserID
	CreatorPower       bool
	MemberCount        int
	ParentSpace        id.RoomID
	LastEventAt        time.Time

	// Tombstone/upgrade tracking.
	TombstoneOf id.RoomID
	UpgradedTo  id.RoomID

	// AutoRejoin persists the auto-rejoin decision for this room so an
	// intentional !leave survives a restart.
	AutoRejoin bool

	// JoinSource explains why the bot is in the room (invite, space, ...).
	JoinSource string
	// BlockedReason is set when a join attempt was refused by the homeserver.
	BlockedReason string
}

// ActorPowerLevel returns the power level of a user in the room.
func (r *RoomInfo) ActorPowerLevel(userID id.UserID) int {
	if r == nil || r.PowerLevels == nil {
		return 0
	}
	return r.PowerLevels.GetUserLevel(userID)
}

// Kind normalises an empty room type.
func (r *RoomInfo) Kind() string {
	if r == nil || r.Type == "" {
		return "room"
	}
	return r.Type
}

// Context is the permission-relevant description of a single invocation.
// It is intentionally a value copy so tools cannot mutate bot state.
type Context struct {
	RoomID id.RoomID
	Room   RoomInfo

	Kind       string
	IsDM       bool
	IsCall     bool
	IsThread   bool
	ThreadRoot id.EventID

	Actor          id.UserID
	ActorPL        int
	BotPL          int
	ActorJoined    bool
	BotJoined      bool
	Encrypted      bool
	Spaces         []id.RoomID
	EventID        id.EventID
	EventType      event.Type
	OriginServerTS time.Time
}

// IsSpace reports whether the invocation happened in a space room.
func (c *Context) IsSpace() bool { return c.Kind == "space" }

// IsRoom reports whether the invocation happened in an ordinary room.
func (c *Context) IsRoom() bool { return c.Kind == "room" }

// RequiresEncryption reports whether the room is encrypted.
func (c *Context) RequiresEncryption() bool { return c.Encrypted }
