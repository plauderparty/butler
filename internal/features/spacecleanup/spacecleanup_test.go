// SPDX-License-Identifier: GPL-3.0-or-later

package spacecleanup

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx    *testsupport.Fixture
	hs    *testsupport.FakeHomeserver
	f     *Feature
	owner id.UserID
	bot   id.UserID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	reg := feature.NewRegistry()
	f := New()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	return &fixture{
		fx: fx, hs: hs, f: f,
		owner: id.UserID("@owner:test"),
		bot:   fx.Bot.UserID(),
	}
}

func (fx *fixture) commandContext(root id.RoomID, args ...string) *feature.CommandContext {
	arguments := feature.Arguments{}
	if len(args) > 0 {
		arguments["confirm"] = args[0]
	}
	return &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: root}, Arguments: arguments,
	}
}

// seedSpace configures the fake homeserver snapshot that RefreshRoomMetadata
// reads for a Space, including its power levels and child routing entries.
func (fx *fixture) seedSpace(room id.RoomID, name string, botPL int, children map[id.RoomID][]string) {
	events := []testsupport.FakeStateEvent{
		{Type: event.StateCreate.Type, Content: map[string]any{"room_version": "10", "type": "m.space"}},
		{Type: event.StateRoomName.Type, Content: map[string]any{"name": name}},
		{Type: event.StateJoinRules.Type, Content: map[string]any{"join_rule": string(event.JoinRuleInvite)}},
		{Type: event.StatePowerLevels.Type, Content: map[string]any{
			"users":         map[string]any{string(fx.owner): 100, string(fx.bot): botPL},
			"users_default": 0, "events_default": 0, "state_default": 50,
			"ban": 50, "kick": 50, "invite": 50,
		}},
	}
	for child, via := range children {
		events = append(events, testsupport.FakeStateEvent{
			Type:     event.StateSpaceChild.Type,
			StateKey: string(child),
			Content:  map[string]any{"via": via},
		})
	}
	fx.hs.SetRoomState(room, events...)
}

func (fx *fixture) seedJoinedSpace(t *testing.T, room id.RoomID, name string, botPL int, children map[id.RoomID][]string) {
	t.Helper()
	testsupport.Room(t, fx.fx.Bot, room, name, "space", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, fx.bot: botPL})
	fx.seedSpace(room, name, botPL, children)
}

func TestManifestRequiresOwnerRole(t *testing.T) {
	if got := New().Manifest().Role; got != access.Owner {
		t.Fatalf("space-cleanup role = %s, want owner", got)
	}
}

func TestScanDoesNotMutateAndPruneRequiresConfirm(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{missing: {"test"}})

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "missing room in Space") || !strings.Contains(resp.Text, kindMissing) {
		t.Fatalf("scan did not report missing child by name: %q", resp.Text)
	}
	if strings.Contains(resp.Text, string(missing)) || strings.Contains(resp.Text, string(root)) {
		t.Fatalf("scan exposed a room ID: %q", resp.Text)
	}
	if got := len(fx.hs.StatePuts()); got != 0 {
		t.Fatalf("scan performed %d state writes", got)
	}

	if _, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root)); err == nil {
		t.Fatal("prune without confirm succeeded")
	}
	if got := len(fx.hs.StatePuts()); got != 0 {
		t.Fatalf("unconfirmed prune performed %d state writes", got)
	}

	resp, err = fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 1") {
		t.Fatalf("prune response missing removal count: %q", resp.Text)
	}
	puts := fx.hs.StatePuts()
	if len(puts) != 1 {
		t.Fatalf("state writes = %d, want 1", len(puts))
	}
	if puts[0].RoomID != root || puts[0].Type != event.StateSpaceChild.Type ||
		puts[0].StateKey != string(missing) || len(puts[0].Content) != 0 {
		t.Fatalf("unexpected removal write: %+v", puts[0])
	}
	info, _ := fx.fx.Bot.RoomInfo(root)
	if _, exists := info.SpaceChildren[missing]; exists {
		t.Fatalf("child still in local Space state: %+v", info.SpaceChildren)
	}
}

