// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"testing"
	"time"

	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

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
	recordTestEvent(t, bot, testStateEvent(roomID, user, string(user), event.StateMember, map[string]any{
		"membership": "join", "displayname": displayName,
	}, time.Now().UnixMilli()))
}

func TestCallMemberStateCurrentPerDeviceFormat(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")

	now := time.Now()
	created := now.Add(-time.Minute).UnixMilli()
	callType := event.Type{Type: eventTypeCallMember, Class: event.StateEventType}

	deviceA := testStateEvent(roomID, alice, "_"+string(alice)+"_DEVICE_A_m.call", callType, map[string]any{
		"application": "m.call",
		"call_id":     "",
		"device_id":   "DEVICE_A",
		"created_ts":  created,
		"expires":     10 * time.Minute.Milliseconds(),
	}, now.UnixMilli())
	recordTestEvent(t, bot, deviceA)

	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || !active[alice].ExpiresAt.Equal(time.UnixMilli(created+10*time.Minute.Milliseconds())) {
		t.Fatalf("active after device A join = %+v", active)
	}

	deviceB := testStateEvent(roomID, alice, "_"+string(alice)+"_DEVICE_B_m.call", callType, map[string]any{
		"application": "m.call",
		"device_id":   "DEVICE_B",
		"created_ts":  created,
		"expires":     20 * time.Minute.Milliseconds(),
	}, now.UnixMilli()+1000)
	deviceB.ID = "$call-device-b"
	recordTestEvent(t, bot, deviceB)

	active = bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || active[alice].DeviceID != "DEVICE_B" ||
		!active[alice].ExpiresAt.Equal(time.UnixMilli(created+20*time.Minute.Milliseconds())) {
		t.Fatalf("active after second device = %+v", active)
	}

	deviceBLeave := testStateEvent(roomID, alice, "_"+string(alice)+"_DEVICE_B_m.call", callType, map[string]any{}, now.UnixMilli()+2000)
	deviceBLeave.ID = "$call-device-b-leave"
	recordTestEvent(t, bot, deviceBLeave)
	active = bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || active[alice].DeviceID != "DEVICE_A" ||
		!active[alice].ExpiresAt.Equal(time.UnixMilli(created+10*time.Minute.Milliseconds())) {
		t.Fatalf("active after device B leave = %+v", active)
	}

	deviceALeave := testStateEvent(roomID, alice, "_"+string(alice)+"_DEVICE_A_m.call", callType, map[string]any{}, now.UnixMilli()+3000)
	recordTestEvent(t, bot, deviceALeave)
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("active after all devices left = %+v", active)
	}
}

func TestCallMemberStateOwnershipAndRelativeExpiry(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedCallTestMember(t, bot, roomID, bob, "Bob")

	now := time.Now()
	callType := event.Type{Type: eventTypeCallMember, Class: event.StateEventType}

	// A sender cannot publish presence under another user's state key.
	recordTestEvent(t, bot, testStateEvent(roomID, alice, "_"+string(bob)+"_DEVICE_X_m.call", callType, map[string]any{
		"application": "m.call", "expires": 600000, "created_ts": now.UnixMilli(),
	}, now.UnixMilli()))
	if _, found := bot.ActiveCallMembers(roomID, now)[bob]; found {
		t.Fatal("sender published call presence for another user")
	}

	// Relative expiry falls back to origin_server_ts when created_ts is absent.
	origin := now.Add(-time.Minute).UnixMilli()
	recordTestEvent(t, bot, testStateEvent(roomID, bob, string(bob)+"_DEV_b_m.call", callType, map[string]any{
		"application": "m.call", "expires": 2 * time.Minute.Milliseconds(),
	}, origin))
	active := bot.ActiveCallMembers(roomID, now)
	if got := active[bob].ExpiresAt; !got.Equal(time.UnixMilli(origin + 2*time.Minute.Milliseconds())) {
		t.Fatalf("relative expiry = %v", got)
	}

	// Classes are normalized from state_key presence, not only evt.Type.Class.
	unknownClass := testStateEvent(roomID, alice, string(alice)+"_DEV_c_m.call", callType, map[string]any{
		"application": "m.call", "expires": time.Minute.Milliseconds(),
	}, now.UnixMilli())
	unknownClass.Type.Class = event.UnknownEventType
	unknownClass.ID = "$call-unknown-class"
	recordTestEvent(t, bot, unknownClass)
	info, _ := bot.RoomInfo(roomID)
	if got := info.CallMembers[callMemberStateKey(string(alice)+"_DEV_c_m.call")]; !got.Active || got.UserID != alice {
		t.Fatalf("unknown-class state event not folded: %+v", got)
	}
}

