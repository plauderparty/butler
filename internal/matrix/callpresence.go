// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	eventTypeCallMember         = "m.call.member"
	eventTypeCallMemberUnstable = "org.matrix.msc3401.call.member"
	eventTypeRTCMember          = "m.rtc.member"
	eventTypeRTCMemberUnstable  = "org.matrix.msc4143.rtc.member"
	callApplicationType         = "m.call"

	callCacheStatePrefix  = "state:"
	callCacheStickyPrefix = "sticky:"
)

func isCallMemberStateEventType(eventType string) bool {
	return eventType == eventTypeCallMember || eventType == eventTypeCallMemberUnstable
}

func isRTCMemberEventType(eventType string) bool {
	return eventType == eventTypeRTCMember || eventType == eventTypeRTCMemberUnstable
}

func callMemberStateKey(stateKey string) string {
	return callCacheStatePrefix + stateKey
}

func callMemberStickyKey(sender id.UserID, stickyKey string) string {
	return callCacheStickyPrefix + string(sender) + ":" + stickyKey
}

func isStickyCallMemberKey(key string) bool {
	return strings.HasPrefix(key, callCacheStickyPrefix)
}

// applyCallMemberStateEvent folds one m.call.member state event into the room
// cache. Only the sender may publish their own membership.
func applyCallMemberStateEvent(info *RoomInfo, evt *event.Event, stateKey string, now time.Time) bool {
	if info == nil || evt == nil || !isCallMemberStateEventType(evt.Type.Type) ||
		!ownsCallMemberStateKey(evt.Sender, stateKey) {
		return false
	}
	if info.CallMembers == nil {
		info.CallMembers = make(map[string]CallMember)
	}
	pruned := pruneCallMembers(info.CallMembers, now)
	key := callMemberStateKey(stateKey)
	member, ok := parseCallMemberState(evt, now)
	if !ok || !member.ExpiresAt.After(now) {
		if _, exists := info.CallMembers[key]; !exists {
			return pruned
		}
		delete(info.CallMembers, key)
		return true
	}
	member.UserID = evt.Sender
	member.Active = true
	info.CallMembers[key] = member
	return true
}

// ownsCallMemberStateKey verifies that a state key belongs to the sender:
// either the user ID itself or one of the per-device MatrixRTC forms
// "_<userID>_<deviceID>_m.call..." (and the unprefixed form used by older
// room versions).
func ownsCallMemberStateKey(sender id.UserID, stateKey string) bool {
	if sender == "" || stateKey == "" {
		return false
	}
	user := string(sender)
	return stateKey == user ||
		strings.HasPrefix(stateKey, "_"+user+"_") ||
		strings.HasPrefix(stateKey, user+"_")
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
	key, member, ok := parseRTCMembership(evt, now)
	if !ok {
		return false
	}
	if info.CallMembers == nil {
		info.CallMembers = make(map[string]CallMember)
	}
	pruned := pruneCallMembers(info.CallMembers, now)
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
	return candidate.EventID > current.EventID
}

// parseCallMemberState reads the current flat m.call.member content. expires
// is a relative duration from created_ts, falling back to origin_server_ts.
func parseCallMemberState(evt *event.Event, now time.Time) (CallMember, bool) {
	raw := evt.Content.Raw
	if raw == nil {
		return CallMember{}, false
	}
	if app, ok := raw["application"].(string); ok && app != "" && app != callApplicationType {
		return CallMember{}, false
	}
	expires, ok := callNumber(raw["expires"])
	if !ok || expires <= 0 {
		return CallMember{}, false
	}
	base := evt.Timestamp
	if created, ok := callNumber(raw["created_ts"]); ok && created > 0 {
		base = int64(created)
	}
	if base <= 0 {
		base = now.UnixMilli()
	}
	expiry, ok := callTimestampMillis(float64(base) + expires)
	if !ok {
		return CallMember{}, false
	}
	deviceID, _ := raw["device_id"].(string)
	callID, _ := raw["call_id"].(string)
	return CallMember{
		ExpiresAt: expiry,
		DeviceID:  deviceID,
		CallID:    callID,
	}, true
}

