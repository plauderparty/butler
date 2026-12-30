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

// CallSlot is a valid, open MatrixRTC slot from an m.rtc.slot state event.
// Slots without a usable application object, or closed slots, are absent.
type CallSlot struct {
	ApplicationType string `json:"application_type"`
	EncryptionType  string `json:"encryption_type,omitempty"`
}

// CallMember is one MatrixRTC membership candidate from a sticky m.rtc.member
// event or a legacy m.call.member state event. It is not active until
// ActiveCallMembers confirms that the sender is joined and, for sticky
// memberships, that the slot is open with matching application and encryption
// rules. RoomInfo stores entries per sticky map key (sender and sticky_key) or
// per owned legacy state key; multiple devices of one user are aggregated by
// ActiveCallMembers.
type CallMember struct {
	UserID          id.UserID `json:"user_id,omitempty"`
	Active          bool      `json:"active"`
	JoinedAt        time.Time `json:"joined_at,omitempty"`
	ExpiresAt       time.Time `json:"expires_at"`
	SlotID          string    `json:"slot_id,omitempty"`
	ApplicationType string    `json:"application_type,omitempty"`
	DeviceID        string    `json:"device_id,omitempty"`
	CallID          string    `json:"call_id,omitempty"`
	Encrypted       bool      `json:"encrypted,omitempty"`
	// StickyOrder and EventID resolve the MSC4354 ephemeral map.
	StickyOrder int64      `json:"sticky_order,omitempty"`
	EventID     id.EventID `json:"event_id,omitempty"`
}

// JoinSource records why Butler is joined to a room. It is persisted with the
// room mirror and used to distinguish feature-managed memberships from invites.
const (
	JoinSourceOwnerInvite  = "invite:owner"
	JoinSourceDMInvite     = "invite:dm"
	JoinSourceVerification = "verify"
	JoinSourceRejoin       = "rejoin"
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
	AvatarURL   id.ContentURIString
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
	CallSlots     map[string]CallSlot
	CallMembers   map[string]CallMember

	TombstoneOf id.RoomID
	UpgradedTo  id.RoomID

	JoinSource    string
	BlockedReason string
	OwnerKicked   bool
	LastEventAt   time.Time

	// revision orders in-memory snapshots so a stale persist call cannot
	// overwrite a newer row when concurrent mutations race on the writer lock.
	revision uint64
}

// IsCreator reports whether userID is the room creator or an additional
// creator recorded by the room's m.room.create event. Current Matrix room
// versions give these users implicit owner power without listing them in
// m.room.power_levels.users.
func (r *RoomInfo) IsCreator(userID id.UserID) bool {
	if r == nil || userID == "" {
		return false
	}
	if r.Creator == userID {
		return true
	}
	for _, creator := range r.AdditionalCreators {
		if creator == userID {
			return true
		}
	}
	return false
}

func (r *RoomInfo) ActorPowerLevel(userID id.UserID) int {
	if r == nil || r.PowerLevels == nil || userID == "" {
		return 0
	}
	if r.IsCreator(userID) {
		return OwnerPowerLevel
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
