// SPDX-License-Identifier: GPL-3.0-or-later

package guard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fakeHS struct {
	mu     sync.Mutex
	joins  map[id.RoomID]int
	leaves map[id.RoomID]int
	server *httptest.Server
}

func newFakeHS(t *testing.T) *fakeHS {
	f := &fakeHS{joins: map[id.RoomID]int{}, leaves: map[id.RoomID]int{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.Contains(path, "/join/"):
			room := id.RoomID(strings.TrimPrefix(path[strings.Index(path, "/join/")+6:], ""))
			f.mu.Lock()
			f.joins[room]++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room})
		case strings.HasSuffix(path, "/leave"):
			parts := strings.Split(path, "/")
			room := id.RoomID("")
			for i, p := range parts {
				if p == "rooms" && i+1 < len(parts) {
					room = id.RoomID(parts[i+1])
				}
			}
			f.mu.Lock()
			f.leaves[room]++
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(path, "/state"):
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeHS) joinCount(room id.RoomID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joins[room]
}
func (f *fakeHS) leaveCount(room id.RoomID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leaves[room]
}

func newGuardFixture(t *testing.T) (*Service, *testsupport.Fixture, *fakeHS) {
	t.Helper()
	hs := newFakeHS(t)
	fx := testsupport.NewBot(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.server.URL)
	bus := events.New(zerolog.Nop(), 16)
	sp := spaces.New(fx.Bot, zerolog.Nop())
	g := New(fx.Bot, sp, bus, zerolog.Nop())
	g.kickDelay = 10 * time.Millisecond
	return g, fx, hs
}

func TestInviteRequiresSpaceOwnerForChannel(t *testing.T) {
	g, fx, hs := newGuardFixture(t)
	root := id.RoomID("!space:test")
	channel := id.RoomID("!channel:test")
	spaceOwner := id.UserID("@owner:test")
	channelAdmin := id.UserID("@admin:test")
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, spaceOwner, map[id.UserID]int{spaceOwner: 100})
	testsupport.Room(t, fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, channelAdmin, map[id.UserID]int{channelAdmin: 100})
	testsupport.Member(t, fx.Bot, channel, spaceOwner, "join")
	testsupport.Child(t, fx.Bot, root, channel, true)
	testsupport.Member(t, fx.Bot, channel, fx.Bot.UserID(), "invite")

	g.processInvite(t.Context(), events.Event{RoomID: channel, Actor: channelAdmin})
	if fx.Bot.IsQuarantined(channel) {
		t.Fatal("rejected invite left room quarantined")
	}
	if hs.leaveCount(channel) == 0 {
		t.Fatal("non-owner invite was not rejected by leaving")
	}
	// Clear cooldown and verify the verified Space owner is accepted.
	g.mu.Lock()
	g.cooldowns = map[cooldownKey]time.Time{}
	g.mu.Unlock()
	fx.Bot.UpdateRoomMeta(channel, func(info *matrix.RoomInfo) { info.Membership = event.MembershipLeave })
	g.processInvite(t.Context(), events.Event{RoomID: channel, Actor: spaceOwner})
	if fx.Bot.IsQuarantined(channel) {
		t.Fatal("accepted invite remained quarantined")
	}
	if info, _ := fx.Bot.RoomInfo(channel); info.JoinSource != "invite:owner" {
		t.Fatalf("join source = %q, want invite:owner", info.JoinSource)
	}
}

func TestOwnerKickHonouredNonOwnerKickRejoins(t *testing.T) {
	g, fx, hs := newGuardFixture(t)
	room := id.RoomID("!room:test")
	owner := id.UserID("@owner:test")
	member := id.UserID("@member:test")
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRulePublic, owner, map[id.UserID]int{owner: 100, member: 0})
	testsupport.Member(t, fx.Bot, room, id.UserID("@butler:test"), "leave")
	key := string(fx.Bot.UserID())
	content, _ := json.Marshal(map[string]any{"membership": "leave"})
	g.handleMemberEvent(events.Event{RoomID: room, Actor: owner, StateKey: &key, Content: content})
	info, _ := fx.Bot.RoomInfo(room)
	if !info.OwnerKicked {
		t.Fatal("owner kick was not recorded")
	}
	if hs.joinCount(room) != 0 {
		t.Fatal("owner kick attempted rejoin")
	}

	// Non-owner kick: clear owner-kick state and verify a rejoin is attempted.
	fx.Bot.UpdateRoomMeta(room, func(info *matrix.RoomInfo) { info.OwnerKicked = false; info.Membership = event.MembershipLeave })
	g.handleMemberEvent(events.Event{RoomID: room, Actor: member, StateKey: &key, Content: content})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hs.joinCount(room) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if hs.joinCount(room) == 0 {
		t.Fatal("non-owner kick did not trigger rejoin")
	}
}

func TestBannedBotDoesNotRejoin(t *testing.T) {
	g, fx, hs := newGuardFixture(t)
	room := id.RoomID("!room:test")
	owner := id.UserID("@owner:test")
	member := id.UserID("@member:test")
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRulePublic, owner, map[id.UserID]int{owner: 100, member: 0})
	testsupport.Member(t, fx.Bot, room, id.UserID("@butler:test"), "ban")
	key := string(fx.Bot.UserID())
	content, _ := json.Marshal(map[string]any{"membership": "ban"})
	g.handleMemberEvent(events.Event{RoomID: room, Actor: member, StateKey: &key, Content: content})
	time.Sleep(50 * time.Millisecond)
	if hs.joinCount(room) != 0 {
		t.Fatal("banned bot was rejoined")
	}
}

var _ atomic.Int32

func TestDirectChatInviteRequiresOperatorOrOwner(t *testing.T) {
	g, fx, hs := newGuardFixture(t)
	space := id.RoomID("!space:test")
	owner := id.UserID("@owner:test")
	stranger := id.UserID("@stranger:test")
	testsupport.Room(t, fx.Bot, space, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	dmOwner := id.RoomID("!dm1:test")
	dmStranger := id.RoomID("!dm2:test")
	content, _ := json.Marshal(map[string]any{"membership": "invite", "is_direct": true})
	g.processInvite(t.Context(), events.Event{RoomID: dmOwner, Actor: owner, Content: content})
	if hs.joinCount(dmOwner) != 1 {
		t.Fatal("owner-owned Space owner was not admitted to direct chat")
	}
	g.processInvite(t.Context(), events.Event{RoomID: dmStranger, Actor: stranger, Content: content})
	if hs.joinCount(dmStranger) != 0 {
		t.Fatal("stranger direct-chat invite was joined")
	}
	if hs.leaveCount(dmStranger) == 0 {
		t.Fatal("stranger direct-chat invite was not rejected")
	}
}