func TestScanAndPruneIncludeControlledSubSpace(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{sub: {"test"}})
	testsupport.Member(t, fx.fx.Bot, root, fx.bot, "join")
	fx.seedJoinedSpace(t, sub, "Sub Space", 100, map[id.RoomID][]string{missing: {"test"}})
	// Make the root owner the verified parent owner of the sub-Space.
	subEvents := fx.hs.RoomState(sub)
	subEvents = append(subEvents, testsupport.FakeStateEvent{
		Type: event.StateSpaceParent.Type, StateKey: string(root), Content: map[string]any{"via": []string{"test"}},
	})
	fx.hs.SetRoomState(sub, subEvents...)

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Spaces checked: 2") || !strings.Contains(resp.Text, "missing room in Sub Space") {
		t.Fatalf("scan did not inspect sub-Space by name: %q", resp.Text)
	}
	if strings.Contains(resp.Text, string(missing)) || strings.Contains(resp.Text, string(root)) || strings.Contains(resp.Text, string(sub)) {
		t.Fatalf("scan exposed a room ID: %q", resp.Text)
	}
	resp, err = fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 1") {
		t.Fatalf("sub-Space stale child not removed: %q", resp.Text)
	}
	puts := fx.hs.StatePuts()
	if len(puts) != 1 || puts[0].RoomID != sub || puts[0].StateKey != string(missing) {
		t.Fatalf("state writes = %+v", puts)
	}
}

func TestExistingUnjoinedRoomIsNotStale(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	existing := id.RoomID("!existing:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{existing: {"test"}})
	fx.hs.SetRoomState(existing, testsupport.FakeStateEvent{Type: event.StateCreate.Type, Content: map[string]any{"room_version": "10"}})

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Stale children: 0") {
		t.Fatalf("existing room reported stale: %q", resp.Text)
	}
	if remote := fx.hs.AdminRoomCalls(); len(remote) != 1 || remote[0] != existing {
		t.Fatalf("admin room lookup calls = %+v", remote)
	}
	resp, err = fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 0") || len(fx.hs.StatePuts()) != 0 {
		t.Fatalf("existing room was modified: %q %+v", resp.Text, fx.hs.StatePuts())
	}
}

func TestOwnerOfParentIsRequiredPerSpace(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	other := id.UserID("@other:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{sub: {"test"}})
	testsupport.Room(t, fx.fx.Bot, sub, "Other Sub", "space", event.JoinRuleInvite, other,
		map[id.UserID]int{other: 100, fx.bot: 100})
	subEvents := []testsupport.FakeStateEvent{
		{Type: event.StateCreate.Type, Content: map[string]any{"room_version": "10", "type": "m.space"}},
		{Type: event.StateRoomName.Type, Content: map[string]any{"name": "Other Sub"}},
		{Type: event.StateJoinRules.Type, Content: map[string]any{"join_rule": string(event.JoinRuleInvite)}},
		{Type: event.StatePowerLevels.Type, Content: map[string]any{
			"users": map[string]any{string(other): 100, string(fx.bot): 100}, "state_default": 50,
		}},
		{Type: event.StateSpaceChild.Type, StateKey: string(missing), Content: map[string]any{"via": []string{"test"}}},
	}
	fx.hs.SetRoomState(sub, subEvents...)

	resp, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Skipped: 1") || !strings.Contains(resp.Text, skipNoParentOwner) {
		t.Fatalf("did not skip non-owned sub-Space: %q", resp.Text)
	}
	if len(fx.hs.StatePuts()) != 0 {
		t.Fatalf("state modified without parent ownership: %+v", fx.hs.StatePuts())
	}
}

func TestBotPowerLevelIsRequiredWithoutAdminElevation(t *testing.T) {
	fx := newFixture(t)
	fx.hs.ForceAvailable = false
	root := id.RoomID("!space:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 0, map[id.RoomID][]string{missing: {"test"}})

	resp, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Skipped: 1") || !strings.Contains(resp.Text, skipNoBotPower) {
		t.Fatalf("did not skip missing bot power: %q", resp.Text)
	}
	if len(fx.hs.StatePuts()) != 0 {
		t.Fatalf("state modified without bot power: %+v", fx.hs.StatePuts())
	}
	if calls := fx.hs.AdminRoomAdminCalls(); len(calls) != 0 {
		t.Fatalf("elevation attempted without server-admin capability: %+v", calls)
	}
}

func TestPruneElevatesButlerOncePerParentViaServerAdmin(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	missingA := id.RoomID("!missing-a:test")
	missingB := id.RoomID("!missing-b:test")
	fx.seedJoinedSpace(t, root, "Space", 0, map[id.RoomID][]string{missingA: {"test"}, missingB: {"test"}})

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, elevationRemovable) {
		t.Fatalf("scan did not report admin elevation requirement: %q", resp.Text)
	}
	if calls := fx.hs.AdminRoomAdminCalls(); len(calls) != 0 {
		t.Fatalf("scan attempted room admin elevation: %+v", calls)
	}

	resp, err = fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 2") {
		t.Fatalf("prune did not remove stale children after elevation: %q", resp.Text)
	}
	calls := fx.hs.AdminRoomAdminCalls()
	if len(calls) != 1 || calls[0].RoomID != root || calls[0].UserID != fx.bot {
		t.Fatalf("make_room_admin calls = %+v, want one grant to Butler in %s", calls, root)
	}
	if puts := fx.hs.StatePuts(); len(puts) != 2 {
		t.Fatalf("state writes = %+v, want both stale children removed", puts)
	}
}

