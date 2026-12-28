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
