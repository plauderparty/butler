// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

func TestRefreshRoomMetadataReplacesStaleSnapshot(t *testing.T) {
	spaceID := id.RoomID("!space:example.org")
	kept := id.RoomID("!kept:remote.test")
	gone := id.RoomID("!gone:remote.test")
	keptParent := id.RoomID("!parent:remote.test")
	goneParent := id.RoomID("!oldparent:remote.test")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/state") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"type": "m.room.create", "state_key": "", "sender": "@owner:example.org", "event_id": "$create", "origin_server_ts": 1,
				"content": map[string]any{"room_version": "10", "type": "m.space"}},
			{"type": "m.room.name", "state_key": "", "sender": "@owner:example.org", "event_id": "$name", "origin_server_ts": 2,
				"content": map[string]any{"name": "Current Space"}},
			{"type": "m.room.join_rules", "state_key": "", "sender": "@owner:example.org", "event_id": "$rules", "origin_server_ts": 3,
				"content": map[string]any{"join_rule": "public"}},
			{"type": "m.space.child", "state_key": string(kept), "sender": "@owner:example.org", "event_id": "$child", "origin_server_ts": 4,
				"content": map[string]any{"via": []string{"remote.test", "backup.test"}}},
			{"type": "m.space.parent", "state_key": string(keptParent), "sender": "@owner:example.org", "event_id": "$parent", "origin_server_ts": 5,
				"content": map[string]any{"via": []string{"parent.test"}, "canonical": true}},
		})
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	b.rooms[spaceID] = &RoomInfo{
		RoomID:        spaceID,
		Name:          "Stale Space",
		Topic:         "stale topic",
		Type:          pb.RoomTypeRoom,
		Membership:    event.MembershipJoin,
		JoinSource:    JoinSourceOwnerInvite,
		OwnerKicked:   true,
		BlockedReason: "local note",
		SpaceChildren: map[id.RoomID]SpaceChild{
			kept: {Via: []string{"old.test"}},
			gone: {Via: []string{"gone.test"}},
		},
		SpaceParents: map[id.RoomID]SpaceParent{
			goneParent: {Via: []string{"gone.test"}},
		},
		CallMembers: map[string]CallMember{},
	}
	b.SetReadyForTest(true)

	bus := events.New(zerolog.Nop(), 16)
	received := make(chan events.Event, 4)
	bus.Subscribe(events.Subscription{
		Name: "metadata-refresh",
		Handler: func(_ context.Context, evt events.Event) error {
			received <- evt
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bus.Start(ctx, 1)
	defer bus.Stop()
	b.SetEventBus(bus)

	if err := b.RefreshRoomMetadata(context.Background(), spaceID); err != nil {
		t.Fatal(err)
	}

	info, ok := b.RoomInfo(spaceID)
	if !ok {
		t.Fatal("room missing after metadata refresh")
	}
	if !info.IsSpace() || info.Name != "Current Space" || info.Topic != "" {
		t.Fatalf("refreshed metadata = %+v", info)
	}
	if info.JoinRules.Rule != event.JoinRulePublic {
		t.Fatalf("join rules = %+v", info.JoinRules)
	}
	if len(info.SpaceChildren) != 1 {
		t.Fatalf("space children = %+v, want only kept child", info.SpaceChildren)
	}
	child, ok := info.SpaceChildren[kept]
	if !ok || len(child.Via) != 2 || child.Via[0] != "remote.test" || child.Via[1] != "backup.test" {
		t.Fatalf("kept child = %+v, ok=%v", child, ok)
	}
	if _, ok := info.SpaceParents[keptParent]; !ok || len(info.SpaceParents) != 1 {
		t.Fatalf("space parents = %+v, want only kept parent", info.SpaceParents)
	}
	if info.Membership != event.MembershipJoin || info.JoinSource != JoinSourceOwnerInvite || !info.OwnerKicked || info.BlockedReason != "local note" {
		t.Fatalf("local bookkeeping overwritten: %+v", info)
	}
	if !b.RoomMetadataFresh(spaceID) {
		t.Fatal("successfully refreshed room is not marked fresh")
	}

	rec, err := app.FindFirstRecordByFilter(pb.CollectionRooms,
		pb.Eq(pb.FieldRoomID, "id"), map[string]any{"id": string(spaceID)})
	if err != nil {
		t.Fatal(err)
	}
	persisted := map[id.RoomID]SpaceChild{}
	recordutil.DecodeJSON(rec, pb.FieldSpaceChildren, &persisted)
	if len(persisted) != 1 || len(persisted[kept].Via) != 2 {
		t.Fatalf("persisted space children = %+v", persisted)
	}

	select {
	case evt := <-received:
		t.Fatalf("metadata refresh published automation event: %+v", evt)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRefreshRoomMetadataFailureKeepsCachedState(t *testing.T) {
	spaceID := id.RoomID("!space:example.org")
	child := id.RoomID("!child:remote.test")
	var fail atomic.Bool
	fail.Store(true)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/state") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"state unavailable"}`))
			return
		}
		// The refreshed room no longer declares the stale child.
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"type": "m.room.create", "state_key": "", "sender": "@owner:example.org", "event_id": "$create", "origin_server_ts": 1,
				"content": map[string]any{"room_version": "10", "type": "m.space"}},
		})
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	b.rooms[spaceID] = &RoomInfo{
		RoomID:     spaceID,
		Type:       pb.RoomTypeSpace,
		Membership: event.MembershipJoin,
		SpaceChildren: map[id.RoomID]SpaceChild{
			child: {Via: []string{"old.test"}},
		},
		SpaceParents: map[id.RoomID]SpaceParent{},
		CallMembers:  map[string]CallMember{},
	}
	b.SetReadyForTest(true)

	if err := b.RefreshRoomMetadata(context.Background(), spaceID); err == nil {
		t.Fatal("metadata refresh succeeded for unavailable state")
	}
	info, _ := b.RoomInfo(spaceID)
	if len(info.SpaceChildren) != 1 || info.SpaceChildren[child].Via[0] != "old.test" {
		t.Fatalf("cached children were modified after failed refresh: %+v", info.SpaceChildren)
	}
	if b.RoomMetadataFresh(spaceID) {
		t.Fatal("failed metadata refresh did not mark room stale")
	}

	fail.Store(false)
	if err := b.RefreshRoomMetadata(context.Background(), spaceID); err != nil {
		t.Fatal(err)
	}
	info, _ = b.RoomInfo(spaceID)
	if len(info.SpaceChildren) != 0 {
		t.Fatalf("removed child survived authoritative snapshot: %+v", info.SpaceChildren)
	}
	if !b.RoomMetadataFresh(spaceID) {
		t.Fatal("recovered metadata not marked fresh")
	}
}

func TestActorPowerLevelTreatsImplicitCreatorsAsOwners(t *testing.T) {
	creator, additional, other := id.UserID("@creator:test"), id.UserID("@additional:test"), id.UserID("@other:test")
	info := RoomInfo{
		Creator:            creator,
		AdditionalCreators: []id.UserID{additional},
		PowerLevels:        &event.PowerLevelsEventContent{Users: map[id.UserID]int{other: 50}},
	}
	if got := info.ActorPowerLevel(creator); got != OwnerPowerLevel {
		t.Fatalf("creator power = %d, want %d", got, OwnerPowerLevel)
	}
	if got := info.ActorPowerLevel(additional); got != OwnerPowerLevel {
		t.Fatalf("additional creator power = %d, want %d", got, OwnerPowerLevel)
	}
	if got := info.ActorPowerLevel(other); got != 50 {
		t.Fatalf("explicit user power = %d, want 50", got)
	}
	if got := info.ActorPowerLevel("@missing:test"); got != 0 {
		t.Fatalf("missing user power = %d, want 0", got)
	}
}
