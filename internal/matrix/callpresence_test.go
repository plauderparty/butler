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

	"github.com/plauderparty/butler/internal/mautrixcompat"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

func recordTestEvent(t *testing.T, bot *Bot, evt *event.Event) {
	t.Helper()
	bot.RecordEvent(context.Background(), evt)
}

func testStateEvent(roomID id.RoomID, sender id.UserID, stateKey string, typ event.Type, content map[string]any, timestamp int64) *event.Event {
	key := stateKey
	if typ.Class == 0 {
		typ.Class = event.StateEventType
	}
	return &event.Event{
		ID:        id.EventID("$call-" + typ.Type + "-" + stateKey),
		RoomID:    roomID,
		Sender:    sender,
		StateKey:  &key,
		Type:      typ,
		Timestamp: timestamp,
		Content:   event.Content{Raw: content},
	}
}

func seedCallTestMember(t *testing.T, bot *Bot, roomID id.RoomID, user id.UserID, displayName string) {
	t.Helper()
	content := map[string]any{"membership": "join", "displayname": displayName}
	evt := testStateEvent(roomID, user, string(user), event.StateMember, content, time.Now().UnixMilli())
	evt.Content.VeryRaw, _ = json.Marshal(content)
	_ = evt.Content.ParseRaw(event.StateMember)
	recordTestEvent(t, bot, evt)
}

func seedRTCSlot(t *testing.T, bot *Bot, roomID id.RoomID, slotID, appType, encryption string) {
	t.Helper()
	content := map[string]any{
		"status":      "open",
		"application": map[string]any{"type": appType},
	}
	if encryption != "" {
		content["encryption"] = map[string]any{"type": encryption}
	}
	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), slotID,
		event.Type{Type: RTCSlotEventType, Class: event.StateEventType}, content, time.Now().UnixMilli()))
}

func newRTCMember(eventID string, roomID id.RoomID, sender id.UserID, membership, memberID, slotID, appType string, ts time.Time, duration, ttl time.Duration) *event.Event {
	content := map[string]any{
		"slot_id":    slotID,
		"sticky_key": memberID,
		"member":     map[string]any{"id": memberID, "membership": membership},
	}
	if appType != "" {
		content["application"] = map[string]any{"type": appType}
	}
	evt := &event.Event{
		ID:        id.EventID(eventID),
		RoomID:    roomID,
		Sender:    sender,
		Type:      event.Type{Type: RTCMemberEventType},
		Timestamp: ts.UnixMilli(),
		Content:   event.Content{Raw: content},
	}
	if duration > 0 {
		evt.Sticky = &event.Sticky{Duration: jsontime.MS(duration)}
	}
	if ttl > 0 {
		evt.Unsigned.StickyDurationTTL = jsontime.MS(ttl)
	}
	return evt
}

func TestRTCMembershipRequiresOpenMatchingSlot(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)

	join := newRTCMember("$join", roomID, alice, "join", "member-1", "m.call#room", "m.call", now, 10*time.Minute, 0)
	recordTestEvent(t, bot, join)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("membership active without slot: %+v", active)
	}

	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || !active[alice].ExpiresAt.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("active after open slot = %+v", active)
	}

	// A slot for another application does not activate call presence.
	recordTestEvent(t, bot, newRTCMember("$join-other", roomID, alice, "join", "other-1", "m.other#x", "m.other", now, 20*time.Minute, 0))
	seedRTCSlot(t, bot, roomID, "m.other#x", "m.other", "")
	if got := bot.ActiveCallMembers(roomID, now)[alice].ExpiresAt; !got.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("non-call slot replaced call presence: %v", got)
	}

	// Closing the slot deactivates all of its members.
	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), "m.call#room",
		event.Type{Type: RTCSlotEventType, Class: event.StateEventType}, map[string]any{"status": "closed"}, now.UnixMilli()+1))
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("membership active after slot closed: %+v", active)
	}
	// A slot whose application type does not match its state key is invalid.
	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), "m.call#room",
		event.Type{Type: RTCSlotEventType, Class: event.StateEventType},
		map[string]any{"status": "open", "application": map[string]any{"type": "m.other"}}, now.UnixMilli()+2))
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("membership not restored after reopening slot: %+v", active)
	}
}

