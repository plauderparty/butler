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

	callCacheStatePrefix = "state:"
)

func isLegacyCallMemberStateEventType(eventType string) bool {
	return eventType == eventTypeCallMember || eventType == eventTypeCallMemberUnstable
}

func isLegacyCallMemberKey(key string) bool {
	return strings.HasPrefix(key, callCacheStatePrefix)
}

func callMemberStateKey(stateKey string) string {
	return callCacheStatePrefix + stateKey
}

// applyLegacyCallMemberStateEvent folds one MSC3401 m.call.member state event
// into the room cache. This is the compatibility-mode membership format used
// by Element Call when sticky MatrixRTC events are unavailable. Only the
// sender may publish their own membership, and an expired or emptied state
// event removes the cached membership.
func applyLegacyCallMemberStateEvent(info *RoomInfo, evt *event.Event, stateKey string, now time.Time) bool {
	if info == nil || evt == nil || !isLegacyCallMemberStateEventType(evt.Type.Type) ||
		!ownsLegacyCallMemberStateKey(evt.Sender, stateKey) {
		return false
	}
	if info.CallMembers == nil {
		info.CallMembers = make(map[string]CallMember)
	}
	pruned := pruneCallMembers(info.CallMembers, now)
	key := callMemberStateKey(stateKey)
	member, ok := parseLegacyCallMemberState(evt, now)
	if !ok || !member.ExpiresAt.After(now) {
		if _, exists := info.CallMembers[key]; !exists {
			return pruned
		}
		delete(info.CallMembers, key)
		return true
	}
	member.UserID = evt.Sender
	member.Active = true
	member.ApplicationType = callApplicationType
	if current, exists := info.CallMembers[key]; exists {
		if current.Active && !current.JoinedAt.IsZero() {
			if _, hasCreated := evt.Content.Raw["created_ts"]; !hasCreated || !member.JoinedAt.After(current.JoinedAt) {
				member.JoinedAt = current.JoinedAt
			}
		}
		if current == member {
			return pruned
		}
	}
	info.CallMembers[key] = member
	return true
}

// ownsLegacyCallMemberStateKey verifies that a state key belongs to the
// sender: either the user ID itself or one of the per-device MatrixRTC forms
// "_<userID>_<deviceID>_m.call..." (and the unprefixed form used by older
// room versions).
func ownsLegacyCallMemberStateKey(sender id.UserID, stateKey string) bool {
	if sender == "" || stateKey == "" {
		return false
	}
	user := string(sender)
	return stateKey == user ||
		strings.HasPrefix(stateKey, "_"+user+"_") ||
		strings.HasPrefix(stateKey, user+"_")
}

// parseLegacyCallMemberState reads the flat m.call.member content. expires is
// a relative duration from created_ts, falling back to origin_server_ts.
func parseLegacyCallMemberState(evt *event.Event, now time.Time) (CallMember, bool) {
	if evt == nil || evt.Content.Raw == nil {
		return CallMember{}, false
	}
	raw := evt.Content.Raw
	if application, ok := raw["application"].(string); ok && application != "" && application != callApplicationType {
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
		JoinedAt:  time.UnixMilli(base),
		ExpiresAt: expiry,
		DeviceID:  deviceID,
		CallID:    callID,
	}, true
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
