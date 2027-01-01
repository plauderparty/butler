// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func directTestRoom(b *Bot, roomID id.RoomID, name, topic string, rule event.JoinRule, members ...id.UserID) {
	info := &RoomInfo{
		RoomID: roomID, Name: name, Topic: topic, Membership: event.MembershipJoin,
		JoinRules: JoinRules{Rule: rule},
	}
	b.rooms[roomID] = info
	b.members[roomID] = make(map[id.UserID]MemberState, len(members))
	for i, userID := range members {
		display := ""
		if i > 0 {
			display = "Alice"
		}
		b.members[roomID][userID] = MemberState{Membership: event.MembershipJoin, DisplayName: display}
	}
	b.markMembersComplete(roomID)
}

func TestClassifyDirectRoomRestoresDMShapeAfterRestart(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	bot := b.UserID()
	alice := id.UserID("@alice:test")
	room := id.RoomID("!dm:test")
	directTestRoom(b, room, "", "", event.JoinRuleInvite, bot, alice)
	b.classifyDirectRoom(room)
	info, _ := b.RoomInfo(room)
	if !info.IsDM() || info.Type != pb.RoomTypeDM {
		t.Fatalf("DM shape not classified: %+v", info)
	}
}

func TestClassifyDirectRoomRequiresUnambiguousTwoPersonShape(t *testing.T) {
	cases := map[string]struct {
		name   string
		topic  string
		rule   event.JoinRule
		extra  bool
		parent bool
		want   bool
	}{
		"plain pair":          {want: true},
		"peer display name":   {name: "Alice", want: true},
		"custom room name":    {name: "Team"},
		"topic set":           {topic: "Chat"},
		"public room":         {rule: event.JoinRulePublic},
		"three members":       {extra: true},
		"inside a Space":      {parent: true},
		"peer name with room": {name: "Alice", topic: "notes"},
	}
	for label, tc := range cases {
		t.Run(label, func(t *testing.T) {
			b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
			bot := b.UserID()
			alice := id.UserID("@alice:test")
			room := id.RoomID("!room:test")
			rule := tc.rule
			if rule == "" {
				rule = event.JoinRuleInvite
			}
			members := []id.UserID{bot, alice}
			if tc.extra {
				members = append(members, id.UserID("@bob:test"))
			}
			directTestRoom(b, room, tc.name, tc.topic, rule, members...)
			if tc.parent {
				info := b.rooms[room]
				info.SpaceParents = map[id.RoomID]SpaceParent{"!space:test": {Via: []string{"test"}}}
			}
			b.classifyDirectRoom(room)
			info, _ := b.RoomInfo(room)
			if info.IsDM() != tc.want {
				t.Fatalf("IsDM = %v, want %v for %+v", info.IsDM(), tc.want, info)
			}
		})
	}
}

func TestDirectChatAccountDataMarksRooms(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	room := id.RoomID("!direct:test")
	b.rooms[room] = &RoomInfo{RoomID: room, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin, Name: "Custom"}
	b.applyDirectChatsRaw(map[string]any{
		"@alice:test": []any{string(room)},
	})
	info, _ := b.RoomInfo(room)
	if !info.IsDM() || info.Type != pb.RoomTypeDM {
		t.Fatalf("m.direct entry not applied: %+v", info)
	}
	if !b.IsDirectRoom(room) {
		t.Fatal("directRooms map missing entry")
	}
}

func TestLoadDirectChatsReadsAccountDataBeforeSync(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/account_data/m.direct") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string][]string{
			"@alice:test": {"!direct:test"},
		})
	}))
	defer server.Close()
	b, _ := newMatrixTestBot(t, server.URL)
	room := id.RoomID("!direct:test")
	b.rooms[room] = &RoomInfo{RoomID: room, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin}
	b.loadDirectChats(context.Background())
	info, _ := b.RoomInfo(room)
	if !info.IsDM() {
		t.Fatalf("startup m.direct load failed: %+v", info)
	}
}

func TestReplaceRoomMembersClassifiesDirectChat(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	bot := b.UserID()
	alice := id.UserID("@alice:test")
	room := id.RoomID("!dm-members:test")
	b.rooms[room] = &RoomInfo{
		RoomID: room, Membership: event.MembershipJoin,
		JoinRules: JoinRules{Rule: event.JoinRuleInvite},
	}
	b.replaceRoomMembers(room, map[id.UserID]MemberState{
		bot:   {Membership: event.MembershipJoin},
		alice: {Membership: event.MembershipJoin},
	})
	info, _ := b.RoomInfo(room)
	if !info.IsDM() {
		t.Fatalf("direct chat after member load = %+v", info)
	}
}

func TestRememberDirectInviteMarksDirectChatAndPersists(t *testing.T) {
	persisted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/account_data/m.direct") {
			select {
			case persisted <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	b, _ := newMatrixTestBot(t, server.URL)
	bot := b.UserID()
	alice := id.UserID("@alice:test")
	room := id.RoomID("!direct-invite:test")
	b.rooms[room] = &RoomInfo{RoomID: room, Membership: event.MembershipInvite, JoinRules: JoinRules{Rule: event.JoinRuleInvite}}
	stateKey := string(bot)
	evt := &event.Event{
		RoomID: room, Sender: alice, Type: event.StateMember, StateKey: &stateKey,
		Content: event.Content{
			Raw:    map[string]any{"membership": "invite", "is_direct": true},
			Parsed: &event.MemberEventContent{Membership: event.MembershipInvite, IsDirect: true},
		},
	}
	b.rememberDirectInvite(evt)
	if !b.IsDirectRoom(room) {
		t.Fatal("explicit direct invite was not remembered")
	}
	select {
	case <-persisted:
	case <-time.After(2 * time.Second):
		t.Fatal("m.direct account data was not persisted")
	}
}
