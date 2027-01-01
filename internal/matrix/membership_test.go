// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestRefreshMemberUsesLiveState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"membership":"leave","displayname":"Alice"}`))
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	userID := id.UserID("@alice:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	b.members[roomID] = map[id.UserID]MemberState{userID: {Membership: event.MembershipJoin}}

	state, known, err := b.RefreshMember(context.Background(), roomID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !known || state.Membership != event.MembershipLeave || state.DisplayName != "Alice" {
		t.Fatalf("state = %+v, known=%v", state, known)
	}
	cached, ok := b.Member(roomID, userID)
	if !ok || cached != state {
		t.Fatalf("cached member = %+v, known=%v", cached, ok)
	}

}

func TestRefreshMemberClearsAbsentStaleMember(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"Member state not found"}`))
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	userID := id.UserID("@alice:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	b.members[roomID] = map[id.UserID]MemberState{userID: {Membership: event.MembershipJoin}}
	_, known, err := b.RefreshMember(context.Background(), roomID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("absent member state reported as known")
	}
	if _, ok := b.Member(roomID, userID); ok {
		t.Fatal("stale cached member was not removed")
	}

}

func TestReconcileMemberCacheReplacesStaleMembersOnce(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/members") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"chunk":[
			{"type":"m.room.member","state_key":"@alice:example.org","sender":"@alice:example.org","content":{"membership":"join"}},
			{"type":"m.room.member","state_key":"@bob:example.org","sender":"@bob:example.org","content":{"membership":"leave"}}
		]}`))
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	joined := id.RoomID("!joined:example.org")
	left := id.RoomID("!left:example.org")
	alice := id.UserID("@alice:example.org")
	bob := id.UserID("@bob:example.org")
	stale := id.UserID("@stale:example.org")
	b.rooms[joined] = &RoomInfo{RoomID: joined, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(joined)
	b.markMembersComplete(joined)
	b.rooms[left] = &RoomInfo{RoomID: left, Type: pb.RoomTypeRoom, Membership: event.MembershipLeave}
	b.markRoomMetadataFresh(left)
	b.markMembersComplete(left)
	b.members[joined] = map[id.UserID]MemberState{
		alice: {Membership: event.MembershipLeave},
		stale: {Membership: event.MembershipJoin},
	}
	b.reconcileMemberCache(context.Background())
	if got := calls.Load(); got != 1 {
		t.Fatalf("member list calls = %d, want 1", got)
	}
	if state, ok := b.Member(joined, alice); !ok || state.Membership != event.MembershipJoin {
		t.Fatalf("alice = %+v, known=%v", state, ok)
	}
	if state, ok := b.Member(joined, bob); !ok || state.Membership != event.MembershipLeave {
		t.Fatalf("bob = %+v, known=%v", state, ok)
	}
	if _, ok := b.Member(joined, stale); ok {
		t.Fatal("stale cached member survived reconciliation")
	}
	if info, ok := b.RoomInfo(joined); !ok || info.MemberCount != 1 {
		t.Fatalf("joined room info = %+v, ok=%v", info, ok)
	}

}
