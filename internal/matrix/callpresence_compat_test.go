// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func elementCallRTCMember(
	eventID string,
	roomID id.RoomID,
	sender id.UserID,
	membership, memberID string,
	ts time.Time,
	duration time.Duration,
) *event.Event {
	content := map[string]any{
		"slot_id": "m.call#ROOM",
		"member": map[string]any{
			"user_id":    string(sender),
			"device_id":  "DEVICE",
			"id":         memberID,
			"membership": membership,
		},
		"msc4354_sticky_key": memberID,
	}
	if membership == "join" {
		content["application"] = map[string]any{"type": "m.call", "intent": "m.audio"}
		content["transports"] = map[string]any{
			"published":     []any{map[string]any{"type": "m.livekit", "url": "wss://rtc.example.test"}},
			"can_subscribe": []any{"m.livekit"},
		}
	}
	return &event.Event{
		ID:        id.EventID(eventID),
		RoomID:    roomID,
		Sender:    sender,
		Type:      event.Type{Type: RTCMemberEventType},
		Timestamp: ts.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(duration)},
		Content:   event.Content{Raw: content},
	}
}

func seedUnstableRTCSlot(t *testing.T, bot *Bot, roomID id.RoomID, slotID, encryption string, now time.Time) {
	t.Helper()
	content := map[string]any{
		"status":      "open",
		"application": map[string]any{"type": "m.call"},
	}
	if encryption != "" {
		content["encryption"] = map[string]any{"type": encryption}
	}
	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), slotID,
		event.Type{Type: RTCSlotEventTypeUnstable, Class: event.StateEventType}, content, now.UnixMilli()))
}

func TestElementCallMatrix20MembershipUsesTuwunelWireNames(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedCallTestMember(t, bot, roomID, bob, "Bob")
	now := time.Now().Truncate(time.Millisecond)
	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), "", event.StateEncryption,
		map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}, now.UnixMilli()))
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotIDClient, "org.matrix.msc4143.per_member", now)

	aliceJoin := elementCallRTCMember("$alice-join", roomID, alice, "join", "alice-member", now, 10*time.Minute)
	aliceJoin.Mautrix.WasEncrypted = true
	recordTestEvent(t, bot, aliceJoin)
	bobJoin := elementCallRTCMember("$bob-join", roomID, bob, "join", "bob-member", now, 10*time.Minute)
	bobJoin.Mautrix.WasEncrypted = true
	recordTestEvent(t, bot, bobJoin)

	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 2 {
		t.Fatalf("active Element Call participants = %+v", active)
	}
	if !active[alice].ExpiresAt.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("alice expiry = %v", active[alice].ExpiresAt)
	}

	leave := elementCallRTCMember("$alice-leave", roomID, alice, "leave", "alice-member", now.Add(time.Second), 10*time.Minute)
	leave.Mautrix.WasEncrypted = true
	recordTestEvent(t, bot, leave)
	active = bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || active[alice].UserID != "" {
		t.Fatalf("participants after leave = %+v", active)
	}
	if _, ok := active[bob]; !ok {
		t.Fatalf("bob missing after alice left: %+v", active)
	}
}

func TestRTCAcceptsOldEventTypeAndSlotSpellingAlias(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotIDClient, "", now)

	evt := newRTCMember("$old-type", roomID, alice, "join", "member-1", RTCCallSlotID, "m.call", now, 10*time.Minute, 0)
	evt.Type = event.Type{Type: RTCMemberEventTypeUnstable}
	delete(evt.Content.Raw, "sticky_key")
	evt.Content.Raw["msc4354_sticky_key"] = "member-1"
	recordTestEvent(t, bot, evt)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("old MatrixRTC event type with room-slot alias = %+v", active)
	}
}

