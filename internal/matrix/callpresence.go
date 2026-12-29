// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	// MatrixRTC (MSC4143) was standardised in Matrix v1.19. These identifiers
	// are shared with room creation through the framework constants.
	eventTypeRTCSlot   = RTCSlotEventType
	eventTypeRTCMember = "m.rtc.member"
	// The only MatrixRTC application exposed as call presence.
	callApplicationType = RTCCallApplicationType

	maxSlotIDLength = 255

	callCacheStickyPrefix = "sticky:"
)

const (
	// RTCSlotEventType is the stable MatrixRTC slot state event type.
	RTCSlotEventType = "m.rtc.slot"
	// RTCCallApplicationType is the voice/video call MatrixRTC application type.
	RTCCallApplicationType = "m.call"
	// RTCCallSlotID is the standard single call slot in a room.
	RTCCallSlotID = "m.call#room"
	// RTCCallSlotIDClient is the uppercase suffix still used by older Element
	// clients before the slot ID was stabilised. Creating both lets current
	// and older clients find the same open call slot.
	RTCCallSlotIDClient = "m.call#ROOM"
)

func isRTCSlotStateEventType(eventType string) bool {
	return eventType == eventTypeRTCSlot
}

func isRTCMemberEventType(eventType string) bool {
	return eventType == eventTypeRTCMember
}

func callMemberStickyKey(sender id.UserID, stickyKey string) string {
	return callCacheStickyPrefix + string(sender) + ":" + stickyKey
}

// applyRTCSlotStateEvent folds one m.rtc.slot state event into the room cache.
// Only open, structurally valid slots are retained. Encryption compatibility
// is checked when presence is queried because room encryption can change
// independently of slot state.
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
	if current, exists := info.CallSlots[stateKey]; exists && current == slot {
		return false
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
	slot := CallSlot{ApplicationType: appType}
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
	if current, exists := info.CallMembers[key]; exists && !stickyCallMemberOutranks(member, current) {
		return pruned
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

// parseRTCMembership parses the stable MatrixRTC m.rtc.member schema. The
// event must carry a sticky duration; expired or malformed events are
// rejected. The sticky_key must equal member.id so the ephemeral map key is
// unambiguous.
func parseRTCMembership(evt *event.Event, now time.Time) (string, CallMember, bool) {
	if evt == nil || evt.StateKey != nil || evt.Sender == "" || evt.Content.Raw == nil {
		return "", CallMember{}, false
	}
	raw := evt.Content.Raw
	slotID, _ := raw["slot_id"].(string)
	stickyKey, _ := raw["sticky_key"].(string)
	memberData, ok := raw["member"].(map[string]any)
	if !ok || memberData == nil || slotID == "" || len(slotID) > maxSlotIDLength || stickyKey == "" {
		return "", CallMember{}, false
	}
	memberID, _ := memberData["id"].(string)
	if memberID == "" || stickyKey != memberID {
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
		ExpiresAt:       expiresAt,
		SlotID:          slotID,
		ApplicationType: appType,
		Encrypted:       evt.Mautrix.WasEncrypted,
		StickyOrder:     order,
		EventID:         evt.ID,
	}, true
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
// room, aggregated per user across devices. A membership only counts while
// its m.rtc.slot is open with a matching application, the sender is joined and
// the room/slot encryption rules are satisfied. Presence is best-effort and
// expires independently of new events.
func (b *Bot) ActiveCallMembers(roomID id.RoomID, now time.Time) map[id.UserID]CallMember {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	info := b.rooms[roomID]
	if info == nil {
		return nil
	}
	members := b.members[roomID]
	out := make(map[id.UserID]CallMember)
	for _, member := range info.CallMembers {
		if !member.Active || member.UserID == "" || !member.ExpiresAt.After(now) ||
			member.ApplicationType != callApplicationType {
			continue
		}
		slot, ok := info.CallSlots[member.SlotID]
		if !ok || !slotAllowsRTCApplication(info.Encrypted, slot, member) {
			continue
		}
		if membership, ok := members[member.UserID]; !ok || membership.Membership != event.MembershipJoin {
			continue
		}
		if current, ok := out[member.UserID]; !ok || member.ExpiresAt.After(current.ExpiresAt) {
			out[member.UserID] = member
		}
	}
	return out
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

func retainCallMembers(existing map[string]CallMember, now time.Time) map[string]CallMember {
	retained := make(map[string]CallMember, len(existing))
	for key, member := range existing {
		retained[key] = member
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
