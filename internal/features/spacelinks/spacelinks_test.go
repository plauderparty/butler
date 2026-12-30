// SPDX-License-Identifier: GPL-3.0-or-later

package spacelinks

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	framework "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx    *testsupport.Fixture
	hs    *testsupport.FakeHomeserver
	reg   *framework.Registry
	owner id.UserID
	bot   id.UserID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	reg := framework.NewRegistry()
	if err := reg.Add(New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	return &fixture{fx: fx, hs: hs, reg: reg, owner: id.UserID("@owner:test"), bot: fx.Bot.UserID()}
}

func (fx *fixture) seedRoom(t *testing.T, roomID id.RoomID, name string, isSpace bool, ownerPL, botPL int, extra ...testsupport.FakeStateEvent) {
	t.Helper()
	kind, roomType := "room", "room"
	create := map[string]any{"room_version": "10"}
	if isSpace {
		kind, roomType = "space", "space"
		create["type"] = "m.space"
	}
	testsupport.Room(t, fx.fx.Bot, roomID, name, kind, event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: ownerPL, fx.bot: botPL})
	state := []testsupport.FakeStateEvent{
		{Type: event.StateCreate.Type, Content: create},
		{Type: event.StateRoomName.Type, Content: map[string]any{"name": name}},
		{Type: event.StatePowerLevels.Type, Content: map[string]any{
			"users":         map[string]any{string(fx.owner): ownerPL, string(fx.bot): botPL},
			"users_default": 0, "events_default": 0, "state_default": 50,
			"ban": 50, "kick": 50, "invite": 50,
		}},
		{Type: event.StateMember.Type, StateKey: string(fx.owner), Content: map[string]any{"membership": "join"}},
		{Type: event.StateMember.Type, StateKey: string(fx.bot), Content: map[string]any{"membership": "join"}},
	}
	state = append(state, extra...)
	fx.hs.SetRoomState(roomID, state...)
	fx.hs.SetMemberState(roomID, fx.owner, event.MembershipJoin)
	fx.hs.SetMemberState(roomID, fx.bot, event.MembershipJoin)
	if err := fx.fx.Bot.RefreshRoomMetadata(context.Background(), roomID); err != nil {
		t.Fatalf("refresh %s: %v", roomID, err)
	}
	_ = roomType
}

func (fx *fixture) call(t *testing.T, path []string, parent id.RoomID, args framework.Arguments) (framework.Response, error) {
	t.Helper()
	spec, manifest, consumed, ok := fx.reg.MatchCommand(path)
	if !ok || consumed != len(path) || manifest.Key != Key {
		t.Fatalf("command %v not registered", path)
	}
	if !spec.DirectOnly {
		t.Fatalf("admin command %v is not direct-only", path)
	}
	cctx := &framework.CommandContext{
		Feature: Key, Actor: fx.owner, Role: framework.Owner,
		Target: framework.Target{Kind: spaces.KindSpace, ID: parent}, Arguments: args,
	}
	if spec.Preflight != nil {
		if err := spec.Preflight(context.Background(), cctx); err != nil {
			return framework.Response{}, err
		}
	}
	return spec.Handler(context.Background(), cctx)
}

func TestSharedPathRegistrationAndLegacyAlias(t *testing.T) {
	fx := newFixture(t)
	spec, manifest, consumed, ok := fx.reg.MatchCommand([]string{"space", "room", "list"})
	if !ok || consumed != 3 || manifest.Key != Key || spec.Path()[0] != "space" {
		t.Fatalf("canonical command = %+v %+v %d %v", spec, manifest, consumed, ok)
	}
	if _, _, _, ok := fx.reg.MatchCommand([]string{"space-links", "list"}); ok {
		t.Fatal("ambiguous legacy action alias was registered for the new grouped feature")
	}
	group, ok := fx.reg.Group([]string{"space", "room"})
	if !ok || group.Summary == "" {
		t.Fatalf("group metadata missing: %+v %v", group, ok)
	}
}

func TestAddListAndRemoveRoomWithoutDeletingIt(t *testing.T) {
	fx := newFixture(t)
	parent := id.RoomID("!space:test")
	child := id.RoomID("!room:test")
	fx.seedRoom(t, parent, "Parent Space", true, 100, 100)
	fx.seedRoom(t, child, "Child Room", false, 100, 100)

	list, err := fx.call(t, []string{"space", "room", "list"}, parent, nil)
	if err != nil || !strings.Contains(list.Text, "No rooms") {
		t.Fatalf("empty list = %q err=%v", list.Text, err)
	}
	addSpec, _, _, _ := fx.reg.MatchCommand([]string{"space", "room", "add"})
	params, err := addSpec.ModelParameters(context.Background(), framework.TargetQuery{Actor: fx.owner})
	if err != nil || len(params) != 1 || len(params[0].Values) != 1 || params[0].Values[0] != "Child Room (!room:test)" {
		t.Fatalf("model choices = %+v err=%v", params, err)
	}
	added, err := fx.call(t, []string{"space", "room", "add"}, parent, framework.Arguments{"room": params[0].Values[0]})
	if err != nil || !strings.Contains(added.Text, string(child)) {
		t.Fatalf("add = %q err=%v", added.Text, err)
	}
	info, _ := fx.fx.Bot.RoomInfo(parent)
	if _, ok := info.SpaceChildren[child]; !ok {
		t.Fatal("room was not linked in parent state")
	}
	listed, err := fx.call(t, []string{"space", "room", "list"}, parent, nil)
	if err != nil || !strings.Contains(listed.Text, "Child Room") || !strings.Contains(listed.Text, string(child)) {
		t.Fatalf("list = %q err=%v", listed.Text, err)
	}
	if _, err := fx.call(t, []string{"space", "subspace", "list"}, parent, nil); err != nil {
		t.Fatal(err)
	}
	removed, err := fx.call(t, []string{"space", "room", "remove"}, parent, framework.Arguments{"room": string(child)})
	if err != nil || !strings.Contains(removed.Text, "not deleted") {
		t.Fatalf("remove = %q err=%v", removed.Text, err)
	}
	info, _ = fx.fx.Bot.RoomInfo(parent)
	if _, ok := info.SpaceChildren[child]; ok {
		t.Fatal("room still linked in parent state")
	}
	// The child must still exist in Butler's projection and Matrix state.
	if _, ok := fx.fx.Bot.RoomInfo(child); !ok {
		t.Fatal("remove deleted or discarded the child room")
	}
}

