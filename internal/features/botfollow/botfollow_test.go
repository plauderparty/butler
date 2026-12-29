// SPDX-License-Identifier: GPL-3.0-or-later

package botfollow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx    *testsupport.Fixture
	hs    *testsupport.FakeHomeserver
	f     *Feature
	owner id.UserID
}

func newFixture(t *testing.T, forced bool) *fixture {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = forced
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
	return &fixture{fx: fx, hs: hs, f: f, owner: id.UserID("@owner:test")}
}

func TestEnableDefaultsOffAndReportsCapability(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	if _, ok, _ := fx.f.host.Setting(spaces.KindSpace, root); ok {
		t.Fatal("feature must default to off")
	}
	ctx := &feature.CommandContext{Feature: Key, Actor: fx.owner, Role: access.Owner, Target: feature.Target{Kind: spaces.KindSpace, ID: root}}
	resp, err := fx.f.cmdEnable(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Forced joins are unavailable") || !contains(resp.Text, "private") {
		t.Fatalf("enable response did not explain fallback: %q", resp.Text)
	}
	if enabled, _ := fx.f.host.Enabled(spaces.KindSpace, root); !enabled {
		t.Fatal("enable did not persist")
	}
}

func TestRemovedManagedRoomIsLeftButIndependentInviteIsKept(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	managed := id.RoomID("!managed:test")
	invited := id.RoomID("!invited:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, managed, "Managed", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, invited, "Invited", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, root, managed, true)
	testsupport.Child(t, fx.fx.Bot, root, invited, true)
	fx.fx.Bot.UpdateRoomMeta(managed, func(info *matrix.RoomInfo) { info.JoinSource = "feature:bot-follow" })
	fx.fx.Bot.UpdateRoomMeta(invited, func(info *matrix.RoomInfo) { info.JoinSource = "invite:owner" })
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	// Both records exist; only the feature-created one is claimed.
	if rec, ok := fx.f.record(root, managed); !ok || !rec.claimed {
		t.Fatalf("managed room not claimed: %+v %v", rec, ok)
	}
	if rec, ok := fx.f.record(root, invited); !ok || rec.claimed {
		t.Fatalf("independent invite wrongly claimed: %+v %v", rec, ok)
	}
	// Remove both child links.
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(managed), map[string]any{})
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(invited), map[string]any{})
	fx.f.reconcile(context.Background())
	if fx.hs.Leaves(managed) != 1 {
		t.Fatalf("managed room leaves = %d, want 1", fx.hs.Leaves(managed))
	}
	if fx.hs.Leaves(invited) != 0 {
		t.Fatalf("independently invited room was left (%d)", fx.hs.Leaves(invited))
	}
	if _, ok := fx.f.record(root, managed); ok {
		t.Fatal("removed managed record still present")
	}
}

func TestPrivateChannelNeedsInviteWithoutCapability(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	private := id.RoomID("!private:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, private, "Private", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Member(t, fx.fx.Bot, private, fx.fx.Bot.UserID(), "leave")
	testsupport.Child(t, fx.fx.Bot, root, private, true)
	_ = fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner)
	fx.f.reconcile(context.Background())
	rec, ok := fx.f.record(root, private)
	if !ok {
		t.Fatal("record missing")
	}
	if rec.claimed {
		t.Fatal("room Butler did not join as managed must not be claimed")
	}
}

