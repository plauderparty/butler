// SPDX-License-Identifier: GPL-3.0-or-later

package spaces_test

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestChannelAuthorityComesFromVerifiedSpace(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	channel := id.RoomID("!channel:test")
	owner := id.UserID("@owner:test")
	channelAdmin := id.UserID("@channeladmin:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100, channelAdmin: 50})
	testsupport.Room(t, fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, channelAdmin, map[id.UserID]int{channelAdmin: 100})
	testsupport.Member(t, fx.Bot, channel, owner, "join")
	testsupport.Child(t, fx.Bot, root, channel, true)

	svc := spaces.New(fx.Bot, zerolog.Nop())
	target := spaces.Target{Kind: spaces.KindRoom, ID: channel}
	if got := svc.Role(target, owner); got != access.Owner {
		t.Fatalf("space owner role = %s, want owner", got)
	}
	if got := svc.Role(target, channelAdmin); got == access.Owner {
		t.Fatalf("channel-level owner must not own a Space-governed channel, got %s", got)
	}
}

func TestUnverifiedParentFailsClosed(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	channel := id.RoomID("!channel:test")
	owner := id.UserID("@owner:test")
	channelAdmin := id.UserID("@channeladmin:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, channelAdmin, map[id.UserID]int{channelAdmin: 100})
	testsupport.Child(t, fx.Bot, root, channel, false) // no reciprocal m.space.parent

	svc := spaces.New(fx.Bot, zerolog.Nop())
	target := spaces.Target{Kind: spaces.KindRoom, ID: channel}
	if got := svc.Role(target, owner); got == access.Owner {
		t.Fatalf("unverified parent granted owner authority: %s", got)
	}
	if got := svc.Role(target, channelAdmin); got == access.Owner {
		t.Fatalf("channel power level bypassed declared parent: %s", got)
	}
}

func TestCanonicalParentWithoutViaIsReciprocal(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!child:test")
	owner := id.UserID("@owner:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, child, "Child", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, child, false)
	testsupport.State(t, fx.Bot, child, event.StateSpaceParent, string(root), map[string]any{"canonical": true})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	ref, ok := svc.Child(root, child)
	if !ok || !ref.Reciprocal {
		t.Fatalf("canonical parent without via was not reciprocal: %+v %v", ref, ok)
	}
	if got := svc.Role(spaces.Target{Kind: spaces.KindRoom, ID: child}, owner); got != access.Owner {
		t.Fatalf("verified parent role = %s, want owner", got)
	}
}

func TestChildViaIgnoresEmptyServersAndFallsBack(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!child:remote.test")
	owner := id.UserID("@owner:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.State(t, fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"order": "a", "via": []string{"", "  "}})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	ref, ok := svc.Child(root, child)
	if !ok {
		t.Fatal("child reference missing")
	}
	if len(ref.Via) != 1 || ref.Via[0] != "remote.test" {
		t.Fatalf("child via = %#v, want [remote.test]", ref.Via)
	}
}

func TestChildViaForServerlessRoomDoesNotInventLocalServer(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!serverless-room-id-without-server")
	owner := id.UserID("@owner:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.State(t, fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"order": "a"})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	ref, ok := svc.Child(root, child)
	if !ok {
		t.Fatal("child reference missing")
	}
	if len(ref.Via) != 0 {
		t.Fatalf("child via = %#v, want no invented local server", ref.Via)
	}
}

func TestChildViaCombinesParentAndChildRouting(t *testing.T) {
	fx := testsupport.NewBot(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!child:remote.test")
	owner := id.UserID("@owner:test")

	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, child, "Child", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.State(t, fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{"via": []string{"primary.test"}})
	testsupport.State(t, fx.Bot, child, event.StateSpaceParent, string(root), map[string]any{"via": []string{"secondary.test", "primary.test"}})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	ref, ok := svc.Child(root, child)
	if !ok {
		t.Fatal("child reference missing")
	}
	if len(ref.Via) != 2 || ref.Via[0] != "primary.test" || ref.Via[1] != "secondary.test" {
		t.Fatalf("child via = %#v, want [primary.test secondary.test]", ref.Via)
	}
	if !ref.Reciprocal {
		t.Fatal("combined child link is not reciprocal")
	}
}

func TestTreeTraversesDeclaredSubSpaceWithoutReverseParent(t *testing.T) {
	fx := testsupport.NewBot(t)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	channel := id.RoomID("!channel:test")
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, channel, "Channel", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, sub, false)
	testsupport.Child(t, fx.Bot, sub, channel, true)

	svc := spaces.New(fx.Bot, zerolog.Nop())
	nodes := svc.Tree(t.Context(), spaces.Target{Kind: spaces.KindSpace, ID: root})
	found := map[id.RoomID]bool{}
	for _, node := range nodes {
		found[node.RoomID] = true
	}
	if !found[sub] || !found[channel] {
		t.Fatalf("declared sub-Space subtree missing: %+v", nodes)
	}
}

func TestParentsCombinesChildAndParentLinks(t *testing.T) {
	fx := testsupport.NewBot(t)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!space:test")
	other := id.RoomID("!other:test")
	sub := id.RoomID("!sub:test")
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, other, "Other", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, sub, false)
	testsupport.State(t, fx.Bot, sub, event.StateSpaceParent, string(other), map[string]any{"via": []string{"remote.test"}})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	parents := svc.Parents(sub)
	if len(parents) != 2 {
		t.Fatalf("parents = %+v, want 2", parents)
	}
	if parents[0].RoomID != other || len(parents[0].Via) != 1 || parents[0].Via[0] != "remote.test" || parents[1].RoomID != root {
		t.Fatalf("parents = %+v", parents)
	}
}

func TestProtectedRoomIsExcludedFromSpaceTree(t *testing.T) {
	fx := testsupport.NewBot(t)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!root:test")
	protected := id.RoomID("!protected:test")
	testsupport.Room(t, fx.Bot, root, "Root", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, protected, "Admin Room", "room", event.JoinRuleInvite, owner,
		map[id.UserID]int{owner: 100, "@conduit:test": 100})
	testsupport.Child(t, fx.Bot, root, protected, true)
	svc := spaces.New(fx.Bot, zerolog.Nop())
	children := svc.Children(root)
	if len(children) != 0 {
		t.Fatalf("protected room appeared in children: %+v", children)
	}
	if _, ok := svc.Child(root, protected); ok {
		t.Fatal("protected room resolved as a direct child")
	}
	for _, node := range svc.Tree(context.Background(), spaces.Target{Kind: spaces.KindSpace, ID: root}) {
		if node.RoomID == protected {
			t.Fatal("protected room appeared in Space tree")
		}
	}
}

func TestStandaloneRoomOwnerAndTreeExpansion(t *testing.T) {
	fx := testsupport.NewBot(t)
	standalone := id.RoomID("!standalone:test")
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	channel := id.RoomID("!channel:test")
	owner := id.UserID("@owner:test")

	testsupport.Room(t, fx.Bot, standalone, "Standalone", "room", event.JoinRulePublic, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, channel, "Channel", "room", event.JoinRulePublic, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, sub, true)
	testsupport.Child(t, fx.Bot, sub, channel, true)

	svc := spaces.New(fx.Bot, zerolog.Nop())
	if got := svc.Role(spaces.Target{Kind: spaces.KindRoom, ID: standalone}, owner); got != access.Owner {
		t.Fatalf("standalone owner = %s", got)
	}
	nodes := svc.Tree(t.Context(), spaces.Target{Kind: spaces.KindSpace, ID: root})
	if len(nodes) != 3 {
		t.Fatalf("tree size = %d, want 3", len(nodes))
	}
	foundChannel := false
	for _, n := range nodes {
		if n.RoomID == channel && n.Verified && n.Joined {
			foundChannel = true
		}
	}
	if !foundChannel {
		t.Fatal("verified channel missing from expanded space tree")
	}
}

func TestChildAndTreeExposeSpaceChildOrder(t *testing.T) {
	fx := testsupport.NewBot(t)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!space:test")
	child := id.RoomID("!child:test")
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, child, "Channel", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, child, true)
	testsupport.State(t, fx.Bot, root, event.StateSpaceChild, string(child), map[string]any{
		"via": []string{"test"}, "order": "02",
	})

	svc := spaces.New(fx.Bot, zerolog.Nop())
	ref, ok := svc.Child(root, child)
	if !ok || ref.Order != "02" {
		t.Fatalf("child order = %q, ok=%v, want 02", ref.Order, ok)
	}
	var node spaces.Node
	for _, candidate := range svc.Tree(context.Background(), spaces.Target{Kind: spaces.KindSpace, ID: root}) {
		if candidate.RoomID == child {
			node = candidate
			break
		}
	}
	if node.RoomID != child || node.Order != "02" {
		t.Fatalf("tree node = %+v, want order 02", node)
	}
}