func TestRTCStickyKeyAliasesAndValidation(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	makeEvent := func(evtType, memberID, key string, extra map[string]any) *event.Event {
		content := map[string]any{
			"slot_id":     RTCCallSlotID,
			"application": map[string]any{"type": "m.call"},
			"member":      map[string]any{"id": memberID, "membership": "join"},
		}
		if key != "" {
			content["sticky_key"] = key
		}
		for k, v := range extra {
			content[k] = v
		}
		return &event.Event{
			ID:        "$rtc-key-test",
			Sender:    id.UserID("@alice:test"),
			Type:      event.Type{Type: evtType},
			Timestamp: now.UnixMilli(),
			Sticky:    &event.Sticky{Duration: jsontime.MS(time.Minute)},
			Content:   event.Content{Raw: content},
		}
	}

	tests := []struct {
		name string
		evt  *event.Event
		ok   bool
		key  string
	}{
		{"stable key", makeEvent(RTCMemberEventType, "m1", "m1", nil), true, "sticky:@alice:test:m1"},
		{"old key", makeEvent(RTCMemberEventType, "m1", "", map[string]any{"msc4354_sticky_key": "m1"}), true, "sticky:@alice:test:m1"},
		{"both equal", makeEvent(RTCMemberEventType, "m1", "m1", map[string]any{"msc4354_sticky_key": "m1"}), true, "sticky:@alice:test:m1"},
		{"both conflict", makeEvent(RTCMemberEventType, "m1", "m1", map[string]any{"msc4354_sticky_key": "m2"}), false, ""},
		{"fallback to member id", makeEvent(RTCMemberEventType, "m1", "", nil), true, "sticky:@alice:test:m1"},
		{"mismatched key", makeEvent(RTCMemberEventType, "m1", "other", nil), false, ""},
		{"mismatched member user", makeEvent(RTCMemberEventType, "m1", "m1", map[string]any{
			"member": map[string]any{"id": "m1", "membership": "join", "user_id": "@bob:test"},
		}), false, ""},
		{"old event type", makeEvent(RTCMemberEventTypeUnstable, "m1", "", map[string]any{"msc4354_sticky_key": "m1"}), true, "sticky:@alice:test:m1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			key, member, ok := parseRTCMembership(tc.evt, now)
			if ok != tc.ok || key != tc.key || (ok && !member.Active) {
				t.Fatalf("parse = key %q member %+v ok=%v, want key %q ok=%v", key, member, ok, tc.key, tc.ok)
			}
		})
	}
}

func TestBootstrapRoomRTCReadsTuwunelStickySection(t *testing.T) {
	roomID := id.RoomID("!voice:test")
	now := time.Now().Truncate(time.Millisecond)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/sync" || r.URL.Query().Get("filter") == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"next_batch": "bootstrap-old",
			"rooms": map[string]any{
				"join": map[string]any{string(roomID): map[string]any{
					"msc4354_sticky": map[string]any{"events": []map[string]any{{
						"type":             "m.rtc.member",
						"sender":           "@alice:test",
						"event_id":         "$rtc-tuwunel",
						"origin_server_ts": now.UnixMilli(),
						"msc4354_sticky":   map[string]any{"duration_ms": 600000},
						"unsigned":         map[string]any{"msc4354_sticky_duration_ttl_ms": 300000},
						"content": map[string]any{
							"slot_id":            RTCCallSlotIDClient,
							"msc4354_sticky_key": "alice-1",
							"application":        map[string]any{"type": "m.call"},
							"member": map[string]any{
								"id": "alice-1", "membership": "join",
								"user_id": "@alice:test", "device_id": "DEVICE",
							},
						},
					}}},
				}},
			},
		})
	}))
	defer server.Close()

	bot, _ := newMatrixTestBot(t, server.URL)
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotIDClient, "", now)
	bot.bootstrapRoomRTC(context.Background(), roomID)
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 {
		t.Fatalf("bootstrapped Tuwunel presence = %+v", active)
	}
	if got := active[alice].ExpiresAt; got.Before(now.Add(4*time.Minute)) || got.After(now.Add(6*time.Minute)) {
		t.Fatalf("bootstrapped Tuwunel expiry = %v, want about %v", got, now.Add(5*time.Minute))
	}
}

func TestStartupCallPresenceRefreshTargetsSlotRooms(t *testing.T) {
	roomID := id.RoomID("!voice:test")
	plainID := id.RoomID("!plain:test")
	now := time.Now().Truncate(time.Millisecond)
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/sync" {
			http.NotFound(w, r)
			return
		}
		filter := r.URL.Query().Get("filter")
		var parsed struct {
			Room struct {
				Rooms []string `json:"rooms"`
			} `json:"room"`
		}
		if err := json.Unmarshal([]byte(filter), &parsed); err == nil {
			requested = append(requested, parsed.Room.Rooms...)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"next_batch": "startup-rtc",
			"rooms": map[string]any{
				"join": map[string]any{string(roomID): map[string]any{
					"msc4354_sticky": map[string]any{"events": []map[string]any{{
						"type": "m.rtc.member", "sender": "@alice:test", "event_id": "$startup-rtc",
						"origin_server_ts": now.UnixMilli(),
						"msc4354_sticky":   map[string]any{"duration_ms": 600000},
						"content": map[string]any{
							"slot_id": RTCCallSlotID, "msc4354_sticky_key": "alice-1",
							"application": map[string]any{"type": "m.call"},
							"member":      map[string]any{"id": "alice-1", "membership": "join"},
						},
					}}},
				}},
			},
		})
	}))
	defer server.Close()

	bot, _ := newMatrixTestBot(t, server.URL)
	alice := id.UserID("@alice:test")
	for _, id := range []id.RoomID{roomID, plainID} {
		seedCallTestMember(t, bot, id, alice, "Alice")
		bot.UpdateRoomMeta(id, func(info *RoomInfo) { info.Membership = event.MembershipJoin })
	}
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotID, "", now)
	bot.refreshStartupCallPresence(context.Background())
	if len(requested) != 1 || requested[0] != string(roomID) {
		t.Fatalf("startup RTC bootstrap requested rooms = %v, want [%s]", requested, roomID)
	}
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("startup RTC presence = %+v", active)
	}
}

