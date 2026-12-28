// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// SpaceChild mirrors an m.space.child state event.
type SpaceChild struct {
	Via       []string `json:"via,omitempty"`
	Order     string   `json:"order,omitempty"`
	Suggested bool     `json:"suggested,omitempty"`
}

// SpaceParent mirrors an m.space.parent state event.
type SpaceParent struct {
	Via       []string `json:"via,omitempty"`
	Canonical bool     `json:"canonical,omitempty"`
}

// CallMember is the best-effort active call presence derived from
// m.call.member state. Matrix has no authoritative global voice participant
// counter, so entries expire and are counted as "in call", not as audible
// speakers.
type CallMember struct {
	ExpiresAt time.Time `json:"expires_at"`
	DeviceID  string    `json:"device_id,omitempty"`
	CallID    string    `json:"call_id,omitempty"`
}

// RoomInfo is the in-memory mirror of room state.
type RoomInfo struct {
	RoomID      id.RoomID
	Alias       id.RoomAlias
	Name        string
	Topic       string
	Type        string // room | space | dm | call
	IsDirect    bool
	Encrypted   bool
	JoinRule    event.JoinRule
	Membership  event.Membership
	PowerLevels *event.PowerLevelsEventContent

	CreateKnown        bool
	Creator            id.UserID
	AdditionalCreators []id.UserID
	CreatorPower       bool

	MemberCount int

	SpaceChildren map[id.RoomID]SpaceChild
	SpaceParents  map[id.RoomID]SpaceParent
	CallMembers   map[id.UserID]CallMember

	TombstoneOf id.RoomID
	UpgradedTo  id.RoomID

	JoinSource    string
	BlockedReason string
	OwnerKicked   bool
	LastEventAt   time.Time
}

func (r *RoomInfo) ActorPowerLevel(userID id.UserID) int {
	if r == nil || r.PowerLevels == nil {
		return 0
	}
	return r.PowerLevels.GetUserLevel(userID)
}

func (r *RoomInfo) Kind() string {
	if r == nil || r.Type == "" {
		return "room"
	}
	return r.Type
}