func TestRemoveRequiresOneConcreteChildAtATime(t *testing.T) {
	fx := newFixture(t)
	parent := id.RoomID("!space:test")
	first := id.RoomID("!first:test")
	second := id.RoomID("!second:test")
	fx.seedRoom(t, parent, "Parent Space", true, 100, 100)
	fx.seedRoom(t, first, "First Room", false, 100, 100)
	fx.seedRoom(t, second, "Second Room", false, 100, 100)
	for _, child := range []id.RoomID{first, second} {
		if _, err := fx.call(t, []string{"space", "room", "add"}, parent, framework.Arguments{"room": string(child)}); err != nil {
			t.Fatal(err)
		}
	}

	for _, ref := range []string{"*", "all", string(first) + "," + string(second), string(first) + " " + string(second)} {
		if _, err := fx.call(t, []string{"space", "room", "remove"}, parent, framework.Arguments{"room": ref}); err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Fatalf("bulk ref %q error = %v", ref, err)
		}
	}
	info, _ := fx.fx.Bot.RoomInfo(parent)
	if len(info.SpaceChildren) != 2 {
		t.Fatalf("bulk reject changed children: %+v", info.SpaceChildren)
	}

	if _, err := fx.call(t, []string{"space", "room", "remove"}, parent, framework.Arguments{"room": string(first)}); err != nil {
		t.Fatalf("single remove failed: %v", err)
	}
	info, _ = fx.fx.Bot.RoomInfo(parent)
	if _, remains := info.SpaceChildren[second]; !remains {
		t.Fatal("removing one room also removed another")
	}
	if _, removed := info.SpaceChildren[first]; removed {
		t.Fatal("selected room was not removed")
	}
}

func TestAddRejectsWrongKindCycleAndMissingAuthority(t *testing.T) {
	fx := newFixture(t)
	parent := id.RoomID("!space:test")
	room := id.RoomID("!room:test")
	otherSpace := id.RoomID("!other-space:test")
	fx.seedRoom(t, parent, "Parent Space", true, 100, 100)
	fx.seedRoom(t, room, "Room", false, 100, 100)
	fx.seedRoom(t, otherSpace, "Other Space", true, 100, 100,
		testsupport.FakeStateEvent{Type: event.StateSpaceChild.Type, StateKey: string(parent), Content: map[string]any{"via": []string{"test"}}})

	if _, err := fx.call(t, []string{"space", "subspace", "add"}, parent, framework.Arguments{"subspace": string(room)}); err == nil {
		t.Fatal("room accepted by subspace command")
	}
	if _, err := fx.call(t, []string{"space", "subspace", "add"}, parent, framework.Arguments{"subspace": string(otherSpace)}); err == nil || !strings.Contains(err.Error(), "contains this Space") {
		t.Fatalf("cyclic Space link error = %v", err)
	}

	weak := id.RoomID("!weak:test")
	fx.seedRoom(t, weak, "Weak Space", true, 0, 100)
	if _, err := fx.call(t, []string{"space", "subspace", "add"}, parent, framework.Arguments{"subspace": string(weak)}); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("missing sender authority error = %v", err)
	}
}

func TestListOmitsUnverifiableChildren(t *testing.T) {
	fx := newFixture(t)
	parent := id.RoomID("!space:test")
	joined := id.RoomID("!joined:test")
	fx.seedRoom(t, parent, "Parent Space", true, 100, 100,
		testsupport.FakeStateEvent{Type: event.StateSpaceChild.Type, StateKey: string(joined), Content: map[string]any{"via": []string{"test"}}},
		testsupport.FakeStateEvent{Type: event.StateSpaceChild.Type, StateKey: "!unknown:test", Content: map[string]any{"via": []string{"test"}}},
	)
	fx.seedRoom(t, joined, "Joined Room", false, 100, 100)
	resp, err := fx.call(t, []string{"space", "room", "list"}, parent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Joined Room") || strings.Contains(resp.Text, "unknown") ||
		!strings.Contains(resp.Text, "1 unverifiable or protected") {
		t.Fatalf("list did not fail closed for unknown child: %q", resp.Text)
	}
}
