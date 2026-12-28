// SPDX-License-Identifier: GPL-3.0-or-later

package memberfollow

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx      *testsupport.Fixture
	hs      *testsupport.FakeHomeserver
	f       *Feature
	owner   id.UserID
	alice   id.UserID
	root    id.RoomID
	channel id.RoomID
}

func newFixture(t *testing.T, forced bool) *fixture {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = forced
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	reg := feature.NewRegistry()
	f := New()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), events.New(log, 16), feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	ff := &fixture{fx: fx, hs: hs, f: f, owner: id.UserID("@owner:test"), alice: id.UserID("@alice:test"),
		root: id.RoomID("!space:test"), channel: id.RoomID("!channel:test")}
	testsupport.Room(t, fx.Bot, ff.root, "Space", "space", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100, ff.alice: 0})
	testsupport.Room(t, fx.Bot, ff.channel, "Channel", "room", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Child(t, fx.Bot, ff.root, ff.channel, true)
	if err := f.host.Store().Set(Key, spaces.KindSpace, ff.root, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	f.log = log
	return ff
}

func TestInviteFallbackIsReportedAndExecuted(t *testing.T) {
	fx := newFixture(t, false)
	ctx := &feature.CommandContext{Feature: Key, Actor: fx.owner, Role: access.Owner, Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root}}
	resp, err := fx.f.cmdEnable(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Invite-only mode") {
		t.Fatalf("enable response = %q", resp.Text)
	}
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := fx.fx.App.FindFirstRecordByFilter(pb.CollectionMemberJobs, "room_id = {:r} && user_id = {:u}", map[string]any{"r": string(fx.channel), "u": string(fx.alice)})
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString(pb.FieldJobMode) != "invite" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString(pb.FieldJobMode), job.GetString(pb.FieldLastError))
	}
	if fx.hs.Invites(fx.channel) == 0 {
		t.Fatal("invite fallback did not invite user")
	}
	if fx.hs.AdminJoins() != 0 {
		t.Fatal("invite fallback used admin join")
	}
}

func TestTuwunelForcedJoinMode(t *testing.T) {
	fx := newFixture(t, true)
	ctx := &feature.CommandContext{Feature: Key, Actor: fx.owner, Role: access.Owner, Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root}}
	resp, err := fx.f.cmdEnable(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Forced join mode") {
		t.Fatalf("enable response = %q", resp.Text)
	}
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := fx.fx.App.FindFirstRecordByFilter(pb.CollectionMemberJobs, "room_id = {:r} && user_id = {:u}", map[string]any{"r": string(fx.channel), "u": string(fx.alice)})
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString(pb.FieldJobMode) != "forced" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString(pb.FieldJobMode), job.GetString(pb.FieldLastError))
	}
	if fx.hs.AdminJoins() == 0 {
		t.Fatal("forced mode did not call admin join")
	}
	if fx.hs.Invites(fx.channel) != 0 {
		t.Fatal("forced mode used invite fallback")
	}
}

func TestExplicitDepartureIsRespected(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.Member(t, fx.fx.Bot, fx.channel, fx.alice, "leave")
	fx.f.reconcile(context.Background())
	_, err := fx.fx.App.FindFirstRecordByFilter(pb.CollectionMemberJobs, "room_id = {:r} && user_id = {:u}", map[string]any{"r": string(fx.channel), "u": string(fx.alice)})
	if err == nil {
		t.Fatal("job was created for a user who explicitly left the target channel")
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

func TestSubSpaceMembersAreEligibleForParentSpace(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	reg := feature.NewRegistry()
	f := New()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, spaces.New(fx.Bot, log), forcedjoin.New(fx.Bot), events.New(log, 16), feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	owner := id.UserID("@owner:test")
	alice := id.UserID("@alice:test")
	root := id.RoomID("!space:test")
	sub := id.RoomID("!sub:test")
	channel := id.RoomID("!channel:test")
	// Alice joins only the sub-Space, not the parent Space.
	testsupport.Room(t, fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100, alice: 0})
	testsupport.Room(t, fx.Bot, channel, "Sibling channel", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, sub, true)
	testsupport.Child(t, fx.Bot, root, channel, true)
	if err := f.host.Store().Set(Key, spaces.KindSpace, root, true, nil, owner); err != nil {
		t.Fatal(err)
	}
	f.reconcile(context.Background())
	f.processJobs(context.Background())
	job, err := fx.App.FindFirstRecordByFilter(pb.CollectionMemberJobs,
		"room_id = {:r} && user_id = {:u}",
		map[string]any{"r": string(channel), "u": string(alice)})
	if err != nil {
		t.Fatalf("sub-Space-only member did not receive a sibling channel job: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString(pb.FieldJobMode) != "invite" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString(pb.FieldJobMode), job.GetString(pb.FieldLastError))
	}
}

func TestMemberFollowTestCommandForceJoinsSpecifiedUser(t *testing.T) {
	fx := newFixture(t, true)
	user := id.UserID("@testuser:test")
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Args:   []string{string(user)},
	}
	resp, err := fx.f.cmdTest(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Force-joined: 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 1 {
		t.Fatalf("admin joins = %d, want 1", fx.hs.AdminJoins())
	}
}

func TestMemberFollowTestCommandRespectsBansAndAvailability(t *testing.T) {
	fx := newFixture(t, false)
	user := id.UserID("@testuser:test")
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Args:   []string{string(user)},
	}
	if _, err := fx.f.cmdTest(context.Background(), ctx); err == nil {
		t.Fatal("test command succeeded without forced-join capability")
	}

	forced := newFixture(t, true)
	testsupport.Member(t, forced.fx.Bot, forced.channel, user, "ban")
	ctx.Target = feature.Target{Kind: spaces.KindSpace, ID: forced.root}
	ctx.Args = []string{string(user)}
	resp, err := forced.f.cmdTest(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Skipped (banned/left): 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	if forced.hs.AdminJoins() != 0 {
		t.Fatal("banned user was force-joined")
	}
}