func TestRTCJoinTimePersistsAcrossRenewalsAndResetsOnRejoin(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotID, "", now)

	join := elementCallRTCMember("$join", roomID, alice, "join", "member-1", now, 10*time.Minute)
	recordTestEvent(t, bot, join)
	if got := bot.ActiveCallMembers(roomID, now)[alice].JoinedAt; !got.Equal(now) {
		t.Fatalf("initial join time = %v, want %v", got, now)
	}
	renewalTime := now.Add(5 * time.Minute)
	renewal := elementCallRTCMember("$renew", roomID, alice, "join", "member-1", renewalTime, 10*time.Minute)
	recordTestEvent(t, bot, renewal)
	active := bot.ActiveCallMembers(roomID, renewalTime)[alice]
	if !active.JoinedAt.Equal(now) {
		t.Fatalf("renewal reset join time to %v, want %v", active.JoinedAt, now)
	}
	if !active.ExpiresAt.Equal(renewalTime.Add(10 * time.Minute)) {
		t.Fatalf("renewal expiry = %v", active.ExpiresAt)
	}
	leaveTime := now.Add(6 * time.Minute)
	recordTestEvent(t, bot, elementCallRTCMember("$leave", roomID, alice, "leave", "member-1", leaveTime, 10*time.Minute))
	rejoinTime := now.Add(7 * time.Minute)
	recordTestEvent(t, bot, elementCallRTCMember("$rejoin", roomID, alice, "join", "member-1", rejoinTime, 10*time.Minute))
	if got := bot.ActiveCallMembers(roomID, rejoinTime)[alice].JoinedAt; !got.Equal(rejoinTime) {
		t.Fatalf("rejoin time = %v, want %v", got, rejoinTime)
	}
}

func TestRTCUserAggregatesEarliestJoinAndLatestExpiry(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)
	seedUnstableRTCSlot(t, bot, roomID, RTCCallSlotID, "", now)
	recordTestEvent(t, bot, elementCallRTCMember("$device-a", roomID, alice, "join", "device-a", now, 5*time.Minute))
	recordTestEvent(t, bot, elementCallRTCMember("$device-b", roomID, alice, "join", "device-b", now.Add(2*time.Minute), 20*time.Minute))
	active := bot.ActiveCallMembers(roomID, now.Add(3*time.Minute))[alice]
	if !active.JoinedAt.Equal(now) {
		t.Fatalf("aggregated join time = %v, want earliest %v", active.JoinedAt, now)
	}
	if !active.ExpiresAt.Equal(now.Add(22 * time.Minute)) {
		t.Fatalf("aggregated expiry = %v, want latest %v", active.ExpiresAt, now.Add(22*time.Minute))
	}
}