func TestRTCMembershipValidationAndOrdering(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	now := time.Now().Truncate(time.Millisecond)

	join := newRTCMember("$join-1", roomID, alice, "join", "member-1", "m.call#room", "m.call", now, 10*time.Minute, 0)
	recordTestEvent(t, bot, join)
	// Same timestamp/duration: lexicographically higher event ID wins.
	newerTie := newRTCMember("$join-2", roomID, alice, "join", "member-1", "m.call#room", "m.call", now, 10*time.Minute, 0)
	newerTie.ID = "$join-z"
	recordTestEvent(t, bot, newerTie)
	if got := bot.ActiveCallMembers(roomID, now)[alice].EventID; got != "$join-z" {
		t.Fatalf("tie-break selected %s", got)
	}

	// Older events cannot replace newer ones.
	older := newRTCMember("$join-older", roomID, alice, "join", "member-1", "m.call#room", "m.call", now.Add(-time.Minute), 5*time.Minute, 0)
	recordTestEvent(t, bot, older)
	if got := bot.ActiveCallMembers(roomID, now)[alice].EventID; got != "$join-z" {
		t.Fatalf("older event replaced winner: %s", got)
	}

	// A leave tombstones the membership and a replay cannot resurrect it.
	leave := newRTCMember("$leave", roomID, alice, "leave", "member-1", "m.call#room", "", now.Add(time.Second), 10*time.Minute, 0)
	recordTestEvent(t, bot, leave)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("leave did not clear presence: %+v", active)
	}
	recordTestEvent(t, bot, join)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("replayed join resurrected presence: %+v", active)
	}

	// Malformed memberships are rejected instead of being guessed at.
	malformed := []*event.Event{
		newRTCMember("$bad-key", roomID, alice, "join", "different", "m.call#room", "m.call", now, 10*time.Minute, 0),
		newRTCMember("$bad-app", roomID, alice, "join", "member-2", "m.call#room", "", now, 10*time.Minute, 0),
		newRTCMember("$bad-slot", roomID, alice, "join", "member-2", "m.call#room", "m.other", now, 10*time.Minute, 0),
		newRTCMember("$no-sticky", roomID, alice, "join", "member-2", "m.call#room", "m.call", now, 0, 0),
	}
	for _, evt := range malformed {
		recordTestEvent(t, bot, evt)
	}
	// Rejoin for alice under the same member ID with a new event.
	rejoin := newRTCMember("$rejoin", roomID, alice, "join", "member-1", "m.call#room", "m.call", now.Add(2*time.Second), 15*time.Minute, 0)
	recordTestEvent(t, bot, rejoin)
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || active[alice].EventID != "$rejoin" {
		t.Fatalf("valid rejoin not selected: %+v", active)
	}

	// An unjoined sender is not displayed.
	recordTestEvent(t, bot, newRTCMember("$bob", roomID, bob, "join", "bob-1", "m.call#room", "m.call", now, 15*time.Minute, 0))
	if _, ok := bot.ActiveCallMembers(roomID, now)[bob]; ok {
		t.Fatal("unjoined sender displayed as participant")
	}
	seedCallTestMember(t, bot, roomID, bob, "Bob")
	if _, ok := bot.ActiveCallMembers(roomID, now)[bob]; !ok {
		t.Fatal("joined sender not displayed")
	}
}

