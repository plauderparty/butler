// SPDX-License-Identifier: GPL-3.0-or-later

package publicdirectory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/publicsite"
	"github.com/plauderparty/butler/internal/recordutil"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx      *testsupport.Fixture
	f       *Feature
	site    *publicsite.Service
	owner   id.UserID
	root    id.RoomID
	pub     id.RoomID
	private id.RoomID
}

func newFixture(t *testing.T, global bool) *fixture {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = global
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	site := publicsite.New(fx.Bot, t.TempDir(), log)
	f := New(site)
	reg := feature.NewRegistry()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	ff := &fixture{fx: fx, f: f, site: site, owner: id.UserID("@owner:test"),
		root: id.RoomID("!space:test"), pub: id.RoomID("!public:test"), private: id.RoomID("!private:test")}
	testsupport.Room(t, fx.Bot, ff.root, "Space", "space", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Room(t, fx.Bot, ff.pub, "Public", "room", event.JoinRulePublic, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Room(t, fx.Bot, ff.private, "Private", "room", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Child(t, fx.Bot, ff.root, ff.pub, true)
	testsupport.Child(t, fx.Bot, ff.root, ff.private, true)
	if err := f.host.SetEnabled(spaces.KindSpace, ff.root, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	fx.Bot.SetReadyForTest(true)
	return ff
}

func child(snap *publicsite.Snapshot, id id.RoomID) *publicsite.Entry {
	var find func(*publicsite.Entry) *publicsite.Entry
	find = func(entry *publicsite.Entry) *publicsite.Entry {
		for _, candidate := range entry.Children {
			if candidate.RoomID == id {
				return candidate
			}
			if found := find(candidate); found != nil {
				return found
			}
		}
		return nil
	}
	for _, root := range snap.Communities {
		if found := find(root); found != nil {
			return found
		}
	}
	return nil
}

func TestPublicListedPrivateHiddenAndManualOverride(t *testing.T) {
	fx := newFixture(t, true)
	snap, err := fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	if len(snap.Communities) != 1 {
		t.Fatalf("spaces = %d", len(snap.Communities))
	}
	if e := child(snap, fx.pub); e == nil || !e.Public {
		t.Fatalf("public channel = %+v", e)
	}
	if e := child(snap, fx.private); e != nil {
		t.Fatalf("private channel listed without opt-in: %+v", e)
	}
	if err := fx.f.host.SetEnabled(spaces.KindRoom, fx.private, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, err = fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	if e := child(snap, fx.private); e == nil || e.Public {
		t.Fatalf("manually listed private channel = %+v", e)
	}
	if err := fx.f.host.SetEnabled(spaces.KindRoom, fx.pub, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, _ = fx.f.Build(context.Background())
	publicsite.SortAndIndex(snap)
	if e := child(snap, fx.pub); e != nil {
		t.Fatalf("explicitly hidden public channel still listed: %+v", e)
	}
}

func TestManualListingIsScopedToItsPublishedSpace(t *testing.T) {
	fx := newFixture(t, true)
	root2 := id.RoomID("!space2:test")
	testsupport.Room(t, fx.fx.Bot, root2, "Second Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, root2, fx.private, true)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, root2, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if err := fx.f.host.SetEnabled(spaces.KindRoom, fx.private, true,
		map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, err := fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	var rootEntry, root2Entry *publicsite.Entry
	for _, space := range snap.Communities {
		switch space.RoomID {
		case fx.root:
			rootEntry = space
		case root2:
			root2Entry = space
		}
	}
	if rootEntry == nil || root2Entry == nil {
		t.Fatalf("published spaces missing: %+v", snap.Communities)
	}
	foundManual := false
	for _, child := range rootEntry.Children {
		if child.RoomID == fx.private && !child.Public {
			foundManual = true
		}
	}
	if !foundManual {
		t.Fatalf("manual listing missing from intended Space: %+v", rootEntry.Children)
	}
	for _, child := range root2Entry.Children {
		if child.RoomID == fx.private {
			t.Fatal("manual listing leaked into another published Space")
		}
	}
}

func TestListCommandRequiresGlobalSwitch(t *testing.T) {
	fx := newFixture(t, false)
	target := feature.Target{Kind: spaces.KindSpace, ID: fx.root}
	ctx := &feature.CommandContext{Feature: Key, Actor: fx.owner, Role: access.Owner, Target: target}
	if _, err := fx.f.cmdList(context.Background(), ctx); err == nil {
		t.Fatal("list succeeded while server-wide directory switch was off")
	}
	if _, err := fx.f.Build(context.Background()); err == nil {
		t.Fatal("build succeeded while server-wide directory switch was off")
	}
}

func TestBuildBeforeMatrixReadyReturnsWaitingSentinel(t *testing.T) {
	fx := newFixture(t, true)
	fx.fx.Bot.SetReadyForTest(false)
	if _, err := fx.f.Build(context.Background()); !errors.Is(err, publicsite.ErrWaitingForMatrix) {
		t.Fatalf("build before ready = %v, want waiting sentinel", err)
	}
}

func buildSnapshot(t *testing.T, f *Feature) *publicsite.Snapshot {
	t.Helper()
	snap, err := f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	return snap
}

func TestRestrictedAndKnockRestrictedChannelsInPublicSpace(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)

	restricted := id.RoomID("!restricted:test")
	knockRestricted := id.RoomID("!knockrestricted:test")
	knock := id.RoomID("!knock:test")
	invite := id.RoomID("!inviteonly:test")
	for _, room := range []id.RoomID{restricted, knockRestricted, knock, invite} {
		testsupport.Room(t, fx.fx.Bot, room, string(room), "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
		testsupport.Child(t, fx.fx.Bot, fx.root, room, true)
	}
	testsupport.JoinRule(t, fx.fx.Bot, restricted, event.JoinRuleRestricted, fx.root)
	testsupport.JoinRule(t, fx.fx.Bot, knockRestricted, event.JoinRuleKnockRestricted, fx.root)
	testsupport.JoinRule(t, fx.fx.Bot, knock, event.JoinRuleKnock)
	testsupport.JoinRule(t, fx.fx.Bot, invite, event.JoinRuleInvite)

	snap := buildSnapshot(t, fx.f)
	for _, room := range []id.RoomID{restricted, knockRestricted} {
		entry := child(snap, room)
		if entry == nil || !entry.Public {
			t.Fatalf("publicly joinable restricted channel %s = %+v", room, entry)
		}
	}
	for _, room := range []id.RoomID{knock, invite} {
		if entry := child(snap, room); entry != nil {
			t.Fatalf("non-public channel %s listed by default: %+v", room, entry)
		}
	}
	if err := fx.f.host.SetEnabled(spaces.KindRoom, knock, true, map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap = buildSnapshot(t, fx.f)
	entry := child(snap, knock)
	if entry == nil || entry.Public {
		t.Fatalf("manually listed knock channel = %+v", entry)
	}
}

func TestRestrictedChannelNeedsPubliclyJoinableSpace(t *testing.T) {
	fx := newFixture(t, true)
	// Root Space remains invite-only.
	restricted := id.RoomID("!restricted-private-space:test")
	testsupport.Room(t, fx.fx.Bot, restricted, "Restricted", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, restricted, event.JoinRuleRestricted, fx.root)
	testsupport.Child(t, fx.fx.Bot, fx.root, restricted, true)

	if entry := child(buildSnapshot(t, fx.f), restricted); entry != nil {
		t.Fatalf("restricted channel in invite-only Space was listed: %+v", entry)
	}
}

func TestPublicSpaceRecursionAndUnsafeAllowReferences(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)

	sub := id.RoomID("!sub:test")
	deep := id.RoomID("!deep:test")
	testsupport.Room(t, fx.fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, sub, event.JoinRuleRestricted, fx.root)
	testsupport.Child(t, fx.fx.Bot, fx.root, sub, true)
	testsupport.Room(t, fx.fx.Bot, deep, "Deep", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, deep, event.JoinRuleRestricted, sub)
	testsupport.Child(t, fx.fx.Bot, sub, deep, true)

	inviteSpace := id.RoomID("!invitespace:test")
	unknown := id.RoomID("!unknownref:test")
	nonSpace := id.RoomID("!nonspace:test")
	outside := id.RoomID("!outside:test")
	cycleA := id.RoomID("!cyclea:test")
	cycleB := id.RoomID("!cycleb:test")
	for _, space := range []id.RoomID{inviteSpace, cycleA, cycleB} {
		testsupport.Room(t, fx.fx.Bot, space, string(space), "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	}
	testsupport.JoinRule(t, fx.fx.Bot, cycleA, event.JoinRuleRestricted, cycleB)
	testsupport.JoinRule(t, fx.fx.Bot, cycleB, event.JoinRuleRestricted, cycleA)
	testsupport.Child(t, fx.fx.Bot, fx.root, cycleA, true)

	testsupport.Room(t, fx.fx.Bot, nonSpace, "Public room", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, nonSpace, true)
	testsupport.Room(t, fx.fx.Bot, outside, "Outside", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, outside, event.JoinRuleRestricted, inviteSpace)
	testsupport.Child(t, fx.fx.Bot, fx.root, outside, true)

	for name, allowed := range map[string]id.RoomID{
		"!unknown:test":          unknown,
		"!nonspace-ref:test":     nonSpace,
		"!invite-space-ref:test": inviteSpace,
	} {
		room := id.RoomID(name)
		testsupport.Room(t, fx.fx.Bot, room, string(room), "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
		testsupport.JoinRule(t, fx.fx.Bot, room, event.JoinRuleRestricted, allowed)
		testsupport.Child(t, fx.fx.Bot, fx.root, room, true)
	}

	snap := buildSnapshot(t, fx.f)
	for _, room := range []id.RoomID{sub, deep} {
		entry := child(snap, room)
		if entry == nil || !entry.Public {
			t.Fatalf("recursive publicly joinable room %s = %+v", room, entry)
		}
	}
	for _, room := range []id.RoomID{
		outside, cycleA,
		id.RoomID("!unknown:test"), id.RoomID("!nonspace-ref:test"), id.RoomID("!invite-space-ref:test"),
	} {
		if entry := child(snap, room); entry != nil {
			t.Fatalf("unsafe or non-public restricted room %s listed: %+v", room, entry)
		}
	}
}

func TestJoinRuleEventsUpdateListing(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	channel := id.RoomID("!channel:test")
	testsupport.Room(t, fx.fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, channel, event.JoinRuleRestricted, fx.root)
	testsupport.Child(t, fx.fx.Bot, fx.root, channel, true)

	if entry := child(buildSnapshot(t, fx.f), channel); entry == nil {
		t.Fatalf("restricted channel not listed initially: %+v", entry)
	}
	testsupport.JoinRule(t, fx.fx.Bot, channel, event.JoinRuleInvite)
	if entry := child(buildSnapshot(t, fx.f), channel); entry != nil {
		t.Fatalf("invite-only channel still listed: %+v", entry)
	}
	testsupport.JoinRule(t, fx.fx.Bot, channel, event.JoinRuleKnockRestricted, fx.root)
	if entry := child(buildSnapshot(t, fx.f), channel); entry == nil || !entry.Public {
		t.Fatalf("knock_restricted channel not listed after update: %+v", entry)
	}
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRuleInvite)
	if entry := child(buildSnapshot(t, fx.f), channel); entry != nil {
		t.Fatalf("channel remained listed after parent Space became invite-only: %+v", entry)
	}
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	if entry := child(buildSnapshot(t, fx.f), channel); entry == nil {
		t.Fatalf("channel not relisted after parent Space became public: %+v", entry)
	}
}

func TestHierarchyChildrenUseEffectiveJoinRules(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	hs := testsupport.NewFakeHomeserver(t)

	restricted := id.RoomID("!hrestricted:test")
	hiddenKnock := id.RoomID("!hhiddenknock:test")
	hiddenUnknown := id.RoomID("!hhiddenunknown:test")
	subSpace := id.RoomID("!hsubspace:test")
	hiddenSpace := id.RoomID("!hhiddenspace:test")
	grand := id.RoomID("!hgrand:test")
	hiddenGrand := id.RoomID("!hhiddengrand:test")
	siblingSpace := id.RoomID("!hsibling:test")
	siblingRestricted := id.RoomID("!hsiblingrestricted:test")

	hs.SetHierarchy(fx.root,
		// A restricted room may reference a public Space returned later in the
		// same hierarchy response.
		testsupport.FakeHierarchyRoom{RoomID: siblingRestricted, Name: "Sibling restricted", JoinRule: event.JoinRuleRestricted, AllowedRoomIDs: []id.RoomID{siblingSpace}},
		testsupport.FakeHierarchyRoom{RoomID: siblingSpace, Name: "Sibling Space", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
		testsupport.FakeHierarchyRoom{RoomID: restricted, Name: "Restricted", JoinRule: event.JoinRuleRestricted, AllowedRoomIDs: []id.RoomID{fx.root}, NumJoinedMembers: 3},
		testsupport.FakeHierarchyRoom{RoomID: hiddenKnock, Name: "Knock", JoinRule: event.JoinRuleKnock},
		testsupport.FakeHierarchyRoom{RoomID: hiddenUnknown, Name: "Unknown ref", JoinRule: event.JoinRuleRestricted, AllowedRoomIDs: []id.RoomID{"!missing:test"}},
		testsupport.FakeHierarchyRoom{RoomID: subSpace, Name: "Public sub-Space", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
		testsupport.FakeHierarchyRoom{RoomID: hiddenSpace, Name: "Invite sub-Space", JoinRule: event.JoinRuleInvite, RoomType: "m.space"},
	)
	hs.SetHierarchy(subSpace,
		testsupport.FakeHierarchyRoom{RoomID: grand, Name: "Grandchild", JoinRule: event.JoinRuleKnockRestricted, AllowedRoomIDs: []id.RoomID{subSpace}},
		testsupport.FakeHierarchyRoom{RoomID: hiddenGrand, Name: "Hidden grandchild", JoinRule: event.JoinRuleKnock},
	)
	hs.SetHierarchy(hiddenSpace,
		testsupport.FakeHierarchyRoom{RoomID: id.RoomID("!hleaked:test"), Name: "Must not leak", JoinRule: event.JoinRulePublic},
	)
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)

	snap := buildSnapshot(t, fx.f)
	for _, room := range []id.RoomID{restricted, siblingRestricted, siblingSpace, subSpace, grand} {
		entry := child(snap, room)
		if entry == nil || !entry.Public {
			t.Fatalf("hierarchy room %s = %+v", room, entry)
		}
	}
	for _, room := range []id.RoomID{hiddenKnock, hiddenUnknown, hiddenSpace, hiddenGrand, id.RoomID("!hleaked:test")} {
		if entry := child(snap, room); entry != nil {
			t.Fatalf("hidden hierarchy room %s listed: %+v", room, entry)
		}
	}
}

func TestHierarchyCyclesDoNotDuplicateAncestors(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	hs := testsupport.NewFakeHomeserver(t)
	subA := id.RoomID("!hcyclea:test")
	subB := id.RoomID("!hcycleb:test")
	hs.SetHierarchy(fx.root,
		testsupport.FakeHierarchyRoom{RoomID: fx.root, Name: "Self", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
		testsupport.FakeHierarchyRoom{RoomID: subA, Name: "Cycle A", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
	)
	hs.SetHierarchy(subA,
		testsupport.FakeHierarchyRoom{RoomID: subB, Name: "Cycle B", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
	)
	hs.SetHierarchy(subB,
		testsupport.FakeHierarchyRoom{RoomID: subA, Name: "Cycle A", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
		testsupport.FakeHierarchyRoom{RoomID: fx.root, Name: "Root", JoinRule: event.JoinRulePublic, RoomType: "m.space"},
	)
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)
	snap := buildSnapshot(t, fx.f)
	var root *publicsite.Entry
	for _, community := range snap.Communities {
		if community.RoomID == fx.root {
			root = community
		}
	}
	if root == nil {
		t.Fatal("root community missing")
	}
	if root.Children[0].RoomID == fx.root {
		t.Fatal("root was listed as its own child")
	}
	seen := map[id.RoomID]int{}
	var walk func(*publicsite.Entry)
	walk = func(entry *publicsite.Entry) {
		if entry == nil {
			return
		}
		seen[entry.RoomID]++
		for _, child := range entry.Children {
			walk(child)
		}
	}
	walk(root)
	for _, roomID := range []id.RoomID{fx.root, subA, subB} {
		if seen[roomID] != 1 {
			t.Fatalf("room %s appeared %d times in tree", roomID, seen[roomID])
		}
	}
}

func TestHierarchyDepthHonorsConfiguredLimit(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	settings := pb.DefaultSettings(fx.fx.Cfg)
	settings.DirectoryEnabled = true
	settings.SpaceMaxDepth = 1
	if err := pb.SaveSettings(fx.fx.App, fx.fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	hs := testsupport.NewFakeHomeserver(t)
	sub := id.RoomID("!hdepthsub:test")
	grand := id.RoomID("!hdepthgrand:test")
	hs.SetHierarchy(fx.root, testsupport.FakeHierarchyRoom{RoomID: sub, Name: "Sub", JoinRule: event.JoinRulePublic, RoomType: "m.space"})
	hs.SetHierarchy(sub, testsupport.FakeHierarchyRoom{RoomID: grand, Name: "Grand", JoinRule: event.JoinRulePublic})
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)
	snap := buildSnapshot(t, fx.f)
	if entry := child(snap, sub); entry == nil {
		t.Fatal("direct hierarchy sub-Space missing")
	}
	if entry := child(snap, grand); entry != nil {
		t.Fatalf("grandchild exceeded configured Space depth: %+v", entry)
	}
}

func TestHierarchyRoomsWithProtectedMemberAreHidden(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	hs := testsupport.NewFakeHomeserver(t)
	public := id.RoomID("!hpublic:test")
	protected := id.RoomID("!hprotected:test")
	hs.SetHierarchy(fx.root,
		testsupport.FakeHierarchyRoom{RoomID: public, Name: "Public room", JoinRule: event.JoinRulePublic},
		testsupport.FakeHierarchyRoom{RoomID: protected, Name: "Protected room", JoinRule: event.JoinRulePublic},
	)
	hs.SetMemberState(protected, "@conduit:test", event.MembershipJoin)
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)
	snap := buildSnapshot(t, fx.f)
	if entry := child(snap, public); entry == nil {
		t.Fatal("ordinary public hierarchy room missing")
	}
	if entry := child(snap, protected); entry != nil {
		t.Fatalf("protected hierarchy room was listed: %+v", entry)
	}
}

func TestTombstonedTopLevelSpaceIsHidden(t *testing.T) {
	fx := newFixture(t, true)
	oldSpace := id.RoomID("!oldspace:test")
	testsupport.Room(t, fx.fx.Bot, oldSpace, "Old Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	if err := fx.f.host.SetEnabled(spaces.KindSpace, oldSpace, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	testsupport.State(t, fx.fx.Bot, oldSpace, event.StateTombstone, "", map[string]any{
		"body": "moved", "replacement_room": string(fx.root),
	})
	snap := buildSnapshot(t, fx.f)
	for _, community := range snap.Communities {
		if community.RoomID == oldSpace {
			t.Fatalf("tombstoned Space listed as community: %+v", community)
		}
	}
}

func TestMetadataRefreshUpdatesRulesAndStaleRoomsStayHidden(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	channel := id.RoomID("!channel:test")
	testsupport.Room(t, fx.fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.JoinRule(t, fx.fx.Bot, channel, event.JoinRuleRestricted, fx.root)
	testsupport.Child(t, fx.fx.Bot, fx.root, channel, true)

	rec, err := fx.fx.App.FindFirstRecordByFilter(pb.CollectionRooms,
		pb.Eq(pb.FieldRoomID, "id"), map[string]any{"id": string(channel)})
	if err != nil {
		t.Fatal(err)
	}
	var rules matrix.JoinRules
	recordutil.DecodeJSON(rec, pb.FieldJoinRules, &rules)
	if rules.Rule != event.JoinRuleRestricted || len(rules.Allows) != 1 || rules.Allows[0] != fx.root {
		t.Fatalf("persisted join rules = %+v", rules)
	}

	failing := id.RoomID("!failing:test")
	testsupport.Room(t, fx.fx.Bot, failing, "Failing", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, failing, true)

	hs := testsupport.NewFakeHomeserver(t)
	hs.SetRoomState(channel, testsupport.FakeStateEvent{
		Type: event.StateJoinRules.Type, StateKey: "", Sender: fx.owner,
		Content: map[string]any{"join_rule": string(event.JoinRuleInvite)},
	})
	hs.SetStateStatus(failing, 500)
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)

	if err := fx.fx.Bot.RefreshRoomMetadata(context.Background(), channel); err != nil {
		t.Fatal(err)
	}
	if err := fx.fx.Bot.RefreshRoomMetadata(context.Background(), failing); err == nil {
		t.Fatal("metadata refresh succeeded for unavailable room")
	}
	snap := buildSnapshot(t, fx.f)
	if entry := child(snap, channel); entry != nil {
		t.Fatalf("channel stayed listed after rule changed to invite: %+v", entry)
	}
	if entry := child(snap, failing); entry != nil {
		t.Fatalf("channel with failed metadata refresh was trusted: %+v", entry)
	}

	rec, err = fx.fx.App.FindFirstRecordByFilter(pb.CollectionRooms,
		pb.Eq(pb.FieldRoomID, "id"), map[string]any{"id": string(channel)})
	if err != nil {
		t.Fatal(err)
	}
	rules = matrix.JoinRules{}
	recordutil.DecodeJSON(rec, pb.FieldJoinRules, &rules)
	if rules.Rule != event.JoinRuleInvite || len(rules.Allows) != 0 {
		t.Fatalf("refreshed join rules = %+v", rules)
	}

	// A later successful metadata refresh clears the fail-closed state.
	hs.SetStateStatus(failing, 0)
	hs.SetRoomState(failing, testsupport.FakeStateEvent{
		Type: event.StateJoinRules.Type, StateKey: "", Sender: fx.owner,
		Content: map[string]any{"join_rule": string(event.JoinRulePublic)},
	})
	if err := fx.fx.Bot.RefreshRoomMetadata(context.Background(), failing); err != nil {
		t.Fatal(err)
	}
	if entry := child(buildSnapshot(t, fx.f), failing); entry == nil {
		t.Fatalf("recovered room not listed after metadata refresh: %+v", entry)
	}
}

func TestPublicTopLevelCommunitiesAreAutomaticAndUnlistOverrides(t *testing.T) {
	fx := newFixture(t, true)
	publicSpace := id.RoomID("!publicspace:test")
	privateSpace := id.RoomID("!privatespace:test")
	testsupport.Room(t, fx.fx.Bot, publicSpace, "Public Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, privateSpace, "Private Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})

	contains := func(snap *publicsite.Snapshot, id id.RoomID) bool {
		for _, space := range snap.Communities {
			if space.RoomID == id {
				return true
			}
		}
		return false
	}
	snap := buildSnapshot(t, fx.f)
	if !contains(snap, publicSpace) {
		t.Fatal("public top-level Space was not listed automatically")
	}
	if contains(snap, privateSpace) {
		t.Fatal("private top-level Space was listed without an owner decision")
	}
	if !contains(snap, fx.root) {
		t.Fatal("explicitly listed private top-level Space is missing")
	}

	if err := fx.f.host.SetEnabled(spaces.KindSpace, publicSpace, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if contains(buildSnapshot(t, fx.f), publicSpace) {
		t.Fatal("explicit unlist did not hide a public top-level Space")
	}
	if err := fx.f.host.SetEnabled(spaces.KindSpace, publicSpace, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if !contains(buildSnapshot(t, fx.f), publicSpace) {
		t.Fatal("explicit list did not restore a top-level Space")
	}
}

func TestSubSpaceSharesTopLevelRulesAndNeverBecomesCommunity(t *testing.T) {
	fx := newFixture(t, true)
	sub := id.RoomID("!sub:test")
	deep := id.RoomID("!deep:test")
	testsupport.Room(t, fx.fx.Bot, sub, "Sub Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, sub, true)
	testsupport.Room(t, fx.fx.Bot, deep, "Deep Channel", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, sub, deep, true)

	if entry := child(buildSnapshot(t, fx.f), sub); entry != nil {
		t.Fatalf("private sub-Space listed without owner opt-in: %+v", entry)
	}
	if err := fx.f.host.SetEnabled(spaces.KindSpace, sub, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if err := fx.f.host.SetEnabled(spaces.KindRoom, deep, true, map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap := buildSnapshot(t, fx.f)
	if len(snap.Communities) != 1 || snap.Communities[0].RoomID != fx.root {
		t.Fatalf("sub-Space became a top-level community: %+v", snap.Communities)
	}
	subEntry := child(snap, sub)
	if subEntry == nil || subEntry.Public {
		t.Fatalf("explicitly listed sub-Space = %+v", subEntry)
	}
	if deepEntry := child(snap, deep); deepEntry == nil || deepEntry.Public {
		t.Fatalf("channel inside listed sub-Space = %+v", deepEntry)
	}
	if err := fx.f.host.SetEnabled(spaces.KindSpace, sub, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if child(buildSnapshot(t, fx.f), deep) != nil {
		t.Fatal("unlisted sub-Space leaked a child channel")
	}
}

func TestSubSpaceCannotFallBackToCommunityWhenParentUnlisted(t *testing.T) {
	fx := newFixture(t, true)
	sub := id.RoomID("!sub:test")
	testsupport.Room(t, fx.fx.Bot, sub, "Sub Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, sub, true)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, fx.root, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap := buildSnapshot(t, fx.f)
	if len(snap.Communities) != 0 {
		t.Fatalf("sub-Space with an unlisted verified parent became a community: %+v", snap.Communities)
	}
}

func seedOpenCallSlot(t *testing.T, bot *matrix.Bot, roomID id.RoomID) {
	t.Helper()
	testsupport.StateFrom(t, bot, roomID, event.Type{Type: "m.rtc.slot"}, "m.call#room", id.UserID("@seed:test"), map[string]any{
		"status":      "open",
		"application": map[string]any{"type": "m.call"},
	})
}

func rtcMemberEvent(roomID id.RoomID, sender id.UserID, memberID, membership string, ts time.Time, duration time.Duration) *event.Event {
	return &event.Event{
		ID:        id.EventID("$rtc-" + memberID + "-" + membership + "-" + ts.Format("150405.000")),
		RoomID:    roomID,
		Sender:    sender,
		Type:      event.Type{Type: "m.rtc.member"},
		Timestamp: ts.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(duration)},
		Content: event.Content{Raw: map[string]any{
			"slot_id":    "m.call#room",
			"sticky_key": memberID,
			"application": map[string]any{
				"type": "m.call",
			},
			"member": map[string]any{"id": memberID, "membership": membership},
		}},
	}
}

func TestCommunityUsesAliasAndCarriesOnlyParticipantDisplayNames(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.State(t, fx.fx.Bot, fx.root, event.StateCanonicalAlias, "", map[string]any{
		"alias":       "#Kandru:test",
		"alt_aliases": []string{"#second:test"},
	})
	privateChannel := fx.private
	if err := fx.f.host.SetEnabled(spaces.KindRoom, privateChannel, true,
		map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	charlie := id.UserID("@charlie:test")
	for user, name := range map[id.UserID]string{alice: "Alice", bob: "Bob", charlie: "Charlie"} {
		testsupport.State(t, fx.fx.Bot, privateChannel, event.StateMember, string(user), map[string]any{
			"membership": "join", "displayname": name,
		})
	}
	seedOpenCallSlot(t, fx.fx.Bot, privateChannel)
	seedOpenCallSlot(t, fx.fx.Bot, fx.pub)
	now := time.Now().Truncate(time.Millisecond)
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(privateChannel, alice, "alice-device", "join", now, 10*time.Minute))
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(privateChannel, bob, "bob-device", "join", now, 10*time.Minute+time.Second))
	expired := rtcMemberEvent(privateChannel, charlie, "charlie-device", "join", now.Add(-2*time.Minute), time.Minute)
	fx.fx.Bot.RecordEvent(context.Background(), expired)
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(fx.pub, alice, "alice-pub", "join", now, 10*time.Minute))
	if got := len(fx.fx.Bot.ActiveCallMembers(privateChannel, time.Now())); got != 2 {
		t.Fatalf("seeded active call members = %d, want 2", got)
	}
	snap := buildSnapshot(t, fx.f)
	root := snap.Communities[0]
	if root.Slug != "kandru" {
		t.Fatalf("canonical slug = %q, want kandru", root.Slug)
	}
	entry := child(snap, privateChannel)
	if entry == nil || entry.Public || len(entry.Participants) != 2 {
		t.Fatalf("manually listed channel presence = %+v", entry)
	}
	if len(entry.Participants) != 2 || entry.Participants[0].Name != "Alice" || entry.Participants[1].Name != "Bob" {
		t.Fatalf("participant display names = %+v", entry.Participants)
	}
	if !entry.Participants[0].JoinedAt.Equal(now) || !entry.Participants[1].JoinedAt.Equal(now) {
		t.Fatalf("participant join times = %+v, want %v", entry.Participants, now)
	}
	if root.ActivePeople != 2 {
		t.Fatalf("community active people = %d, want 2", root.ActivePeople)
	}
	wantExpiry := now.Add(10 * time.Minute)
	if snap.NextExpiry.IsZero() || !snap.NextExpiry.Equal(wantExpiry) {
		t.Fatalf("next expiry = %v, want %v", snap.NextExpiry, wantExpiry)
	}
}

func TestCommunityPresenceSupportsCurrentMatrixRTCFormats(t *testing.T) {
	fx := newFixture(t, true)
	if err := fx.f.host.SetEnabled(spaces.KindRoom, fx.private, true,
		map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	alice := id.UserID("@alice:test")
	bob := id.UserID("@bob:test")
	charlie := id.UserID("@charlie:test")
	for user, name := range map[id.UserID]string{alice: "Alice", bob: "Bob", charlie: "Charlie"} {
		testsupport.State(t, fx.fx.Bot, fx.private, event.StateMember, string(user), map[string]any{
			"membership": "join", "displayname": name,
		})
	}
	seedOpenCallSlot(t, fx.fx.Bot, fx.private)
	now := time.Now().Truncate(time.Millisecond)
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(fx.private, alice, "alice-device", "join", now, 5*time.Minute))
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(fx.private, bob, "bob-device", "join", now, 10*time.Minute))
	fx.fx.Bot.RecordEvent(context.Background(), rtcMemberEvent(fx.private, charlie, "charlie-device", "join", now, 15*time.Minute))

	snap := buildSnapshot(t, fx.f)
	entry := child(snap, fx.private)
	if entry == nil || len(entry.Participants) != 3 {
		t.Fatalf("current format participants = %+v", entry)
	}
	for i, name := range []string{"Alice", "Bob", "Charlie"} {
		if entry.Participants[i].Name != name {
			t.Fatalf("participants = %+v, want %s at %d", entry.Participants, name, i)
		}
	}
	if snap.Communities[0].ActivePeople != 3 {
		t.Fatalf("active people = %d, want 3", snap.Communities[0].ActivePeople)
	}
	wantExpiry := now.Add(5 * time.Minute)
	if diff := snap.NextExpiry.Sub(wantExpiry); diff < -time.Second || diff > time.Second {
		t.Fatalf("next expiry = %v, want %v", snap.NextExpiry, wantExpiry)
	}

	leave := rtcMemberEvent(fx.private, charlie, "charlie-device", "leave", now.Add(time.Second), 15*time.Minute)
	leave.Content.Raw["application"] = nil
	delete(leave.Content.Raw, "application")
	fx.fx.Bot.RecordEvent(context.Background(), leave)
	entry = child(buildSnapshot(t, fx.f), fx.private)
	if entry == nil || len(entry.Participants) != 2 {
		t.Fatalf("participants after sticky leave = %+v", entry)
	}
}

func TestCommunityPresenceSupportsElementCallTuwunelShape(t *testing.T) {
	fx := newFixture(t, true)
	if err := fx.f.host.SetEnabled(spaces.KindRoom, fx.private, true,
		map[string]any{"space_id": string(fx.root)}, fx.owner); err != nil {
		t.Fatal(err)
	}
	alice := id.UserID("@alice:test")
	testsupport.State(t, fx.fx.Bot, fx.private, event.StateMember, string(alice), map[string]any{
		"membership": "join", "displayname": "Alice",
	})
	testsupport.StateFrom(t, fx.fx.Bot, fx.private, event.Type{Type: "org.matrix.msc4143.rtc.slot"}, "m.call#ROOM",
		id.UserID("@seed:test"), map[string]any{
			"status":      "open",
			"application": map[string]any{"type": "m.call"},
		})
	now := time.Now().Truncate(time.Millisecond)
	fx.fx.Bot.RecordEvent(context.Background(), &event.Event{
		ID: "$rtc-element", RoomID: fx.private, Sender: alice,
		Type:      event.Type{Type: "m.rtc.member"},
		Timestamp: now.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(10 * time.Minute)},
		Content: event.Content{Raw: map[string]any{
			"slot_id": "m.call#ROOM",
			"member": map[string]any{
				"user_id": string(alice), "device_id": "DEVICE", "id": "alice-member", "membership": "join",
			},
			"msc4354_sticky_key": "alice-member",
			"application":        map[string]any{"type": "m.call", "intent": "m.audio"},
			"transports": map[string]any{
				"published":     []any{map[string]any{"type": "m.livekit", "url": "wss://rtc.example.test"}},
				"can_subscribe": []any{"m.livekit"},
			},
		}},
	})
	entry := child(buildSnapshot(t, fx.f), fx.private)
	if entry == nil || len(entry.Participants) != 1 || entry.Participants[0].Name != "Alice" {
		t.Fatalf("Element Call presence in public directory = %+v", entry)
	}
	if !entry.Participants[0].JoinedAt.Equal(now) {
		t.Fatalf("Element Call participant join time = %v, want %v", entry.Participants[0].JoinedAt, now)
	}
}

func TestListAndUnlistCommandsDriveTheTriState(t *testing.T) {
	fx := newFixture(t, true)
	publicSpace := id.RoomID("!publicspace:test")
	testsupport.Room(t, fx.fx.Bot, publicSpace, "Public Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	spaceCtx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: publicSpace},
	}
	if _, err := fx.f.cmdList(context.Background(), spaceCtx); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.f.cmdUnlist(context.Background(), spaceCtx); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, root := range buildSnapshot(t, fx.f).Communities {
		if root.RoomID == publicSpace {
			found = true
		}
	}
	if found {
		t.Fatal("unlist command did not hide a public Space")
	}

	roomCtx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindRoom, ID: fx.private},
	}
	if _, err := fx.f.cmdList(context.Background(), roomCtx); err != nil {
		t.Fatal(err)
	}
	if entry := child(buildSnapshot(t, fx.f), fx.private); entry == nil || entry.Public {
		t.Fatalf("list command did not expose private channel: %+v", entry)
	}
	if _, err := fx.f.cmdUnlist(context.Background(), roomCtx); err != nil {
		t.Fatal(err)
	}
	if entry := child(buildSnapshot(t, fx.f), fx.private); entry != nil {
		t.Fatalf("unlist command left private channel visible: %+v", entry)
	}
}

func TestDirectoryMessagesUseNamesWithoutRoomIDs(t *testing.T) {
	fx := newFixture(t, true)
	publicSpace := id.RoomID("!publicspace:test")
	testsupport.Room(t, fx.fx.Bot, publicSpace, "Public Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	spaceCtx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: publicSpace},
	}
	resp, err := fx.f.cmdList(context.Background(), spaceCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Space Public Space") || strings.Contains(resp.Text, string(publicSpace)) {
		t.Fatalf("list response = %q", resp.Text)
	}
	resp, err = fx.f.cmdUnlist(context.Background(), spaceCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Public Space is hidden") || strings.Contains(resp.Text, string(publicSpace)) {
		t.Fatalf("unlist response = %q", resp.Text)
	}
	resp, err = fx.f.cmdStatus(context.Background(), spaceCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Space: Public Space (top-level community)") || strings.Contains(resp.Text, string(publicSpace)) {
		t.Fatalf("status response = %q", resp.Text)
	}

	roomCtx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindRoom, ID: fx.private},
	}
	resp, err = fx.f.cmdList(context.Background(), roomCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Channel Private is allowed in the public directory for community Space") ||
		strings.Contains(resp.Text, string(fx.private)) || strings.Contains(resp.Text, string(fx.root)) {
		t.Fatalf("channel list response = %q", resp.Text)
	}
	resp, err = fx.f.cmdUnlist(context.Background(), roomCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Private is hidden") || strings.Contains(resp.Text, string(fx.private)) {
		t.Fatalf("channel unlist response = %q", resp.Text)
	}
	resp, err = fx.f.cmdStatus(context.Background(), roomCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "Room: Private") || strings.Contains(resp.Text, string(fx.private)) {
		t.Fatalf("room status response = %q", resp.Text)
	}
}

func TestOneSidedParentKeepsSubSpaceInsideTopLevelCommunity(t *testing.T) {
	fx := newFixture(t, true)
	childSpace := id.RoomID("!counter-strike:test")
	testsupport.Room(t, fx.fx.Bot, childSpace, "Counter-Strike", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	// Normal Matrix sub-Spaces often only carry the parent's m.space.child.
	testsupport.Child(t, fx.fx.Bot, fx.root, childSpace, false)

	snap := buildSnapshot(t, fx.f)
	if len(snap.Communities) != 1 || snap.Communities[0].RoomID != fx.root {
		t.Fatalf("top-level communities = %+v, want only %s", snap.Communities, fx.root)
	}
	entry := child(snap, childSpace)
	if entry == nil || !entry.Public {
		t.Fatalf("one-sided sub-Space missing from parent community: %+v", entry)
	}
}

func TestChildOnlyParentDeclarationNeverPromotesOrDisplaysSpace(t *testing.T) {
	fx := newFixture(t, true)
	childSpace := id.RoomID("!child-parent-only:test")
	testsupport.Room(t, fx.fx.Bot, childSpace, "Declared Child", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.State(t, fx.fx.Bot, childSpace, event.StateSpaceParent, string(fx.root), map[string]any{"via": []string{"test"}})

	snap := buildSnapshot(t, fx.f)
	if len(snap.Communities) != 1 || snap.Communities[0].RoomID != fx.root {
		t.Fatalf("top-level communities = %+v, want only %s", snap.Communities, fx.root)
	}
	if entry := child(snap, childSpace); entry != nil {
		t.Fatalf("child without parent m.space.child was displayed: %+v", entry)
	}
}

func TestUnlistedOneSidedParentHidesSubSpace(t *testing.T) {
	fx := newFixture(t, true)
	childSpace := id.RoomID("!hidden-child:test")
	testsupport.Room(t, fx.fx.Bot, childSpace, "Hidden Child", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, childSpace, false)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, fx.root, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	if snap := buildSnapshot(t, fx.f); len(snap.Communities) != 0 {
		t.Fatalf("sub-Space was promoted after its parent was unlisted: %+v", snap.Communities)
	}
}

func TestChannelListingFindsCommunityThroughOneSidedParent(t *testing.T) {
	fx := newFixture(t, true)
	childSpace := id.RoomID("!counter-parent:test")
	channel := id.RoomID("!counter-channel:test")
	testsupport.Room(t, fx.fx.Bot, childSpace, "Counter-Strike", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, channel, "Matchmaking", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, childSpace, false)
	testsupport.Child(t, fx.fx.Bot, childSpace, channel, true)

	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindRoom, ID: channel},
	}
	if _, err := fx.f.cmdList(context.Background(), ctx); err != nil {
		t.Fatalf("list channel through one-sided parent: %v", err)
	}
	st, ok, err := fx.f.host.Setting(spaces.KindRoom, channel)
	if err != nil || !ok {
		t.Fatalf("channel setting = %+v, %v, %v", st, ok, err)
	}
	var cfg struct {
		SpaceID string `json:"space_id"`
	}
	if err := st.DecodeConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.SpaceID != string(fx.root) {
		t.Fatalf("channel listing scope = %q, want %s", cfg.SpaceID, fx.root)
	}
	if entry := child(buildSnapshot(t, fx.f), channel); entry == nil || entry.Public {
		t.Fatalf("listed private channel through one-sided parent = %+v", entry)
	}

	statusCtx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: childSpace},
	}
	resp, err := fx.f.cmdStatus(context.Background(), statusCtx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.Text, "nested sub-Space") {
		t.Fatalf("sub-Space status = %q", resp.Text)
	}
}

func TestStandalonePublicRoomsAreListedIndependently(t *testing.T) {
	fx := newFixture(t, true)
	standalone := id.RoomID("!lobby:test")
	private := id.RoomID("!private-room:test")
	testsupport.Room(t, fx.fx.Bot, standalone, "Lobby", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, private, "Private room", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	snap, err := fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rooms) != 1 || snap.Rooms[0].RoomID != standalone || !snap.Rooms[0].Public {
		t.Fatalf("standalone public rooms = %+v", snap.Rooms)
	}
	if err := fx.f.host.SetEnabled(feature.KindSpace, fx.root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	// Explicitly list the standalone private room; its config has no community.
	resp, err := fx.f.cmdList(context.Background(), &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: feature.KindRoom, ID: private},
	})
	if err != nil || !strings.Contains(resp.Text, "standalone") {
		t.Fatalf("standalone list failed: resp=%q err=%v", resp.Text, err)
	}
	snap, err = fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, room := range snap.Rooms {
		if room.RoomID == private {
			found = true
		}
	}
	if !found {
		t.Fatalf("explicit standalone room missing: %+v", snap.Rooms)
	}
	// Public standalone rooms can be unlisted as well.
	if err := fx.f.host.SetEnabled(feature.KindRoom, standalone, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, err = fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range snap.Rooms {
		if room.RoomID == standalone {
			t.Fatal("unlisted standalone public room was still published")
		}
	}
}

func TestStandaloneRoomRulesExcludeSpacesDMsAndHiddenParents(t *testing.T) {
	fx := newFixture(t, true)
	// A room inside an unlisted Space must never be promoted to /rooms.
	hiddenSpace := id.RoomID("!hidden-space:test")
	nested := id.RoomID("!nested:test")
	testsupport.Room(t, fx.fx.Bot, hiddenSpace, "Hidden Space", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, nested, "Nested", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, hiddenSpace, nested, true)
	if _, err := fx.f.cmdUnlist(context.Background(), &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: feature.KindSpace, ID: hiddenSpace},
	}); err != nil {
		t.Fatal(err)
	}
	// DMs are never public directory entries, even if their join rule is public.
	dm := id.RoomID("!dm:test")
	testsupport.Room(t, fx.fx.Bot, dm, "DM", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	fx.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) {
		info.Type = pb.RoomTypeDM
		info.IsDirect = true
	})
	// A tombstoned/replaced room must not be presented as a live standalone room.
	replaced := id.RoomID("!replaced:test")
	testsupport.Room(t, fx.fx.Bot, replaced, "Old room", "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	fx.fx.Bot.UpdateRoomMeta(replaced, func(info *matrix.RoomInfo) {
		info.UpgradedTo = id.RoomID("!new-room:test")
	})

	snap, err := fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range snap.Rooms {
		switch entry.RoomID {
		case nested:
			t.Fatal("room inside an unlisted Space was promoted to standalone rooms")
		case dm:
			t.Fatal("DM was published as a standalone room")
		case replaced:
			t.Fatal("replaced room was published as a standalone room")
		}
	}
}

func TestCommunityChildOrderMatchesMatrixClient(t *testing.T) {
	fx := newFixture(t, true)
	createChild := func(roomID id.RoomID, name string, order string) {
		testsupport.Room(t, fx.fx.Bot, roomID, name, "room", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
		testsupport.Child(t, fx.fx.Bot, fx.root, roomID, true)
		content := map[string]any{"via": []string{"test"}}
		if order != "" {
			content["order"] = order
		}
		testsupport.State(t, fx.fx.Bot, fx.root, event.StateSpaceChild, string(roomID), content)
	}
	// Names are intentionally opposite to the order strings so a name sort
	// would fail this test.
	createChild("!alpha:test", "Alpha", "02")
	createChild("!zulu:test", "Zulu", "01")
	createChild("!middle:test", "Middle", "")
	sub := id.RoomID("!sub:test")
	testsupport.Room(t, fx.fx.Bot, sub, "Sub", "space", event.JoinRulePublic, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, sub, true)
	testsupport.State(t, fx.fx.Bot, fx.root, event.StateSpaceChild, string(sub), map[string]any{
		"via": []string{"test"}, "order": "00",
	})

	snap := buildSnapshot(t, fx.f)
	var root *publicsite.Entry
	for _, community := range snap.Communities {
		if community.RoomID == fx.root {
			root = community
			break
		}
	}
	if root == nil {
		t.Fatal("listed community missing")
	}
	// Existing public fixture channel has no order and sorts after ordered
	// children by name.
	want := []string{"Sub", "Zulu", "Alpha", "Middle", "Public"}
	if len(root.Children) < len(want) {
		t.Fatalf("children = %+v", root.Children)
	}
	for i, name := range want {
		if root.Children[i].Name != name {
			t.Fatalf("child %d = %q, want %q (all=%+v)", i, root.Children[i].Name, name, root.Children)
		}
	}
}

func TestHierarchyChildOrderMatchesMatrixClient(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.JoinRule(t, fx.fx.Bot, fx.root, event.JoinRulePublic)
	hs := testsupport.NewFakeHomeserver(t)
	hs.SetHierarchy(fx.root,
		testsupport.FakeHierarchyRoom{RoomID: "!h2:test", Name: "Alpha", JoinRule: event.JoinRulePublic, Order: "02"},
		testsupport.FakeHierarchyRoom{RoomID: "!h1:test", Name: "Zulu", JoinRule: event.JoinRulePublic, Order: "01"},
		testsupport.FakeHierarchyRoom{RoomID: "!h3:test", Name: "Middle", JoinRule: event.JoinRulePublic},
	)
	testsupport.AttachFakeClient(t, fx.fx.Bot, hs.Server.URL)
	snap := buildSnapshot(t, fx.f)
	var root *publicsite.Entry
	for _, community := range snap.Communities {
		if community.RoomID == fx.root {
			root = community
			break
		}
	}
	if root == nil {
		t.Fatal("root community missing")
	}
	// Existing fixture channel "Public" has no order and follows the ordered
	// hierarchy children; "Middle" also has no order and sorts before "Public".
	want := []string{"Zulu", "Alpha", "Middle", "Public"}
	if len(root.Children) != len(want) {
		t.Fatalf("children = %+v", root.Children)
	}
	for i, name := range want {
		if root.Children[i].Name != name {
			t.Fatalf("child %d = %q, want %q (all=%+v)", i, root.Children[i].Name, name, root.Children)
		}
	}
	if root.Children[0].Order != "01" || root.Children[1].Order != "02" {
		t.Fatalf("hierarchy orders = %q, %q", root.Children[0].Order, root.Children[1].Order)
	}
}
