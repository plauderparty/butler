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

// JoinRules is the persisted and in-memory source of truth for a room's
// m.room.join_rules state, including restricted membership allow references.
type JoinRules struct {
	Rule   event.JoinRule `json:"rule,omitempty"`
	Allows []id.RoomID    `json:"allows,omitempty"`
}

func (r JoinRules) Clone() JoinRules {
	r.Allows = append([]id.RoomID(nil), r.Allows...)
	return r
}

// RoomInfo is the in-memory mirror of room state.
type RoomInfo struct {
	RoomID      id.RoomID
	Aliases     []id.RoomAlias
	Name        string
	Topic       string
	Type        string // room | space | dm | call
	IsDirect    bool
	Encrypted   bool
	JoinRules   JoinRules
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

// CanonicalAlias returns the primary advertised alias, if any.
func (r *RoomInfo) CanonicalAlias() id.RoomAlias {
	if r != nil && len(r.Aliases) > 0 {
		return r.Aliases[0]
	}
	return ""
}

// DisplayName returns the best human-readable label for a room.
func (r *RoomInfo) DisplayName() string {
	if r == nil {
		return ""
	}
	if r.Name != "" {
		return r.Name
	}
	if alias := r.CanonicalAlias(); alias != "" {
		return string(alias)
	}
	return string(r.RoomID)
}
