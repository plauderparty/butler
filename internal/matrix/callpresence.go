// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	// RTCSlotEventType is the stable MatrixRTC slot state event type.
	RTCSlotEventType = "m.rtc.slot"
	// RTCSlotEventTypeUnstable is the pre-standard MatrixRTC slot state event
	// type still published and read by Element Call.
	RTCSlotEventTypeUnstable = "org.matrix.msc4143.rtc.slot"
	// RTCMemberEventType is the stable MatrixRTC membership event type.
	RTCMemberEventType = "m.rtc.member"
	// RTCMemberEventTypeUnstable is the pre-standard MatrixRTC membership event
	// type still emitted by older clients.
	RTCMemberEventTypeUnstable = "org.matrix.msc4143.rtc.member"
	// RTCCallApplicationType is the voice/video call MatrixRTC application type.
	RTCCallApplicationType = "m.call"
	// RTCCallSlotID is the standard single call slot in a room.
	RTCCallSlotID = "m.call#room"
	// RTCCallSlotIDClient is the uppercase suffix still used by older Element
	// clients before the slot ID was stabilised.
	RTCCallSlotIDClient = "m.call#ROOM"

	callApplicationType   = RTCCallApplicationType
	maxSlotIDLength       = 255
	callCacheStickyPrefix = "sticky:"
)

func isRTCSlotStateEventType(eventType string) bool {
	return eventType == RTCSlotEventType || eventType == RTCSlotEventTypeUnstable
}

func isRTCMemberEventType(eventType string) bool {
	return eventType == RTCMemberEventType || eventType == RTCMemberEventTypeUnstable
}

func isStickyCallMemberKey(key string) bool {
	return strings.HasPrefix(key, callCacheStickyPrefix)
}

func callMemberStickyKey(sender id.UserID, stickyKey string) string {
	return callCacheStickyPrefix + string(sender) + ":" + stickyKey
}

// applyRTCSlotStateEvent folds one MatrixRTC slot state event into the room
// cache. Both the stable and pre-standard event types describe the same slot
// state key; the newest event wins. Only open, structurally valid slots are
// retained. Encryption compatibility is checked when presence is queried
// because room encryption can change independently of slot state.
func applyRTCSlotStateEvent(info *RoomInfo, evt *event.Event, stateKey string) bool {
	if info == nil || evt == nil || !isRTCSlotStateEventType(evt.Type.Type) || stateKey == "" {
		return false
	}
	slot, ok := parseRTCSlot(evt, stateKey)
	if !ok {
		if _, exists := info.CallSlots[stateKey]; !exists {
			return false
		}
		delete(info.CallSlots, stateKey)
		return true
	}
	if info.CallSlots == nil {
		info.CallSlots = make(map[string]CallSlot)
	}
	if current, exists := info.CallSlots[stateKey]; exists {
		if current.Timestamp > slot.Timestamp {
			return false
		}
		if current == slot {
			return false
		}
	}
	info.CallSlots[stateKey] = slot
	return true
}

func parseRTCSlot(evt *event.Event, stateKey string) (CallSlot, bool) {
	if evt == nil || evt.Content.Raw == nil || len(stateKey) == 0 || len(stateKey) > maxSlotIDLength {
		return CallSlot{}, false
	}
	raw := evt.Content.Raw
	status, _ := raw["status"].(string)
	if status != "open" {
		return CallSlot{}, false
	}
	application, ok := raw["application"].(map[string]any)
	if !ok || application == nil {
		return CallSlot{}, false
	}
	appType, _ := application["type"].(string)
	if !validRTCSlotID(stateKey, appType) {
		return CallSlot{}, false
	}
	slot := CallSlot{ApplicationType: appType, Timestamp: evt.Timestamp}
	if encryptionValue, exists := raw["encryption"]; exists {
		encryption, ok := encryptionValue.(map[string]any)
		if !ok || encryption == nil {
			return CallSlot{}, false
		}
		encType, _ := encryption["type"].(string)
		if encType == "" {
			return CallSlot{}, false
		}
		slot.EncryptionType = encType
	}
	return slot, true
}

func validRTCSlotID(slotID, appType string) bool {
	if appType == "" || len(slotID) == 0 || len(slotID) > maxSlotIDLength {
		return false
	}
	hash := strings.IndexByte(slotID, '#')
	if hash <= 0 || hash == len(slotID)-1 {
		return false
	}
	return slotID[:hash] == appType
}

