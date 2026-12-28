// SPDX-License-Identifier: GPL-3.0-or-later

package spaces_test

import (
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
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