func TestStickyRTCMembershipPresenceOrderingAndExpiry(t *testing.T) {
	bot, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	now := time.Now()

	newSticky := func(eventID, typ, membership, stickyKey string, ts time.Time, duration, ttl time.Duration) *event.Event {
		evt := &event.Event{
			ID:        id.EventID(eventID),
			RoomID:    roomID,
			Sender:    alice,
			Type:      event.Type{Type: typ},
			Timestamp: ts.UnixMilli(),
			Content: event.Content{Raw: map[string]any{
				"slot_id":     "m.call#room",
				"sticky_key":  stickyKey,
				"application": map[string]any{"type": "m.call"},
				"member": map[string]any{
					"id": stickyKey, "membership": membership,
					"user_id": string(alice), "device_id": "DEVICE",
				},
			}},
		}
		if duration > 0 {
			evt.Sticky = &event.Sticky{Duration: jsontime.MS(duration)}
		}
		if ttl > 0 {
			evt.Unsigned.StickyDurationTTL = jsontime.MS(ttl)
		}
		return evt
	}

	joinExpiry := time.UnixMilli(now.UnixMilli()).Add(10 * time.Minute)
	join := newSticky("$join-1", eventTypeRTCMember, "join", "member-1", now, 10*time.Minute, 0)
	recordTestEvent(t, bot, join)
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || !active[alice].ExpiresAt.Equal(joinExpiry) {
		t.Fatalf("active after sticky join = %+v", active)
	}

	// A join with an earlier intended sticky end must not replace the newer one.
	older := newSticky("$join-older", eventTypeRTCMember, "join", "member-1", now.Add(-time.Minute), 5*time.Minute, 0)
	recordTestEvent(t, bot, older)
	active = bot.ActiveCallMembers(roomID, now)
	if got := active[alice].ExpiresAt; !got.Equal(joinExpiry) {
		t.Fatalf("older sticky join replaced newer membership: %v", got)
	}

	leave := newSticky("$leave-1", eventTypeRTCMember, "leave", "member-1", now.Add(time.Second), 10*time.Minute, 0)
	leave.Unsigned.StickyDurationTTL = jsontime.MS(9 * time.Minute)
	recordTestEvent(t, bot, leave)
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("leave did not clear presence: %+v", active)
	}
	// A delayed replay of the original join cannot resurrect a leave.
	recordTestEvent(t, bot, join)
	if active = bot.ActiveCallMembers(roomID, now); len(active) != 0 {
		t.Fatalf("replayed join resurrected presence: %+v", active)
	}

	// Server-provided remaining TTL is authoritative for decrypted events that
	// no longer carry the top-level sticky duration.
	rejoin := newSticky("$join-2", eventTypeRTCMember, "join", "member-1", now.Add(2*time.Second), 0, 15*time.Minute)
	recordTestEvent(t, bot, rejoin)
	active = bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 {
		t.Fatalf("TTL-only sticky join = %+v", active)
	}
	if diff := active[alice].ExpiresAt.Sub(now.Add(15 * time.Minute)); diff < -time.Second || diff > time.Second {
		t.Fatalf("TTL-only sticky expiry = %v (delta %v)", active[alice].ExpiresAt, diff)
	}

	// Unstable event names and non-call/mismatched applications are handled.
	unstable := newSticky("$unstable", eventTypeRTCMemberUnstable, "join", "member-2", now, 20*time.Minute, 0)
	recordTestEvent(t, bot, unstable)
	active = bot.ActiveCallMembers(roomID, now)
	if got := active[alice]; !got.ExpiresAt.After(now.Add(18 * time.Minute)) {
		t.Fatalf("unstable sticky join not aggregated: %+v", active)
	}

	ignored := newSticky("$ignored-app", eventTypeRTCMember, "join", "member-3", now, 10*time.Minute, 0)
	ignored.Content.Raw["application"] = map[string]any{"type": "m.other"}
	ignored.ID = "$ignored-app"
	recordTestEvent(t, bot, ignored)
	spoofed := newSticky("$spoofed", eventTypeRTCMember, "join", "member-4", now, 10*time.Minute, 0)
	spoofed.Content.Raw["member"].(map[string]any)["user_id"] = "@bob:test"
	recordTestEvent(t, bot, spoofed)
	if info, _ := bot.RoomInfo(roomID); len(info.CallMembers) != 2 {
		// member-1 and member-2; the rejected application and spoofed sender
		// were not stored.
		t.Fatalf("unexpected sticky membership entries: %+v", info.CallMembers)
	}

	// Stable top-level `sticky` duration is accepted when mautrix only exposes
	// it through the embedded unknown fields.
	stable := newSticky("$stable", eventTypeRTCMember, "join", "member-5", now, 0, 0)
	stable.Unknown = jsontext.Value(`{"sticky":{"duration_ms":600000}}`)
	recordTestEvent(t, bot, stable)
	if info, _ := bot.RoomInfo(roomID); !info.CallMembers[callMemberStickyKey(alice, "member-5")].Active {
		t.Fatalf("stable sticky duration not applied: %+v", info.CallMembers)
	}
}

