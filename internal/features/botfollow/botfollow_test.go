// SPDX-License-Identifier: GPL-3.0-or-later

package botfollow

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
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
	if _, ok, _ := fx.f.host.Store().Get(Key, spaces.KindSpace, root); ok {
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
	st, ok, _ := fx.f.host.Store().Get(Key, spaces.KindSpace, root)
	if !ok || !st.Enabled {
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
	if err := fx.f.host.Store().Set(Key, spaces.KindSpace, root, true, nil, fx.owner); err != nil {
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
	_ = fx.f.host.Store().Set(Key, spaces.KindSpace, root, true, nil, fx.owner)
	fx.f.reconcile(context.Background())
	rec, err := fx.fx.App.FindFirstRecordByFilter(pb.CollectionBotFollow, "space_id = {:s} && room_id = {:r}", map[string]any{"s": string(root), "r": string(private)})
	if err != nil {
		t.Fatalf("record missing: %v", err)
	}
	if rec.GetString(pb.FieldFollowStatus) != pb.FollowNeedsInvite {
		t.Fatalf("status = %q", rec.GetString(pb.FieldFollowStatus))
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