// parseRTCMembership parses a sticky m.rtc.member event.
func parseRTCMembership(evt *event.Event, now time.Time) (string, CallMember, bool) {
	if evt == nil || evt.StateKey != nil || evt.Sender == "" || evt.Content.Raw == nil {
		return "", CallMember{}, false
	}
	raw := evt.Content.Raw
	memberData, ok := raw["member"].(map[string]any)
	if !ok || memberData == nil {
		return "", CallMember{}, false
	}
	membership, _ := memberData["membership"].(string)
	if membership != "join" && membership != "leave" {
		return "", CallMember{}, false
	}
	if memberUser, _ := memberData["user_id"].(string); memberUser != "" && id.UserID(memberUser) != evt.Sender {
		return "", CallMember{}, false
	}
	if app, exists := raw["application"]; exists {
		application, ok := app.(map[string]any)
		if !ok {
			return "", CallMember{}, false
		}
		if appType, _ := application["type"].(string); appType != "" && appType != callApplicationType {
			return "", CallMember{}, false
		}
	}
	memberID, _ := memberData["id"].(string)
	stickyKey, _ := raw["sticky_key"].(string)
	if stickyKey == "" {
		stickyKey = memberID
	}
	if stickyKey == "" {
		return "", CallMember{}, false
	}
	expiresAt, order, ok := stickyMembershipWindow(evt, now)
	if !ok {
		return "", CallMember{}, false
	}
	deviceID, _ := memberData["device_id"].(string)
	if deviceID == "" {
		deviceID, _ = raw["device_id"].(string)
	}
	return callMemberStickyKey(evt.Sender, stickyKey), CallMember{
		UserID:      evt.Sender,
		Active:      membership == "join",
		ExpiresAt:   expiresAt,
		DeviceID:    deviceID,
		StickyOrder: order,
		EventID:     evt.ID,
	}, true
}

// stickyMembershipWindow derives the absolute expiry and ordering key from a
// sticky event. The server-provided remaining TTL is authoritative for display
// expiry when present; the intended end from origin_server_ts + duration is
// used for ephemeral-map ordering.
func stickyMembershipWindow(evt *event.Event, now time.Time) (time.Time, int64, bool) {
	duration := callStickyDuration(evt)
	ttl := min(max(evt.Unsigned.StickyDurationTTL.Duration, 0), event.MaxStickyDuration)
	nowMS := now.UnixMilli()
	var order int64
	if duration > 0 {
		base := evt.Timestamp
		if base <= 0 {
			base = nowMS
		}
		order = base + duration.Milliseconds()
	}
	expiresMS := order
	if ttl > 0 {
		expiresMS = nowMS + ttl.Milliseconds()
	}
	if expiresMS <= 0 {
		return time.Time{}, 0, false
	}
	if order <= 0 {
		order = expiresMS
	}
	return time.UnixMilli(expiresMS), order, true
}

func callStickyDuration(evt *event.Event) time.Duration {
	if evt == nil {
		return 0
	}
	if duration := evt.Sticky.GetDuration(); duration > 0 {
		return min(duration, event.MaxStickyDuration)
	}
	if len(evt.Unknown) == 0 {
		return 0
	}
	var raw struct {
		Sticky struct {
			DurationMS int64 `json:"duration_ms"`
		} `json:"sticky"`
	}
	if err := json.Unmarshal([]byte(evt.Unknown), &raw); err != nil || raw.Sticky.DurationMS <= 0 {
		return 0
	}
	return min(time.Duration(raw.Sticky.DurationMS)*time.Millisecond, event.MaxStickyDuration)
}

func callNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return 0, false
		}
		return number, true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		converted, err := number.Float64()
		if err != nil || math.IsNaN(converted) || math.IsInf(converted, 0) {
			return 0, false
		}
		return converted, true
	default:
		return 0, false
	}
}

func callTimestampMillis(value float64) (time.Time, bool) {
	if value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) || value >= float64(math.MaxInt64) {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(value)), true
}

// retainStickyCallMembers carries sticky membership entries across an
// authoritative state snapshot. State events replace state-derived entries,
// while sticky timeline events are not part of room state.
func retainStickyCallMembers(existing map[string]CallMember, now time.Time) map[string]CallMember {
	retained := make(map[string]CallMember)
	for key, member := range existing {
		if isStickyCallMemberKey(key) && member.UserID != "" && member.ExpiresAt.After(now) {
			retained[key] = member
		}
	}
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