func TestRTCStickyExpiryAndServerTTL(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	now := time.Now().Truncate(time.Millisecond)

	evt := newRTCMember("$ttl", roomID, alice, "join", "member-1", "m.call#room", "m.call", now.Add(-time.Minute), 15*time.Minute, 4*time.Minute)
	recordTestEvent(t, bot, evt)
	active := bot.ActiveCallMembers(roomID, now)
	if got := active[alice].ExpiresAt; !got.Equal(now.Add(4 * time.Minute)) {
		t.Fatalf("server TTL not authoritative: %v", got)
	}
	if active = bot.ActiveCallMembers(roomID, now.Add(5*time.Minute)); len(active) != 0 {
		t.Fatalf("presence survived expiry: %+v", active)
	}
	// Duration is bounded to one hour even if a sender supplies more.
	long := newRTCMember("$long", roomID, alice, "join", "member-2", "m.call#room", "m.call", now, 24*time.Hour, 0)
	recordTestEvent(t, bot, long)
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("bounded sticky membership missing: %+v", active)
	}
	if active = bot.ActiveCallMembers(roomID, now.Add(time.Hour+time.Second)); len(active) != 0 {
		t.Fatal("sticky duration exceeded the one-hour maximum")
	}
}

func TestRTCEncryptedRoomRules(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now().Truncate(time.Millisecond)

	recordTestEvent(t, bot, testStateEvent(roomID, id.UserID("@admin:test"), "", event.StateEncryption,
		map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}, now.UnixMilli()))
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	recordTestEvent(t, bot, newRTCMember("$plain", roomID, alice, "join", "member-1", "m.call#room", "m.call", now, 10*time.Minute, 0))
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("unencrypted slot accepted in encrypted room: %+v", active)
	}

	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "m.per_member")
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("unencrypted member accepted in encrypted room: %+v", active)
	}
	encrypted := newRTCMember("$encrypted", roomID, alice, "join", "member-1", "m.call#room", "m.call", now.Add(time.Second), 10*time.Minute, 0)
	encrypted.Mautrix.WasEncrypted = true
	recordTestEvent(t, bot, encrypted)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("encrypted member rejected: %+v", active)
	}

	// Encryption objects are forbidden in unencrypted rooms.
	plainRoom := id.RoomID("!plain:test")
	seedCallTestMember(t, bot, plainRoom, alice, "Alice")
	seedRTCSlot(t, bot, plainRoom, "m.call#room", "m.call", "m.per_member")
	recordTestEvent(t, bot, newRTCMember("$plain-room", plainRoom, alice, "join", "member-1", "m.call#room", "m.call", now, 10*time.Minute, 0))
	if active := bot.ActiveCallMembers(plainRoom, now); len(active) != 0 {
		t.Fatalf("encrypted slot accepted in unencrypted room: %+v", active)
	}
}

func TestRTCPresencePersistsAndSurvivesStateSnapshot(t *testing.T) {
	bot, app := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	now := time.Now().Truncate(time.Millisecond)
	recordTestEvent(t, bot, newRTCMember("$sticky", roomID, alice, "join", "m1", "m.call#room", "m.call", now, 10*time.Minute, 0))

	rec, err := app.FindFirstRecordByFilter(pb.CollectionRooms, "room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		t.Fatal(err)
	}
	persistedMembers := map[string]CallMember{}
	recordutil.DecodeJSON(rec, pb.FieldCallMembers, &persistedMembers)
	if len(persistedMembers) != 1 || !persistedMembers[callMemberStickyKey(alice, "m1")].Active {
		t.Fatalf("persisted call members = %+v", persistedMembers)
	}
	persistedSlots := map[string]CallSlot{}
	recordutil.DecodeJSON(rec, pb.FieldCallSlots, &persistedSlots)
	if persistedSlots["m.call#room"].ApplicationType != "m.call" {
		t.Fatalf("persisted call slots = %+v", persistedSlots)
	}

	// An authoritative state snapshot replaces slots but preserves sticky
	// timeline memberships; presence is only active while the slot exists.
	bot.applyRoomMetadataSnapshot(roomID, []*event.Event{
		testStateEvent(roomID, id.UserID("@admin:test"), "", event.StateRoomName, map[string]any{"name": "Voice"}, now.UnixMilli()),
	})
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("presence active without slot after snapshot: %+v", active)
	}
	bot.applyRoomMetadataSnapshot(roomID, []*event.Event{
		testStateEvent(roomID, id.UserID("@admin:test"), "m.call#room",
			event.Type{Type: RTCSlotEventType, Class: event.StateEventType},
			map[string]any{"status": "open", "application": map[string]any{"type": "m.call"}}, now.UnixMilli()),
	})
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("sticky membership lost after snapshot: %+v", active)
	}
}

