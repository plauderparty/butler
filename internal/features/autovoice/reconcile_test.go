// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type voiceFixture struct {
	fx    *testsupport.Fixture
	hs    *testsupport.FakeHomeserver
	f     *Feature
	owner id.UserID
	root  id.RoomID
	sub   id.RoomID
	now   time.Time
}

func newVoiceFixture(t *testing.T) *voiceFixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	reg := framework.NewRegistry()
	f := New()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	fx.Bot.SetReadyForTest(true)
	now := time.Now().UTC().Add(time.Second).Truncate(time.Second)
	vf := &voiceFixture{fx: fx, hs: hs, f: f, owner: id.UserID("@owner:test"), root: id.RoomID("!space:test"), sub: id.RoomID("!cs:test"), now: now}
	f.now = func() time.Time { return vf.now }
	bot := fx.Bot.UserID()
	users := map[id.UserID]int{vf.owner: 100, bot: 100}
	testsupport.Room(t, fx.Bot, vf.root, "Space", "space", event.JoinRuleInvite, vf.owner, users)
	testsupport.Room(t, fx.Bot, vf.sub, "Counter-Strike", "space", event.JoinRuleInvite, vf.owner, users)
	testsupport.Child(t, fx.Bot, vf.root, vf.sub, true)
	seedSpaceState(hs, vf.root, "Space", vf.owner, bot, map[id.RoomID]bool{vf.sub: true})
	seedSpaceState(hs, vf.sub, "Counter-Strike", vf.owner, bot, nil)
	return vf
}

func seedSpaceState(hs *testsupport.FakeHomeserver, roomID id.RoomID, name string, owner, bot id.UserID, children map[id.RoomID]bool) {
	events := []testsupport.FakeStateEvent{
		{Type: "m.room.create", Sender: owner, Content: map[string]any{"room_version": "10", "type": "m.space"}},
		{Type: "m.room.name", Sender: owner, Content: map[string]any{"name": name}},
		{Type: "m.room.join_rules", Sender: owner, Content: map[string]any{"join_rule": "invite"}},
		{Type: "m.room.power_levels", Sender: owner, Content: map[string]any{"users": map[string]any{string(owner): 100, string(bot): 100}, "state_default": 50, "events_default": 0}},
		{Type: "m.room.member", StateKey: string(bot), Sender: bot, Content: map[string]any{"membership": "join"}},
		{Type: "m.room.member", StateKey: string(owner), Sender: owner, Content: map[string]any{"membership": "join"}},
	}
	for child := range children {
		events = append(events, testsupport.FakeStateEvent{Type: "m.space.child", StateKey: string(child), Sender: owner, Content: map[string]any{"via": []string{"test"}}})
	}
	hs.SetRoomState(roomID, events...)
}

func (v *voiceFixture) configure(t *testing.T) {
	t.Helper()
	if err := v.f.cfg.put(context.Background(), LadderConfig{
		RootID: string(v.root), TargetID: string(v.sub), Prefix: "cs-voice-", OwnerID: string(v.owner), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func (v *voiceFixture) reconcile(t *testing.T) {
	t.Helper()
	if err := v.f.reconcile(context.Background(), LadderConfig{
		RootID: string(v.root), TargetID: string(v.sub), Prefix: "cs-voice-", OwnerID: string(v.owner), Enabled: true,
	}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestReconcileCreatesOneReadyChannelAndAdvances(t *testing.T) {
	v := newVoiceFixture(t)
	v.configure(t)
	v.reconcile(t)
	markers, err := v.f.discover(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 1 {
		t.Fatalf("created %d channels, want 1", len(markers))
	}
	var first id.RoomID
	for roomID, m := range markers {
		first = roomID
		if m.Number != 1 {
			t.Fatalf("first number = %d", m.Number)
		}
	}
	info, ok := v.f.host.Rooms().Info(first)
	if !ok || info.Name != "cs-voice-1" {
		t.Fatalf("first room = %#v ok=%v", info.Name, ok)
	}
	// A joined member makes channel 1 unavailable as the empty ready room.
	// The next reconciliation must create channel 2 without touching it.
	alice := id.UserID("@alice:test")
	state := v.hs.RoomState(first)
	state = append(state, testsupport.FakeStateEvent{Type: "m.room.member", StateKey: string(alice), Sender: alice, Content: map[string]any{"membership": "join"}})
	v.hs.SetRoomState(first, state...)
	testsupport.Member(t, v.fx.Bot, first, alice, "join")
	v.reconcile(t)
	markers, _ = v.f.discover(context.Background(), true)
	if len(markers) != 2 {
		t.Fatalf("created %d channels, want 2", len(markers))
	}
	numbers := map[int]bool{}
	for _, m := range markers {
		numbers[m.Number] = true
	}
	if !numbers[1] || !numbers[2] {
		t.Fatalf("numbers = %v, want 1 and 2", numbers)
	}
}

func TestPlaceMovesChannelAcrossSubspacesWithoutRenumbering(t *testing.T) {
	v := newVoiceFixture(t)
	v.configure(t)
	v.reconcile(t)
	markers, _ := v.f.discover(context.Background(), true)
	var roomID id.RoomID
	for id, m := range markers {
		if m.Number == 1 {
			roomID = id
		}
	}
	c := &framework.CommandContext{
		Feature: Key, Actor: v.owner, Role: framework.Owner,
		Target:    framework.Target{Kind: framework.KindSpace, ID: v.root},
		Arguments: framework.Arguments{"channel": "cs-voice-1", "subspace": "Space", "position": "first"},
	}
	if _, err := v.f.cmdPlace(context.Background(), c); err != nil {
		t.Fatalf("place: %v", err)
	}
	parents := v.f.host.Spaces().Parents(roomID)
	var underRoot, underSub bool
	for _, p := range parents {
		underRoot = underRoot || p.RoomID == v.root
		underSub = underSub || p.RoomID == v.sub
	}
	if !underRoot || underSub {
		t.Fatalf("parents after move = %v, want root only", parents)
	}
	info, _ := v.f.host.Rooms().Info(roomID)
	if info.Name != "cs-voice-1" {
		t.Fatalf("move changed channel name to %q", info.Name)
	}
}