func TestUnknownPublicChildJoinsThroughQueue(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	child := id.RoomID("!public:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child)
	fx.hs.SetRoomState(child, fakeRoomState("Public", "room", event.JoinRulePublic, fx.owner, []id.RoomID{root}, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.fx.Bot.RunJoinQueueForTest(t.Context())
	fx.f.reconcile(context.Background())
	waitFor(t, func() bool { return fx.hs.Joins(child) == 1 })
	waitFor(t, func() bool {
		info, ok := fx.fx.Bot.RoomInfo(child)
		return ok && info.Membership == event.MembershipJoin
	})
	fx.f.reconcile(context.Background())
	rec, ok := fx.f.record(root, child)
	if !ok || !rec.claimed {
		t.Fatalf("joined public child not claimed: %+v %v", rec, ok)
	}
	if fx.hs.AdminJoins() != 0 {
		t.Fatalf("forced joins used without capability: %d", fx.hs.AdminJoins())
	}
}

func TestUnknownNestedSpacesAndChannelsAreDiscovered(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	sub1 := id.RoomID("!sub1:test")
	sub2 := id.RoomID("!sub2:test")
	ch1 := id.RoomID("!ch1:test")
	ch2 := id.RoomID("!ch2:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, sub1)
	fx.hs.SetRoomState(sub1, fakeRoomState("Sub 1", "space", event.JoinRuleInvite, fx.owner, []id.RoomID{root}, []id.RoomID{ch1, sub2})...)
	fx.hs.SetRoomState(ch1, fakeRoomState("Channel 1", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{sub1}, nil)...)
	fx.hs.SetRoomState(sub2, fakeRoomState("Sub 2", "space", event.JoinRuleInvite, fx.owner, []id.RoomID{sub1}, []id.RoomID{ch2, sub1})...)
	fx.hs.SetRoomState(ch2, fakeRoomState("Channel 2", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{sub2}, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	for _, roomID := range []id.RoomID{sub1, ch1, sub2, ch2} {
		rec, ok := fx.f.record(root, roomID)
		if !ok || !rec.claimed {
			t.Fatalf("nested room %s not claimed: %+v %v", roomID, rec, ok)
		}
	}
	if got := fx.hs.AdminJoins(); got != 4 {
		t.Fatalf("forced join count = %d, want 4", got)
	}
	if got := fx.hs.Leaves(ch1) + fx.hs.Leaves(ch2); got != 0 {
		t.Fatalf("nested channels were left: %d", got)
	}
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(sub1), map[string]any{})
	fx.f.reconcile(context.Background())
	for _, roomID := range []id.RoomID{sub1, ch1, sub2, ch2} {
		if got := fx.hs.Leaves(roomID); got != 1 {
			t.Fatalf("removed nested room %s leaves = %d, want 1", roomID, got)
		}
		if _, ok := fx.f.record(root, roomID); ok {
			t.Fatalf("removed nested room %s record still present", roomID)
		}
	}
}

func TestCanonicalParentWithoutViaStillTraversesSubSpace(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	channel := id.RoomID("!channel:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, sub)
	fx.hs.SetRoomState(sub, canonicalOnlyParents(fakeRoomState("Sub", "space", event.JoinRuleInvite, fx.owner, []id.RoomID{root}, []id.RoomID{channel}))...)
	fx.hs.SetRoomState(channel, canonicalOnlyParents(fakeRoomState("Channel", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{sub}, nil))...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	for _, roomID := range []id.RoomID{sub, channel} {
		rec, ok := fx.f.record(root, roomID)
		if !ok || !rec.claimed {
			t.Fatalf("canonical-parent room %s not claimed: %+v %v", roomID, rec, ok)
		}
	}
	if got := fx.hs.Leaves(sub); got != 0 {
		t.Fatalf("verified sub-Space was left %d time(s)", got)
	}
}

func TestPerRoomForcedJoinFailureDoesNotBlockSubSpace(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	bad := id.RoomID("!a-bad:test")
	sub := id.RoomID("!b-sub:test")
	channel := id.RoomID("!c-channel:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, bad)
	addChildRef(t, fx.fx.Bot, root, sub)
	fx.hs.SetRoomState(sub, fakeRoomState("Sub", "space", event.JoinRuleInvite, fx.owner, []id.RoomID{root}, []id.RoomID{channel})...)
	fx.hs.SetRoomState(channel, fakeRoomState("Channel", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{sub}, nil)...)
	fx.hs.SetAdminJoinResponseFor(bad, 404, "M_NOT_FOUND", "Room is unknown to this server")
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	for _, roomID := range []id.RoomID{sub, channel} {
		rec, ok := fx.f.record(root, roomID)
		if !ok || !rec.claimed {
			t.Fatalf("room %s blocked by sibling join failure: %+v %v", roomID, rec, ok)
		}
	}
	badRec, ok := fx.f.record(root, bad)
	if !ok || badRec.claimed {
		t.Fatalf("failed child must be recorded unclaimed: %+v %v", badRec, ok)
	}
}

func TestForcedJoinPassesChildViaServers(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	child := id.RoomID("!remote:remote.test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"via": []string{"remote.test", "backup.test"}})
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 1 {
		t.Fatalf("admin join calls = %d, want 1", len(calls))
	}
	if calls[0].RoomID != child {
		t.Fatalf("admin join room = %s, want %s", calls[0].RoomID, child)
	}
	if want := []string{"remote.test", "backup.test"}; !slices.Equal(calls[0].ServerName, want) {
		t.Fatalf("server_name = %#v, want %#v", calls[0].ServerName, want)
	}
}

func TestJoinedSubSpaceJoinsEnabledParentSpace(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, root, sub, false)
	testsupport.Member(t, fx.fx.Bot, root, fx.fx.Bot.UserID(), "leave")
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	info, ok := fx.fx.Bot.RoomInfo(root)
	if !ok || info.Membership != event.MembershipJoin {
		t.Fatalf("parent Space not joined: %+v, ok=%v", info, ok)
	}
	if calls := fx.hs.AdminJoinCalls(); len(calls) == 0 || calls[0].RoomID != root {
		t.Fatalf("admin join calls = %+v, want parent Space %s", calls, root)
	}
}

func TestProtectedRoomIsNeverFollowedOrManaged(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	admin := id.RoomID("!admin:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, admin, "Admins", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100, "@conduit:test": 100})
	testsupport.Child(t, fx.fx.Bot, root, admin, true)
	fx.fx.Bot.UpdateRoomMeta(admin, func(info *matrix.RoomInfo) { info.JoinSource = feature.JoinSourceBotFollow })
	fx.f.upsertRecord(root, admin, true)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	if fx.hs.AdminJoins() != 0 {
		t.Fatalf("protected room was force-joined: %d", fx.hs.AdminJoins())
	}
	if fx.hs.Leaves(admin) != 0 {
		t.Fatal("protected room was left")
	}
	if rec, ok := fx.f.record(root, admin); ok {
		t.Fatalf("protected room was tracked as a follow target: %+v", rec)
	}
}

func TestDeclaredSubSpaceWithoutParentIsJoinedAndTraversed(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!declared-sub:test")
	channel := id.RoomID("!declared-channel:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, sub)
	fx.hs.SetRoomState(sub, fakeRoomState("Declared Sub", "space", event.JoinRuleInvite, fx.owner, nil, []id.RoomID{channel})...)
	fx.hs.SetRoomState(channel, fakeRoomState("Declared Channel", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{sub}, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	for _, roomID := range []id.RoomID{sub, channel} {
		rec, ok := fx.f.record(root, roomID)
		if !ok || !rec.claimed {
			t.Fatalf("declared room %s not claimed: %+v %v", roomID, rec, ok)
		}
	}
	if got := fx.hs.AdminJoins(); got != 2 {
		t.Fatalf("forced joins = %d, want 2", got)
	}
}

func TestKnownLeftDeclaredSubSpaceIsRejoined(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!left-sub:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, sub, "Left Sub", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Member(t, fx.fx.Bot, sub, fx.fx.Bot.UserID(), "leave")
	addChildRef(t, fx.fx.Bot, root, sub)
	fx.hs.SetRoomState(sub, fakeRoomState("Left Sub", "space", event.JoinRuleInvite, fx.owner, nil, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	rec, ok := fx.f.record(root, sub)
	if !ok || !rec.claimed {
		t.Fatalf("known left declared sub-Space not rejoined: %+v %v", rec, ok)
	}
	if got := fx.hs.AdminJoins(); got != 1 {
		t.Fatalf("forced joins = %d, want 1", got)
	}
}

func TestNonReciprocalPrivateChannelIsLeft(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	rogue := id.RoomID("!rogue-private:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, rogue)
	fx.hs.SetRoomState(rogue, fakeRoomState("Private", "room", event.JoinRuleInvite, fx.owner, nil, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	if got := fx.hs.Leaves(rogue); got != 1 {
		t.Fatalf("non-reciprocal private channel leaves = %d, want 1", got)
	}
	if got := fx.hs.AdminJoins(); got != 1 {
		t.Fatalf("forced joins = %d, want 1", got)
	}
	if _, ok := fx.f.record(root, rogue); ok {
		t.Fatal("non-reciprocal private channel must not be recorded")
	}
}

func TestUnknownPrivateChildWithoutCapabilityStaysUnclaimed(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	child := id.RoomID("!private:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child)
	fx.hs.SetRoomState(child, fakeRoomState("Private", "room", event.JoinRuleInvite, fx.owner, []id.RoomID{root}, nil)...)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	rec, ok := fx.f.record(root, child)
	if !ok || rec.claimed {
		t.Fatalf("unjoined private child must be recorded unclaimed: %+v %v", rec, ok)
	}
	if fx.hs.AdminJoins() != 0 {
		t.Fatalf("forced joins used without capability: %d", fx.hs.AdminJoins())
	}
}

func TestMetadataRefreshUpdatesStaleChildViaBeforeForcedJoin(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	child := id.RoomID("!remote-child-without-server")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child) // stale cached via ["test"]

	rootState := fakeRoomState("Space", "space", event.JoinRuleInvite, fx.owner, nil, []id.RoomID{child})
	for i := range rootState {
		if rootState[i].Type == event.StateSpaceChild.Type {
			rootState[i].Content = map[string]any{"via": []string{"remote.test", "backup.test"}}
		}
	}
	fx.hs.SetRoomState(root, rootState...)
	fx.hs.SetRoomState(child, fakeRoomState("Remote", "room", event.JoinRulePublic, fx.owner, []id.RoomID{root}, nil)...)

	if err := fx.fx.Bot.RefreshRoomMetadata(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	info, _ := fx.fx.Bot.RoomInfo(root)
	if got := info.SpaceChildren[child].Via; !slices.Equal(got, []string{"remote.test", "backup.test"}) {
		t.Fatalf("refreshed child via = %#v", got)
	}
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 1 || calls[0].RoomID != child {
		t.Fatalf("admin join calls = %+v, want child %s", calls, child)
	}
	if want := []string{"remote.test", "backup.test"}; !slices.Equal(calls[0].ServerName, want) {
		t.Fatalf("server_name = %#v, want %#v", calls[0].ServerName, want)
	}
}

func TestServerlessChildWithoutViaDoesNotUseLocalServerFallback(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	child := id.RoomID("!serverless-child-without-server")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"order": "a"})
	fx.hs.SetRoomState(child, fakeRoomState("Local", "room", event.JoinRulePublic, fx.owner, []id.RoomID{root}, nil)...)

	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 1 {
		t.Fatalf("admin join calls = %d, want 1", len(calls))
	}
	if len(calls[0].ServerName) != 0 {
		t.Fatalf("server_name = %#v, want no invented local server", calls[0].ServerName)
	}
}

func TestServerlessPublicChildWithoutViaQueuesLocalJoin(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	child := id.RoomID("!serverless-public-without-server")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"order": "a"})
	fx.hs.SetRoomState(child, fakeRoomState("Local", "room", event.JoinRulePublic, fx.owner, []id.RoomID{root}, nil)...)

	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.fx.Bot.RunJoinQueueForTest(t.Context())
	fx.f.reconcile(context.Background())
	waitFor(t, func() bool { return fx.hs.Joins(child) == 1 })
	waitFor(t, func() bool {
		info, ok := fx.fx.Bot.RoomInfo(child)
		return ok && info.Membership == event.MembershipJoin
	})
}

func TestUnresolvableChildIsBlockedAndReported(t *testing.T) {
	fx := newFixture(t, true)
	now := time.Now()
	fx.f.retries.now = func() time.Time { return now }
	root := id.RoomID("!space:test")
	child := id.RoomID("!missing:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child)
	fx.hs.SetAdminJoinResponseFor(child, 404, "M_NOT_FOUND", "Room is unknown to this server")
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}

	fx.f.reconcile(context.Background())
	if got := len(fx.hs.AdminJoinCalls()); got != 1 {
		t.Fatalf("admin join calls = %d, want 1", got)
	}
	if got := fx.hs.Joins(child); got != 0 {
		t.Fatalf("duplicate normal join attempts = %d, want 0", got)
	}
	unresolved := fx.f.retries.UnresolvedForSpace(root)
	if len(unresolved) != 1 || unresolved[0].RoomID != child || unresolved[0].ParentID != root {
		t.Fatalf("unresolved state = %+v", unresolved)
	}
	if got := slices.Clone(unresolved[0].Via); !slices.Equal(got, []string{"test"}) {
		t.Fatalf("unresolved via = %#v", got)
	}

	fx.f.reconcile(context.Background())
	if got := len(fx.hs.AdminJoinCalls()); got != 1 {
		t.Fatalf("blocked child was retried immediately: %d calls", got)
	}

	resp, err := fx.f.cmdStatus(context.Background(), &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: root},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Unresolved children: 1") ||
		!contains(resp.Text, "Unnamed room in Space") {
		t.Fatalf("status did not report unresolved child by name: %q", resp.Text)
	}
	if contains(resp.Text, string(child)) || contains(resp.Text, string(root)) {
		t.Fatalf("status exposed a room ID: %q", resp.Text)
	}

	now = now.Add(defaultUnresolvableDelay + time.Second)
	fx.f.reconcile(context.Background())
	if got := len(fx.hs.AdminJoinCalls()); got != 2 {
		t.Fatalf("blocked child was not retried after long interval: %d calls", got)
	}
}

func TestUnresolvableChildRetriesWhenViaChanges(t *testing.T) {
	fx := newFixture(t, true)
	root := id.RoomID("!space:test")
	child := id.RoomID("!missing:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child)
	fx.hs.SetAdminJoinResponseFor(child, 404, "M_NOT_FOUND", "Room is unknown to this server")
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	if got := len(fx.hs.AdminJoinCalls()); got != 1 {
		t.Fatalf("admin join calls = %d, want 1", got)
	}

	testsupport.State(t, fx.fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"via": []string{"remote.test"}})
	fx.f.reconcile(context.Background())
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 2 {
		t.Fatalf("admin join calls after via change = %d, want 2", len(calls))
	}
	if !slices.Equal(calls[1].ServerName, []string{"remote.test"}) {
		t.Fatalf("new via servers = %#v", calls[1].ServerName)
	}
	unresolved := fx.f.retries.UnresolvedForSpace(root)
	if len(unresolved) != 1 || !slices.Equal(unresolved[0].Via, []string{"remote.test"}) {
		t.Fatalf("blocked via was not refreshed: %+v", unresolved)
	}
}

func TestQueuedUnresolvableJoinIsBlocked(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	child := id.RoomID("!missing:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	addChildRef(t, fx.fx.Bot, root, child)
	fx.hs.SetJoinResponseFor(child, 404, "M_NOT_FOUND", "Room is unknown to this server")
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.fx.Bot.RunJoinQueueForTest(t.Context())
	fx.f.reconcile(context.Background())
	waitFor(t, func() bool { return len(fx.f.retries.UnresolvedForSpace(root)) == 1 })
	if got := fx.hs.Joins(child); got != 1 {
		t.Fatalf("normal join attempts = %d, want 1", got)
	}
	fx.f.reconcile(context.Background())
	if got := fx.hs.Joins(child); got != 1 {
		t.Fatalf("blocked queued child was retried: %d attempts", got)
	}
}

func TestUntraversedSubSpaceDoesNotTriggerDescendantCleanup(t *testing.T) {
	fx := newFixture(t, false)
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	channel := id.RoomID("!nested-channel:test")
	testsupport.Room(t, fx.fx.Bot, root, "Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, root, sub, true)
	testsupport.Child(t, fx.fx.Bot, sub, channel, true)
	fx.fx.Bot.UpdateRoomMeta(channel, func(info *matrix.RoomInfo) { info.JoinSource = "feature:bot-follow" })
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	if got := fx.hs.Leaves(channel); got != 0 {
		t.Fatalf("initial reconcile left managed channel %d time(s)", got)
	}
	if _, ok := fx.f.record(root, channel); !ok {
		t.Fatal("managed channel record missing after initial reconcile")
	}

	// Make the nested Space temporarily untraversable but joinable. The walker
	// cannot inspect descendants yet, so it must not interpret them as removed.
	testsupport.JoinRule(t, fx.fx.Bot, sub, event.JoinRulePublic)
	testsupport.Member(t, fx.fx.Bot, sub, fx.fx.Bot.UserID(), "leave")
	fx.f.reconcile(context.Background())
	if got := fx.hs.Leaves(channel); got != 0 {
		t.Fatalf("untraversed sub-Space caused managed channel leave: %d", got)
	}
	if _, ok := fx.f.record(root, channel); !ok {
		t.Fatal("untraversed sub-Space caused descendant record deletion")
	}
}

func addChildRef(t *testing.T, bot *matrix.Bot, parent, child id.RoomID) {
	t.Helper()
	testsupport.State(t, bot, parent, event.StateSpaceChild, string(child), map[string]any{"via": []string{"test"}})
}

func fakeRoomState(name, kind string, joinRule event.JoinRule, owner id.UserID, parents, children []id.RoomID) []testsupport.FakeStateEvent {
	create := map[string]any{"room_version": "10"}
	if kind == "space" {
		create["type"] = "m.space"
	}
	events := []testsupport.FakeStateEvent{
		{Type: event.StateCreate.Type, Sender: owner, Content: create},
		{Type: event.StateRoomName.Type, Sender: owner, Content: map[string]any{"name": name}},
		{Type: event.StateJoinRules.Type, Sender: owner, Content: map[string]any{"join_rule": string(joinRule)}},
	}
	for _, parent := range parents {
		events = append(events, testsupport.FakeStateEvent{
			Type: event.StateSpaceParent.Type, StateKey: string(parent), Sender: owner,
			Content: map[string]any{"via": []string{"test"}},
		})
	}
	for _, child := range children {
		events = append(events, testsupport.FakeStateEvent{
			Type: event.StateSpaceChild.Type, StateKey: string(child), Sender: owner,
			Content: map[string]any{"via": []string{"test"}},
		})
	}
	return events
}

func canonicalOnlyParents(events []testsupport.FakeStateEvent) []testsupport.FakeStateEvent {
	for i := range events {
		if events[i].Type == event.StateSpaceParent.Type {
			events[i].Content = map[string]any{"canonical": true}
		}
	}
	return events
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met before timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