func TestBootstrapRoomRTCLoadsStickySection(t *testing.T) {
	roomID := id.RoomID("!voice:test")
	now := time.Now().Truncate(time.Millisecond)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/sync" || r.URL.Query().Get("filter") == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"next_batch": "bootstrap",
			"rooms": map[string]any{
				"join": map[string]any{string(roomID): map[string]any{
					"sticky": map[string]any{"events": []map[string]any{{
						"type": "m.rtc.member", "sender": "@alice:test", "event_id": "$rtc-bootstrap",
						"origin_server_ts": now.UnixMilli(),
						"sticky":           map[string]any{"duration_ms": 600000},
						"content": map[string]any{
							"slot_id": "m.call#room", "sticky_key": "alice-1",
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
	bot.Client().Client.Transport = &mautrixcompat.StickyTransport{}
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedRTCSlot(t, bot, roomID, "m.call#room", "m.call", "")
	bot.bootstrapRoomRTC(context.Background(), roomID)
	if active := bot.ActiveCallMembers(roomID, now); len(active) != 1 {
		t.Fatalf("bootstrapped MatrixRTC presence = %+v", active)
	}
}

func TestStickyDurationSurvivesDecryption(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	original := &event.Event{
		ID:        "$encrypted-sticky",
		RoomID:    "!voice:test",
		Sender:    "@alice:test",
		Type:      event.Type{Type: "m.room.encrypted"},
		Timestamp: now.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(10 * time.Minute)},
	}
	var cache stickyDecryptCache
	cache.stash(original)
	decrypted := newRTCMember("$encrypted-sticky", "!voice:test", "@alice:test", "join", "member-1", "m.call#room", "m.call", now, 0, 0)
	decrypted.Mautrix.WasEncrypted = true
	decrypted.Unsigned.StickyDurationTTL = jsontime.MS(5 * time.Minute)
	cache.restore(decrypted)
	key, member, ok := parseRTCMembership(decrypted, now)
	if !ok || key == "" || !member.Encrypted {
		t.Fatalf("restored encrypted membership = %q %+v ok=%v", key, member, ok)
	}
	if !member.ExpiresAt.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("restored encrypted expiry = %v", member.ExpiresAt)
	}
}

func TestStableStickyMatrixJSONAdaptsForParser(t *testing.T) {
	raw := `{
		"type":"m.rtc.member",
		"event_id":"$raw",
		"sender":"@alice:test",
		"origin_server_ts":1700000000000,
		"sticky":{"duration_ms":600000},
		"unsigned":{"sticky_duration_remaining_ms":300000},
		"content":{
			"slot_id":"m.call#room",
			"sticky_key":"raw-1",
			"application":{"type":"m.call"},
			"member":{"id":"raw-1","membership":"join"}
		}
	}`
	normalized, changed, err := mautrixcompat.NormalizeStickyJSON([]byte(raw))
	if err != nil || !changed {
		t.Fatalf("normalize: changed=%v err=%v", changed, err)
	}
	var evt event.Event
	if err := json.Unmarshal(normalized, &evt); err != nil {
		t.Fatalf("decode normalized event: %v", err)
	}
	now := time.UnixMilli(1700000000000)
	key, member, ok := parseRTCMembership(&evt, now)
	if !ok || key != callMemberStickyKey("@alice:test", "raw-1") || !member.Active {
		t.Fatalf("parsed raw sticky event = %q %+v ok=%v", key, member, ok)
	}
	if !member.ExpiresAt.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("raw sticky expiry = %v", member.ExpiresAt)
	}
}