// resolveRTCSlot returns the slot for a membership. The standard room call has
// two spellings in the wild (m.call#room and m.call#ROOM); Tuwunel folds them
// into the same LiveKit room, so exact lookup falls back to the other spelling.
func resolveRTCSlot(slots map[string]CallSlot, slotID string) (CallSlot, bool) {
	if slot, ok := slots[slotID]; ok {
		return slot, true
	}
	switch slotID {
	case RTCCallSlotID:
		slot, ok := slots[RTCCallSlotIDClient]
		return slot, ok
	case RTCCallSlotIDClient:
		slot, ok := slots[RTCCallSlotID]
		return slot, ok
	default:
		return CallSlot{}, false
	}
}

// applyStickyCallMember folds one sticky m.rtc.member event into the room
// cache. Sticky events form a per-(room, sender, type, sticky_key) ephemeral
// map: the event with the highest origin_server_ts + sticky duration wins,
// with event ID as a deterministic tie breaker. Leave events remain as
// inactive tombstones until expiry so a delayed older join cannot resurrect
// presence.
func applyStickyCallMember(info *RoomInfo, evt *event.Event, now time.Time) bool {
	if info == nil || evt == nil || evt.StateKey != nil || !isRTCMemberEventType(evt.Type.Type) {
		return false
	}
	if info.CallMembers == nil {
		info.CallMembers = make(map[string]CallMember)
	}
	pruned := pruneCallMembers(info.CallMembers, now)
	key, member, ok := parseRTCMembership(evt, now)
	if !ok {
		return pruned
	}
	if current, exists := info.CallMembers[key]; exists {
		if member.Active && current.Active && !current.JoinedAt.IsZero() {
			member.JoinedAt = current.JoinedAt
		}
		if !stickyCallMemberOutranks(member, current) {
			return pruned
		}
	}
	info.CallMembers[key] = member
	return true
}

func stickyCallMemberOutranks(candidate, current CallMember) bool {
	if candidate.StickyOrder != current.StickyOrder {
		return candidate.StickyOrder > current.StickyOrder
	}
	if candidate.EventID != current.EventID {
		return candidate.EventID > current.EventID
	}
	return false
}

// parseRTCMembership parses an m.rtc.member event. Both the stable wire names
// and the pre-standard names Tuwunel and Element Call still emit are accepted.
// The event must carry a sticky duration; expired or malformed events are
// rejected. The sticky key must match member.id so the ephemeral map key is
// unambiguous.
func parseRTCMembership(evt *event.Event, now time.Time) (string, CallMember, bool) {
	if evt == nil || evt.StateKey != nil || evt.Sender == "" || evt.Content.Raw == nil {
		return "", CallMember{}, false
	}
	raw := evt.Content.Raw
	slotID, _ := raw["slot_id"].(string)
	memberData, ok := raw["member"].(map[string]any)
	if !ok || memberData == nil || slotID == "" || len(slotID) > maxSlotIDLength {
		return "", CallMember{}, false
	}
	memberID, _ := memberData["id"].(string)
	if memberID == "" {
		return "", CallMember{}, false
	}
	if memberUser, _ := memberData["user_id"].(string); memberUser != "" && id.UserID(memberUser) != evt.Sender {
		return "", CallMember{}, false
	}
	stickyKey, ok := parseRTCStickyKey(raw, memberID)
	if !ok || stickyKey != memberID {
		return "", CallMember{}, false
	}
	membership, _ := memberData["membership"].(string)
	if membership != "join" && membership != "leave" {
		return "", CallMember{}, false
	}
	appType := ""
	if appValue, exists := raw["application"]; exists {
		application, ok := appValue.(map[string]any)
		if !ok || application == nil {
			return "", CallMember{}, false
		}
		appType, _ = application["type"].(string)
		if appType == "" {
			return "", CallMember{}, false
		}
	}
	if (membership == "join" || appType != "") && !validRTCSlotID(slotID, appType) {
		return "", CallMember{}, false
	}
	expiresAt, order, ok := stickyMembershipWindow(evt, now)
	if !ok {
		return "", CallMember{}, false
	}
	return callMemberStickyKey(evt.Sender, stickyKey), CallMember{
		UserID:          evt.Sender,
		Active:          membership == "join",
		JoinedAt:        time.UnixMilli(evt.Timestamp),
		ExpiresAt:       expiresAt,
		SlotID:          slotID,
		ApplicationType: appType,
		Encrypted:       evt.Mautrix.WasEncrypted,
		StickyOrder:     order,
		EventID:         evt.ID,
	}, true
}

// parseRTCStickyKey reads the stable sticky_key field or the pre-standard
// msc4354_sticky_key field still emitted by Element Call and Tuwunel. When
// both are present they must agree. Older sticky memberships without either
// field use member.id, which is the same identity the clients use for the key.
func parseRTCStickyKey(raw map[string]any, memberID string) (string, bool) {
	key := ""
	for _, field := range []string{"sticky_key", "msc4354_sticky_key"} {
		value, exists := raw[field]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if !ok || text == "" {
			return "", false
		}
		if key != "" && key != text {
			return "", false
		}
		key = text
	}
	if key == "" {
		if memberID == "" {
			return "", false
		}
		key = memberID
	}
	return key, true
}

