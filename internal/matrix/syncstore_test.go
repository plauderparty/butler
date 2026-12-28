// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestPersistentSyncStoreSurvivesRestart(t *testing.T) {
	for _, filterID := range []string{"filter-7", "1", "true"} {
		t.Run(filterID, func(t *testing.T) {
			b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
			userID := id.UserID("@butler:example.org")
			ctx := context.Background()
			store := newPersistentSyncStore(b.app)
			if err := store.SaveNextBatch(ctx, userID, "s42"); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveFilterID(ctx, userID, filterID); err != nil {
				t.Fatal(err)
			}
			reloaded := newPersistentSyncStore(b.app)
			if token, err := reloaded.LoadNextBatch(ctx, userID); err != nil || token != "s42" {
				t.Fatalf("LoadNextBatch = %q, %v", token, err)
			}
			if filter, err := reloaded.LoadFilterID(ctx, userID); err != nil || filter != filterID {
				t.Fatalf("LoadFilterID = %q, %v", filter, err)
			}
		})
	}
}

func TestPersistentSyncStoreRepairsLegacyNormalizedState(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	userID := id.UserID("@butler:example.org")
	ctx := context.Background()
	filterKey := stateSyncFilterIDPrefix + string(userID)
	nextBatchKey := stateSyncNextBatchPrefix + string(userID)

	// These are the shapes left behind when an older build let PocketBase
	// normalize JSON-like strings while saving filter IDs and sync tokens.
	if err := pb.SetState(b.app, filterKey, int64(123)); err != nil {
		t.Fatal(err)
	}
	if err := pb.SetState(b.app, nextBatchKey, true); err != nil {
		t.Fatal(err)
	}

	store := newPersistentSyncStore(b.app)
	if filterID, err := store.LoadFilterID(ctx, userID); err != nil || filterID != "123" {
		t.Fatalf("LoadFilterID = %q, %v", filterID, err)
	}
	if token, err := store.LoadNextBatch(ctx, userID); err != nil || token != "true" {
		t.Fatalf("LoadNextBatch = %q, %v", token, err)
	}

	for key, want := range map[string]string{filterKey: "123", nextBatchKey: "true"} {
		var repaired string
		if ok, err := pb.GetState(b.app, key, &repaired); err != nil || !ok || repaired != want {
			t.Fatalf("state %q was not repaired: %q, %v, %v", key, repaired, ok, err)
		}
	}
}

func TestRoomOwnershipAndMembershipSurviveCacheReload(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	roomID := id.RoomID("!room:example.org")
	creator := id.UserID("@alice:example.org")
	key := ""
	createContent := map[string]any{"creator": string(creator), "additional_creators": []string{"@bob:example.org"}}
	createRaw, _ := json.Marshal(createContent)
	create := &event.Event{
		ID: "$create", RoomID: roomID, Sender: creator, StateKey: &key,
		Type: event.StateCreate, Timestamp: 1,
		Content: event.Content{Raw: createContent, VeryRaw: createRaw},
	}
	create.Type.Class = event.StateEventType
	_ = create.Content.ParseRaw(create.Type)
	b.applyStateGuarded(create)
	for _, userID := range []id.UserID{creator, "@bob:example.org"} {
		_ = b.upsertMemberRecord(MemberUpdate{RoomID: roomID, UserID: userID, Membership: event.MembershipJoin})
		b.applyStateGuarded(memberEvent(roomID, userID, event.MembershipJoin))
	}
	reloaded := &Bot{
		cfg: b.cfg, app: b.app, log: b.log,
		rooms: map[id.RoomID]*RoomInfo{}, members: map[id.RoomID]map[id.UserID]MemberState{},
		roomIDs: map[id.RoomID]string{}, pendingCount: map[id.RoomID]struct{}{},
		lastCountWrite: map[id.RoomID]time.Time{}, settings: b.settings,
	}
	reloaded.loadRoomCache(context.Background())
	info, ok := reloaded.RoomInfo(roomID)
	if !ok {
		t.Fatal("room missing after cache reload")
	}
	if info.Creator != creator || len(info.AdditionalCreators) != 1 || info.AdditionalCreators[0] != "@bob:example.org" {
		t.Fatalf("creator metadata lost: creator=%q additional=%v", info.Creator, info.AdditionalCreators)
	}
	if info.MemberCount != 2 {
		t.Fatalf("member count = %d, want 2", info.MemberCount)
	}
	// A partial membership update must decrement the persisted count instead of
	// resetting it to zero.
	reloaded.applyStateGuarded(memberEvent(roomID, "@bob:example.org", event.MembershipLeave))
	updated, _ := reloaded.RoomInfo(roomID)
	if updated.MemberCount != 1 {
		t.Fatalf("member count after leave = %d, want 1", updated.MemberCount)
	}
}

func memberEvent(roomID id.RoomID, userID id.UserID, membership event.Membership) *event.Event {
	key := string(userID)
	content := map[string]any{"membership": string(membership)}
	raw, _ := json.Marshal(content)
	evt := &event.Event{
		ID: id.EventID("$member-" + string(userID) + "-" + string(membership)), RoomID: roomID, Sender: userID,
		StateKey: &key, Type: event.StateMember, Timestamp: 2,
		Content: event.Content{Raw: content, VeryRaw: raw},
	}
	evt.Type.Class = event.StateEventType
	_ = evt.Content.ParseRaw(evt.Type)
	return evt
}