func TestStickyMembershipSurvivesStateSnapshotAndPersists(t *testing.T) {
	bot, app := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!voice:test")
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	seedCallTestMember(t, bot, roomID, alice, "Alice")
	seedCallTestMember(t, bot, roomID, bob, "Bob")

	now := time.Now()
	recordTestEvent(t, bot, testStateEvent(roomID, bob, string(bob)+"_DEV_m.call", event.Type{Type: eventTypeCallMember, Class: event.StateEventType}, map[string]any{
		"application": "m.call", "expires": 10 * time.Minute.Milliseconds(),
	}, now.UnixMilli()))

	sticky := &event.Event{
		ID: "$sticky", RoomID: roomID, Sender: alice,
		Type:      event.Type{Type: eventTypeRTCMember},
		Timestamp: now.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(10 * time.Minute)},
		Content: event.Content{Raw: map[string]any{
			"slot_id": "m.call#room", "sticky_key": "m1",
			"application": map[string]any{"type": "m.call"},
			"member":      map[string]any{"id": "m1", "membership": "join", "device_id": "D"},
		}},
	}
	recordTestEvent(t, bot, sticky)

	rec, err := app.FindFirstRecordByFilter(pb.CollectionRooms, "room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		t.Fatal(err)
	}
	persisted := map[string]CallMember{}
	recordutil.DecodeJSON(rec, pb.FieldCallMembers, &persisted)
	if len(persisted) != 2 || !persisted[callMemberStickyKey(alice, "m1")].Active {
		t.Fatalf("persisted call members = %+v", persisted)
	}

	// An authoritative state snapshot replaces state-derived call presence but
	// preserves sticky timeline memberships.
	bot.applyRoomMetadataSnapshot(roomID, []*event.Event{
		testStateEvent(roomID, alice, "", event.StateRoomName, map[string]any{"name": "Voice"}, now.UnixMilli()),
	})
	active := bot.ActiveCallMembers(roomID, now)
	if len(active) != 1 || active[alice].UserID != alice {
		t.Fatalf("active after metadata snapshot = %+v", active)
	}
	if _, found := active[bob]; found {
		t.Fatal("stale state call membership survived authoritative snapshot")
	}
}

func TestStickyMembershipDecodedFromRawMatrixJSON(t *testing.T) {
	// Exercise the raw JSON shape delivered by sync/transaction responses,
	// including the unstable top-level sticky field and remaining TTL.
	raw := `{
		"type":"m.rtc.member",
		"event_id":"$raw",
		"sender":"@alice:test",
		"origin_server_ts":` + "1700000000000" + `,
		"msc4354_sticky":{"duration_ms":600000},
		"unsigned":{"msc4354_sticky_duration_ttl_ms":300000},
		"content":{
			"slot_id":"m.call#room",
			"sticky_key":"raw-1",
			"application":{"type":"m.call"},
			"member":{"id":"raw-1","membership":"join","user_id":"@alice:test","device_id":"DEV"}
		}
	}`
	var evt event.Event
	if err := json.Unmarshal([]byte(raw), &evt); err != nil {
		t.Fatalf("decode raw event: %v", err)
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