// stickyMembershipWindow derives the absolute expiry and ordering key from a
// sticky event. The server-provided remaining TTL is authoritative when
// present. Appservice transactions do not have a C-S client context and may
// omit it, so the event timestamp plus its bounded duration is the fallback.
func stickyMembershipWindow(evt *event.Event, now time.Time) (time.Time, int64, bool) {
	if evt == nil || evt.Timestamp <= 0 {
		return time.Time{}, 0, false
	}
	duration := evt.Sticky.GetDuration()
	if duration <= 0 {
		return time.Time{}, 0, false
	}
	order := evt.Timestamp + duration.Milliseconds()
	ttl := min(max(evt.Unsigned.StickyDurationTTL.Duration, 0), event.MaxStickyDuration)
	expiresMS := order
	if ttl > 0 {
		expiresMS = now.UnixMilli() + ttl.Milliseconds()
	}
	if expiresMS <= 0 || order <= 0 {
		return time.Time{}, 0, false
	}
	return time.UnixMilli(expiresMS), order, true
}

// ActiveCallMembers returns unexpired, valid MatrixRTC call presence for a
// room, aggregated per user across devices. Sticky memberships count only
// while their slot is open with a matching application, the sender is joined
// and the room/slot encryption rules are satisfied. Legacy state memberships
// are self-contained in room state and count until expiry for a joined sender.
// Presence is best-effort and expires independently of new events.
func (b *Bot) ActiveCallMembers(roomID id.RoomID, now time.Time) map[id.UserID]CallMember {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	info := b.rooms[roomID]
	if info == nil {
		return nil
	}
	members := b.members[roomID]
	out := make(map[id.UserID]CallMember)
	for key, member := range info.CallMembers {
		if !member.Active || member.UserID == "" || !member.ExpiresAt.After(now) {
			continue
		}
		legacy := isLegacyCallMemberKey(key)
		if legacy {
			// Older persisted legacy entries predate ApplicationType.
			if member.ApplicationType != "" && member.ApplicationType != callApplicationType {
				continue
			}
		} else {
			if member.ApplicationType != callApplicationType {
				continue
			}
			slot, ok := resolveRTCSlot(info.CallSlots, member.SlotID)
			if !ok || !slotAllowsRTCApplication(info.Encrypted, slot, member) {
				continue
			}
		}
		if membership, ok := members[member.UserID]; !ok || membership.Membership != event.MembershipJoin {
			continue
		}
		if current, ok := out[member.UserID]; ok {
			out[member.UserID] = mergeCallMemberPresence(current, member)
		} else {
			out[member.UserID] = member
		}
	}
	return out
}

// mergeCallMemberPresence aggregates devices of one user: the later expiry
// keeps presence alive longest, while the earliest join time represents how
// long the user has been in the call.
func mergeCallMemberPresence(existing, candidate CallMember) CallMember {
	joinedAt := existing.JoinedAt
	if joinedAt.IsZero() || (!candidate.JoinedAt.IsZero() && candidate.JoinedAt.Before(joinedAt)) {
		joinedAt = candidate.JoinedAt
	}
	chosen := existing
	if candidate.ExpiresAt.After(existing.ExpiresAt) {
		chosen = candidate
	}
	chosen.JoinedAt = joinedAt
	return chosen
}

// slotAllowsRTCApplication reports whether an open slot is compatible with
// the room's current encryption state for the given membership event.
func slotAllowsRTCApplication(encryptedRoom bool, slot CallSlot, member CallMember) bool {
	if slot.ApplicationType == "" || slot.ApplicationType != member.ApplicationType {
		return false
	}
	if encryptedRoom {
		return slot.EncryptionType != "" && member.Encrypted
	}
	return slot.EncryptionType == ""
}

// retainStickyCallMembers carries sticky timeline memberships across an
// authoritative state snapshot. Legacy state memberships are rebuilt from the
// snapshot events so missing entries are removed.
func retainStickyCallMembers(existing map[string]CallMember, now time.Time) map[string]CallMember {
	retained := make(map[string]CallMember, len(existing))
	for key, member := range existing {
		if isStickyCallMemberKey(key) {
			retained[key] = member
		}
	}
	pruneCallMembers(retained, now)
	return retained
}

func pruneCallMembers(members map[string]CallMember, now time.Time) bool {
	changed := false
	for key, member := range members {
		if member.UserID == "" || !member.ExpiresAt.After(now) {
			delete(members, key)
			changed = true
		}
	}
	return changed
}