func TestRoomAdminElevationFailureFailsClosed(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 0, map[id.RoomID][]string{missing: {"test"}})
	fx.hs.SetAdminRoomAdminResponseFor(root, 500, "M_UNKNOWN", "boom")

	resp, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Failed: 1") || !strings.Contains(resp.Text, "boom") {
		t.Fatalf("elevation failure was not reported: %q", resp.Text)
	}
	if len(fx.hs.StatePuts()) != 0 {
		t.Fatalf("state modified after failed elevation: %+v", fx.hs.StatePuts())
	}
}

func TestUnownedSpaceIsNotElevated(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	missing := id.RoomID("!missing:test")
	fx.seedJoinedSpace(t, root, "Space", 0, map[id.RoomID][]string{missing: {"test"}})
	cmd := fx.commandContext(root, "confirm")
	cmd.Actor = id.UserID("@other:test")

	resp, err := fx.f.cmdPrune(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Skipped: 1") || !strings.Contains(resp.Text, skipNoParentOwner) {
		t.Fatalf("unowned Space was not skipped: %q", resp.Text)
	}
	if calls := fx.hs.AdminRoomAdminCalls(); len(calls) != 0 {
		t.Fatalf("unowned Space triggered elevation: %+v", calls)
	}
}

func TestAdminLookupUnavailableFailsClosed(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!child:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{child: {"test"}})
	fx.hs.SetAdminRoomResponseFor(child, 404, "M_UNRECOGNIZED", "endpoint unsupported")

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Unverified children: 1") {
		t.Fatalf("lookup failure not reported as unverified: %q", resp.Text)
	}
	resp, err = fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 0") || len(fx.hs.StatePuts()) != 0 {
		t.Fatalf("lookup failure did not fail closed: %q %+v", resp.Text, fx.hs.StatePuts())
	}
}

func TestTombstonedRoomIsRemoved(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	oldRoom := id.RoomID("!old:test")
	newRoom := id.RoomID("!new:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{oldRoom: {"test"}})
	testsupport.Room(t, fx.fx.Bot, oldRoom, "Old", "room", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, fx.bot: 100})
	testsupport.State(t, fx.fx.Bot, oldRoom, event.StateTombstone, "", map[string]any{"replacement_room": string(newRoom)})

	resp, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, kindTombstoned) || !strings.Contains(resp.Text, "Removed: 1") {
		t.Fatalf("tombstoned child not removed: %q", resp.Text)
	}
}

func TestRemovalFailureContinuesOtherFindings(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	missingRoot := id.RoomID("!missing-root:test")
	missingSub := id.RoomID("!missing-sub:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{sub: {"test"}, missingRoot: {"test"}})
	fx.seedJoinedSpace(t, sub, "Sub", 100, map[id.RoomID][]string{missingSub: {"test"}})
	subEvents := fx.hs.RoomState(sub)
	subEvents = append(subEvents, testsupport.FakeStateEvent{
		Type: event.StateSpaceParent.Type, StateKey: string(root), Content: map[string]any{"via": []string{"test"}},
	})
	fx.hs.SetRoomState(sub, subEvents...)
	fx.hs.SetStatePutResponseFor(root, 500, "M_UNKNOWN", "boom")

	resp, err := fx.f.cmdPrune(context.Background(), fx.commandContext(root, "confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Removed: 1") || !strings.Contains(resp.Text, "Failed: 1") ||
		!strings.Contains(resp.Text, "boom") {
		t.Fatalf("prune did not continue after failure: %q", resp.Text)
	}
	puts := fx.hs.StatePuts()
	if len(puts) != 1 || puts[0].RoomID != sub || puts[0].StateKey != string(missingSub) {
		t.Fatalf("expected only sub-Space removal: %+v", puts)
	}
}

func TestUnjoinedSubSpaceIsNotInspected(t *testing.T) {
	fx := newFixture(t)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	fx.seedJoinedSpace(t, root, "Space", 100, map[id.RoomID][]string{sub: {"test"}})
	testsupport.Room(t, fx.fx.Bot, sub, "Unjoined Sub", "space", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, fx.bot: 100})
	testsupport.Member(t, fx.fx.Bot, sub, fx.bot, "leave")

	resp, err := fx.f.cmdScan(context.Background(), fx.commandContext(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "sub-Space is not joined by Butler") {
		t.Fatalf("unjoined sub-Space note missing: %q", resp.Text)
	}
	if !strings.Contains(resp.Text, "Spaces checked: 1") {
		t.Fatalf("unjoined sub-Space was traversed: %q", resp.Text)
	}
}