func TestLegacyCallMemberStatePresenceAndExpiry(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedCallTestMember(t, bot, roomID, bob, "Bob")
	now := time.Now().Truncate(time.Millisecond)
	stateKey := "_@alice:test_DEVICE_m.call"
	content := map[string]any{
		"application": "m.call",
		"call_id":     "",
		"device_id":   "DEVICE",
		"created_ts":  now.UnixMilli(),
		"expires":     (10 * time.Minute).Milliseconds(),
	}
	recordTestEvent(t, bot, testStateEvent(roomID, alice, stateKey,
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, content, now.UnixMilli()))
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 {
		t.Fatalf("legacy call member presence = %+v", active)
	}
	if got := active[alice].JoinedAt; !got.Equal(now) {
		t.Fatalf("legacy join time = %v, want %v", got, now)
	}
	if active = bot.ActiveCallMembers(roomID, now.Add(11*time.Minute)); len(active) != 0 {
		t.Fatalf("expired legacy call member survived: %+v", active)
	}

	// Expired and wrongly owned legacy memberships are rejected.
	expired := map[string]any{
		"application": "m.call", "device_id": "OLD",
		"created_ts": now.Add(-20 * time.Minute).UnixMilli(),
		"expires":    (10 * time.Minute).Milliseconds(),
	}
	recordTestEvent(t, bot, testStateEvent(roomID, alice, "_@alice:test_OLD_m.call",
		event.Type{Type: eventTypeCallMember, Class: event.StateEventType}, expired, now.UnixMilli()))
	recordTestEvent(t, bot, testStateEvent(roomID, alice, "_@bob:test_OTHER_m.call",
		event.Type{Type: eventTypeCallMember, Class: event.StateEventType}, content, now.UnixMilli()))
	recordTestEvent(t, bot, testStateEvent(roomID, alice, stateKey,
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, map[string]any{"application": "m.other", "device_id": "DEVICE", "expires": (10 * time.Minute).Milliseconds()}, now.Add(2*time.Second).UnixMilli()))
	if active = bot.ActiveCallMembers(roomID, now.Add(2*time.Second)); len(active) != 0 {
		t.Fatalf("rejected legacy memberships became active: %+v", active)
	}

	// Rejoin, then leave with an emptied state event.
	recordTestEvent(t, bot, testStateEvent(roomID, alice, stateKey,
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, content, now.Add(3*time.Second).UnixMilli()))
	if active = bot.ActiveCallMembers(roomID, now.Add(3*time.Second)); len(active) != 1 {
		t.Fatalf("legacy rejoin missing: %+v", active)
	}
	// A renewal that keeps created_ts preserves the original join time.
	renewed := map[string]any{
		"application": "m.call", "call_id": "", "device_id": "DEVICE",
		"created_ts": now.UnixMilli(), "expires": (20 * time.Minute).Milliseconds(),
	}
	recordTestEvent(t, bot, testStateEvent(roomID, alice, stateKey,
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, renewed, now.Add(3500*time.Millisecond).UnixMilli()))
	if got := bot.ActiveCallMembers(roomID, now.Add(3500*time.Millisecond))[alice].JoinedAt; !got.Equal(now) {
		t.Fatalf("legacy renewal join time = %v, want %v", got, now)
	}
	recordTestEvent(t, bot, testStateEvent(roomID, alice, stateKey,
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, map[string]any{}, now.Add(4*time.Second).UnixMilli()))
	if active = bot.ActiveCallMembers(roomID, now.Add(4*time.Second)); len(active) != 0 {
		t.Fatalf("legacy leave did not clear presence: %+v", active)
	}

	// Legacy compatibility-mode state still counts in encrypted rooms.
	encryptedRoom := id.RoomID("!voice-encrypted:test")
	seedCallTestMember(t, bot, encryptedRoom, alice, "Alice")
	recordTestEvent(t, bot, testStateEvent(encryptedRoom, id.UserID("@admin:test"), "", event.StateEncryption,
		map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}, now.UnixMilli()))
	recordTestEvent(t, bot, testStateEvent(encryptedRoom, alice, "_@alice:test_ENC_m.call",
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType}, content, now.UnixMilli()))
	if active = bot.ActiveCallMembers(encryptedRoom, now); len(active) != 1 {
		t.Fatalf("legacy membership rejected in encrypted room: %+v", active)
	}
}

func TestLegacyCallMemberIsRebuiltByStateSnapshot(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)
	legacy := testStateEvent(roomID, alice, "_@alice:test_DEV_m.call",
		event.Type{Type: eventTypeCallMemberUnstable, Class: event.StateEventType},
		map[string]any{"application": "m.call", "device_id": "DEV", "expires": (10 * time.Minute).Milliseconds()},
		now.UnixMilli())
	recordTestEvent(t, bot, legacy)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("legacy membership missing before snapshot: %+v", active)
	}
	bot.applyRoomMetadataSnapshot(context.Background(), roomID, nil)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("legacy membership survived an authoritative snapshot without it: %+v", active)
	}
	bot.applyRoomMetadataSnapshot(context.Background(), roomID, []*event.Event{legacy})
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("legacy membership not rebuilt from snapshot: %+v", active)
	}
}

func TestStartupCallPresenceRefreshIncludesSlotlessCallRoom(t *testing.T) {
	// Keep a small assertion that call rooms without MatrixRTC slots are still
	// included in the startup sticky refresh selection.
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!call:test")
	seedCallTestMember(t, bot, roomID, id.UserID("@alice:test"), "Alice")
	bot.UpdateRoomMeta(roomID, func(info *RoomInfo) {
		info.Type = pb.RoomTypeCall
		info.Membership = event.MembershipJoin
	})
	rooms := bot.callPresenceRefreshRooms()
	if len(rooms) != 1 || rooms[0] != roomID {
		t.Fatalf("call rooms selected for startup refresh = %v", rooms)
	}
}
