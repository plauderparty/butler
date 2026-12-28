// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"time"

	"github.com/plauderparty/butler/internal/pb"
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

// JoinSource records why Butler is joined to a room. It is persisted with the
// room mirror and used to distinguish feature-managed memberships from invites.
const (
	JoinSourceOwnerInvite      = "invite:owner"
	JoinSourceDMInvite         = "invite:dm"
	JoinSourceVerification     = "verify"
	JoinSourceRejoin           = "rejoin"
	JoinSourceFeatureBotFollow = "feature:bot-follow"
)

// Durable room block reasons shared by state, guard and join handling.
const (
	BlockedReasonBanned           = "banned from room"
	BlockedReasonNotJoinedStartup = "not present in /joined_rooms at startup"
	BlockedReasonOwnerKicked      = "kicked by target owner"
	unsupportedEncryptionPrefix   = "unsupported encryption algorithm"
)

// ServerName extracts the homeserver domain from a Matrix identifier. It is
// shared by authority, join and feature code.
func ServerName(idLike any) string {
	s := ""
	switch v := idLike.(type) {
	case id.RoomID:
		s = string(v)
	case id.UserID:
		s = string(v)
	case id.RoomAlias:
		s = string(v)
	case string:
		s = v
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return s[i+1:]
		}
	}
	return ""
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

	Creator            id.UserID
	AdditionalCreators []id.UserID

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
		return pb.RoomTypeRoom
	}
	return r.Type
}

func (r *RoomInfo) IsSpace() bool { return r != nil && r.Kind() == pb.RoomTypeSpace }

func (r *RoomInfo) IsDM() bool { return r != nil && (r.IsDirect || r.Kind() == pb.RoomTypeDM) }

// DisplayName returns the best human-readable label for a room.
func (r *RoomInfo) DisplayName() string {
	if r == nil {
		return ""
	}
	if r.Name != "" {
		return r.Name
	}
	if r.Alias != "" {
		return string(r.Alias)
	}
	return string(r.RoomID)
}
