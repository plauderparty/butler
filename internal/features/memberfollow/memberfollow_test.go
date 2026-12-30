// SPDX-License-Identifier: GPL-3.0-or-later

package memberfollow

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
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
	hs.SetMemberState(ff.root, ff.owner, event.MembershipJoin)
	hs.SetMemberState(ff.root, ff.alice, event.MembershipJoin)
	hs.SetMemberState(ff.channel, ff.owner, event.MembershipJoin)
	if err := f.host.SetEnabled(spaces.KindSpace, ff.root, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	f.log = log
	return ff
}

type testJobRecord struct {
	Status    string
	Mode      string
	LastError string
	Attempts  int
}

func (r *testJobRecord) GetString(field string) string {
	switch field {
	case "status":
		return r.Status
	case "mode":
		return r.Mode
	default:
		return r.LastError
	}
}

func (r *testJobRecord) GetInt(string) int { return r.Attempts }

func findJobRecord(t *testing.T, app core.App, roomID id.RoomID, userID id.UserID) (*testJobRecord, error) {
	t.Helper()
	records, err := app.FindAllRecords(pb.CollectionFrameworkJobs)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		var payload enrollmentJob
		if err := rec.UnmarshalJSONField(pb.FieldJobPayload, &payload); err != nil {
			continue
		}
		if payload.RoomID != string(roomID) {
			continue
		}
		// user IDs are strings; allow a plain string comparison through the payload.
		if payload.UserID != string(userID) {
			continue
		}
		out := &testJobRecord{Status: rec.GetString(pb.FieldStatus), Attempts: rec.GetInt(pb.FieldAttempts), LastError: rec.GetString(pb.FieldLastError)}
		var result enrollmentResult
		if err := rec.UnmarshalJSONField(pb.FieldJobResult, &result); err == nil {
			out.Mode = result.Mode
		}
		return out, nil
	}
	return nil, fmt.Errorf("job not found")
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
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "invite" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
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
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "forced" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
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
	fx.hs.SetMemberState(fx.channel, fx.alice, event.MembershipLeave)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobSkipped {
		t.Fatalf("job status = %q, want skipped", job.GetString(pb.FieldStatus))
	}
	if fx.hs.AdminJoins() != 0 || fx.hs.Invites(fx.channel) != 0 {
		t.Fatal("explicit departure was not respected")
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
	hs.SetMemberState(root, owner, event.MembershipJoin)
	hs.SetMemberState(sub, owner, event.MembershipJoin)
	hs.SetMemberState(sub, alice, event.MembershipJoin)
	hs.SetMemberState(channel, owner, event.MembershipJoin)
	if err := f.host.SetEnabled(spaces.KindSpace, root, true, nil, owner); err != nil {
		t.Fatal(err)
	}
	if cache := f.spaceCache(context.Background(), root); !cache.targets[root] {
		t.Fatal("parent Space was excluded from member-follow targets")
	}
	f.reconcile(context.Background())
	f.processJobs(context.Background())
	rootJob, err := findJobRecord(t, fx.App, root, alice)
	if err != nil {
		t.Fatalf("sub-Space-only member did not receive a parent Space job: %v", err)
	}
	if rootJob.GetString(pb.FieldStatus) != pb.JobDone || rootJob.GetString("mode") != "invite" {
		t.Fatalf("parent job status=%q mode=%q err=%q", rootJob.GetString(pb.FieldStatus), rootJob.GetString("mode"), rootJob.GetString(pb.FieldLastError))
	}
	job, err := findJobRecord(t, fx.App, channel, alice)
	if err != nil {
		t.Fatalf("sub-Space-only member did not receive a sibling channel job: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "invite" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
	}
}

func TestDeclaredSubSpaceWithoutReverseParentIsIncluded(t *testing.T) {
	fx := newFixture(t, true)
	sub := id.RoomID("!sub:test")
	room := id.RoomID("!subroom:test")
	private := id.RoomID("!private:test")
	testsupport.Room(t, fx.fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, room, "Sub room", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Room(t, fx.fx.Bot, private, "Unverified private", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, sub, false)
	testsupport.Child(t, fx.fx.Bot, sub, room, true)
	testsupport.Child(t, fx.fx.Bot, fx.root, private, false)

	cache := fx.f.spaceCache(context.Background(), fx.root)
	if !cache.targets[sub] || !cache.targets[room] {
		t.Fatalf("declared sub-Space subtree missing from targets: %+v", cache.targets)
	}
	if cache.targets[private] {
		t.Fatal("unverified private channel was included in targets")
	}
}

func TestMemberFollowJoinCommandForceJoinsSpecifiedUser(t *testing.T) {
	fx := newFixture(t, true)
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "testuser"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Force-joined: 2") || !contains(resp.Text, "@testuser:test") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 2 {
		t.Fatalf("admin joins = %d, want 2", fx.hs.AdminJoins())
	}
}

func TestMemberFollowJoinCommandInviteFallbackAndBans(t *testing.T) {
	fx := newFixture(t, false)
	user := id.UserID("@testuser:test")
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "testuser"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Invited: 2") || !contains(resp.Text, "invite fallback") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.Invites(fx.channel) != 1 || fx.hs.Invites(fx.root) != 1 {
		t.Fatalf("invites root=%d channel=%d, want 1 each", fx.hs.Invites(fx.root), fx.hs.Invites(fx.channel))
	}

	forced := newFixture(t, true)
	testsupport.Member(t, forced.fx.Bot, forced.channel, user, "ban")
	forced.hs.SetMemberState(forced.channel, user, event.MembershipBan)
	ctx.Target = feature.Target{Kind: spaces.KindSpace, ID: forced.root}
	resp, err = forced.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Skipped (banned/left): 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	for _, call := range forced.hs.AdminJoinCalls() {
		if call.RoomID == forced.channel {
			t.Fatal("banned user was force-joined to the channel")
		}
	}
}

func TestMemberFollowJoinCommandWithoutUserQueuesEveryone(t *testing.T) {
	fx := newFixture(t, false)
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "queued for all eligible members") {
		t.Fatalf("response = %q", resp.Text)
	}
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("join-all did not queue the missing member: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobPending {
		t.Fatalf("job status = %q", job.GetString(pb.FieldStatus))
	}
}

func TestCapabilityLossFallsBackToInviteInSameAttempt(t *testing.T) {
	fx := newFixture(t, true)
	fx.hs.SetAdminJoinStatus(http.StatusNotFound)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "invite" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
	}
	if fx.hs.Invites(fx.channel) != 1 {
		t.Fatalf("invite fallback did not run: invites=%d", fx.hs.Invites(fx.channel))
	}
}

func TestJoinCommandRequiresEnabledFeatureAndRejectsProtectedUsers(t *testing.T) {
	fx := newFixture(t, false)
	if err := fx.f.host.SetEnabled(spaces.KindSpace, fx.root, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target: feature.Target{Kind: spaces.KindSpace, ID: fx.root},
	}
	if _, err := fx.f.cmdJoin(context.Background(), ctx); err == nil {
		t.Fatal("join-all succeeded while member follow was disabled")
	}
	ctx.Arguments = feature.Arguments{"user": "alice"}
	if _, err := fx.f.cmdJoin(context.Background(), ctx); err == nil {
		t.Fatal("explicit join succeeded while member follow was disabled")
	}
	if err := fx.f.host.SetEnabled(spaces.KindSpace, fx.root, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	ctx.Arguments = feature.Arguments{"user": "@conduit:test"}
	if _, err := fx.f.cmdJoin(context.Background(), ctx); err == nil || !contains(err.Error(), "protected") {
		t.Fatalf("protected user join error = %v", err)
	}
	if fx.hs.AdminJoins() != 0 || fx.hs.Invites(fx.channel) != 0 {
		t.Fatalf("rejected join had side effects: forced=%d invites=%d", fx.hs.AdminJoins(), fx.hs.Invites(fx.channel))
	}
}

func TestJoinCommandRejectsRemoteUserWithoutInvite(t *testing.T) {
	fx := newFixture(t, false)
	remote := id.UserID("@kalle:remote.test")
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": string(remote)},
	}
	if _, err := fx.f.cmdJoin(context.Background(), ctx); err == nil || !contains(err.Error(), remoteEnrollmentBlocked) {
		t.Fatalf("err = %v, want remote-user rejection", err)
	}
	if fx.hs.AdminJoins() != 0 {
		t.Fatalf("remote user used forced join: %d", fx.hs.AdminJoins())
	}
	if fx.hs.Invites(fx.channel) != 0 || fx.hs.Invites(fx.root) != 0 {
		t.Fatalf("remote user was invited: root=%d channel=%d", fx.hs.Invites(fx.root), fx.hs.Invites(fx.channel))
	}
}

func TestRemoteUsersAreExcludedAndStaleJobsDeleted(t *testing.T) {
	fx := newFixture(t, false)
	remote := id.UserID("@kalle:remote.test")
	testsupport.Member(t, fx.fx.Bot, fx.root, remote, "join")
	fx.hs.SetMemberState(fx.root, remote, event.MembershipJoin)
	cache := fx.f.spaceCache(context.Background(), fx.root)
	for _, userID := range fx.f.eligibleMembers(cache) {
		if userID == remote {
			t.Fatal("remote Space member was eligible for enrollment")
		}
	}
	fx.f.enqueueJob(context.Background(), fx.root, fx.channel, remote)
	fx.f.processJobs(context.Background())
	if _, err := findJobRecord(t, fx.fx.App, fx.channel, remote); err == nil {
		t.Fatal("stale remote-user job was not deleted")
	}
	if fx.hs.AdminJoins() != 0 || fx.hs.Invites(fx.channel) != 0 || fx.hs.Invites(fx.root) != 0 {
		t.Fatalf("remote user triggered enrollment: admin_joins=%d invites_root=%d invites_channel=%d",
			fx.hs.AdminJoins(), fx.hs.Invites(fx.root), fx.hs.Invites(fx.channel))
	}
}

func TestJoinCommandContinuesForcingAfterRoomSpecificFailure(t *testing.T) {
	fx := newFixture(t, true)
	other := id.RoomID("!other:test")
	testsupport.Room(t, fx.fx.Bot, other, "Other", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, other, true)
	fx.hs.SetAdminJoinResponseFor(fx.channel, http.StatusNotFound, "M_NOT_FOUND", "Room is unknown to this server")
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "testuser"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Force-joined: 2") || !contains(resp.Text, "Failed: 1") || !contains(resp.Text, "Mode: forced join (Tuwunel)") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 3 {
		t.Fatalf("admin joins = %d, want 3", fx.hs.AdminJoins())
	}
	if fx.hs.Invites(fx.channel)+fx.hs.Invites(other) != 0 {
		t.Fatal("room-specific failure fell back to invites")
	}
}

func TestJoinCommandRefreshesStaleCachedJoin(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.Member(t, fx.fx.Bot, fx.channel, fx.alice, "join")
	fx.hs.ClearMemberState(fx.channel, fx.alice)
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "alice"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Force-joined: 1") || !contains(resp.Text, "Already joined/invited: 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 1 {
		t.Fatalf("admin joins = %d, want 1", fx.hs.AdminJoins())
	}
	state, known := fx.fx.Bot.Member(fx.channel, fx.alice)
	if !known || state.Membership != event.MembershipJoin {
		t.Fatalf("cache not refreshed after authoritative join: %+v, known=%v", state, known)
	}
}

func TestJoinCommandRefreshesStaleCachedJoinToLeave(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.Member(t, fx.fx.Bot, fx.channel, fx.alice, "join")
	fx.hs.SetMemberState(fx.channel, fx.alice, event.MembershipLeave)
	var logs bytes.Buffer
	fx.f.log = zerolog.New(&logs)
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "alice"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Skipped (banned/left): 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 0 || fx.hs.Invites(fx.channel) != 0 {
		t.Fatal("live leave state was not respected")
	}
	state, known := fx.fx.Bot.Member(fx.channel, fx.alice)
	if !known || state.Membership != event.MembershipLeave {
		t.Fatalf("cache not refreshed to leave: %+v, known=%v", state, known)
	}
	if out := logs.String(); !contains(out, "member-follow target skipped") || !contains(out, "leave") {
		t.Fatalf("command skip was not logged: %s", out)
	}
}

func TestBackgroundJobsRefreshStaleCachedJoin(t *testing.T) {
	fx := newFixture(t, true)
	testsupport.Member(t, fx.fx.Bot, fx.channel, fx.alice, "join")
	fx.hs.ClearMemberState(fx.channel, fx.alice)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "forced" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
	}
	if fx.hs.AdminJoins() != 1 {
		t.Fatalf("admin joins = %d, want 1", fx.hs.AdminJoins())
	}
}

func TestForcedJoinReportsUnconfirmedMembership(t *testing.T) {
	fx := newFixture(t, true)
	fx.hs.SetAdminJoinAffectsMembership(false)
	ctx := &feature.CommandContext{
		Feature: Key, Actor: fx.owner, Role: access.Owner,
		Target:    feature.Target{Kind: spaces.KindSpace, ID: fx.root},
		Arguments: feature.Arguments{"user": "alice"},
	}
	resp, err := fx.f.cmdJoin(context.Background(), ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(resp.Text, "Force-joined: 0") || !contains(resp.Text, "Failed: 1") {
		t.Fatalf("response = %q", resp.Text)
	}
	if fx.hs.AdminJoins() != 1 {
		t.Fatalf("admin joins = %d, want 1", fx.hs.AdminJoins())
	}
}

func TestSkippedMemberJobIsLogged(t *testing.T) {
	fx := newFixture(t, true)
	fx.hs.SetMemberState(fx.channel, fx.alice, event.MembershipBan)
	var logs bytes.Buffer
	fx.f.log = zerolog.New(&logs)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	out := logs.String()
	if !contains(out, "member-follow job skipped") || !contains(out, "user is not eligible: ban") || !contains(out, "@alice:test") {
		t.Fatalf("skip was not logged with context: %s", out)
	}
}

func TestCleanupRefreshesCachedSpaceEligibility(t *testing.T) {
	fx := newFixture(t, true)
	fx.f.reconcile(context.Background())
	testsupport.Member(t, fx.fx.Bot, fx.root, fx.alice, "leave")
	fx.f.reconcile(context.Background())
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("stale cached membership deleted a still-eligible job: %v", err)
	}
	if job.GetString(pb.FieldStatus) == "" {
		t.Fatal("job status was cleared")
	}
}

func TestCleanupDeletesIneligibleJobWithLog(t *testing.T) {
	fx := newFixture(t, true)
	fx.f.reconcile(context.Background())
	testsupport.Member(t, fx.fx.Bot, fx.root, fx.alice, "leave")
	fx.hs.SetMemberState(fx.root, fx.alice, event.MembershipLeave)
	var logs bytes.Buffer
	fx.f.log = zerolog.New(&logs)
	fx.f.reconcile(context.Background())
	if _, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice); err == nil {
		t.Fatal("ineligible job was not deleted")
	}
	if got := logs.String(); !contains(got, "member-follow job deleted") || !contains(got, "no longer a member of the Space tree") {
		t.Fatalf("deletion was not logged: %s", got)
	}
}

func TestBackgroundForcedJoinRetriesUnconfirmedMembership(t *testing.T) {
	fx := newFixture(t, true)
	fx.hs.SetAdminJoinAffectsMembership(false)
	var logs bytes.Buffer
	fx.f.log = zerolog.New(&logs)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobFailed || job.GetString("mode") != "forced" {
		t.Fatalf("job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
	}
	if verdict := job.GetString(pb.FieldLastError); !contains(verdict, "forced join did not add") {
		t.Fatalf("last error = %q", verdict)
	}
	if out := logs.String(); !contains(out, "member-follow job failed; retrying") || !contains(out, "forced join did not add") {
		t.Fatalf("retry was not logged: %s", out)
	}
}

func TestProtectedRoomIsExcludedFromTargetsAndJobs(t *testing.T) {
	fx := newFixture(t, true)
	admin := id.RoomID("!admin:test")
	testsupport.Room(t, fx.fx.Bot, admin, "Admins", "room", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100, "@conduit:test": 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, admin, true)

	cache := fx.f.spaceCache(context.Background(), fx.root)
	if cache.targets[admin] {
		t.Fatal("homeserver admin room included in member-follow targets")
	}
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	if _, err := findJobRecord(t, fx.fx.App, admin, fx.alice); err == nil {
		t.Fatal("member-follow queued a job for the homeserver admin room")
	}
	for _, call := range fx.hs.AdminJoinCalls() {
		if call.RoomID == admin {
			t.Fatal("member-follow force-joined into the homeserver admin room")
		}
	}
	if fx.hs.Invites(admin) != 0 {
		t.Fatal("member-follow invited into the homeserver admin room")
	}
}

func TestRemovedTargetAndDisabledSpaceJobsAreCleanedUp(t *testing.T) {
	fx := newFixture(t, false)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	_, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice)
	if err != nil {
		t.Fatalf("job missing before cleanup: %v", err)
	}
	testsupport.State(t, fx.fx.Bot, fx.root, event.StateSpaceChild, string(fx.channel), map[string]any{})
	fx.f.reconcile(context.Background())
	if _, err := findJobRecord(t, fx.fx.App, fx.channel, fx.alice); err == nil {
		t.Fatal("removed target job was not cleaned up")
	}
}

func TestMemberFollowExcludesOnlyPrivateTemporaryCallRooms(t *testing.T) {
	fx := newFixture(t, true)
	permanent := id.RoomID("!permanent-call:test")
	testsupport.Room(t, fx.fx.Bot, permanent, "Permanent Call", feature.CallRoomType, event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, permanent, true)
	makeTemporary := func(name string, visibility any, joinRule event.JoinRule, allowed []id.RoomID) id.RoomID {
		t.Helper()
		marker := map[string]any{
			"version": 1, "owner": string(fx.owner), "space_id": string(fx.root), "destination_id": string(fx.root),
		}
		if visibility != nil {
			marker["visibility"] = visibility
		}
		roomID, err := fx.f.host.Actions().CreateRoom(context.Background(), feature.RoomCreateRequest{
			Name: name, RoomType: feature.CallRoomType, JoinRule: joinRule, AllowedRoomIDs: allowed, Owner: fx.owner,
			InitialState: []feature.RoomStateEvent{{
				Type: feature.TemporaryRoomMarkerType, StateKey: "", Content: marker,
			}},
		})
		if err != nil {
			t.Fatalf("create temporary room %s: %v", name, err)
		}
		testsupport.Child(t, fx.fx.Bot, fx.root, roomID, true)
		return roomID
	}
	private := makeTemporary("voice-private", "private", event.JoinRuleInvite, nil)
	public := makeTemporary("voice-public", "public", event.JoinRuleRestricted, []id.RoomID{fx.root})
	malformed := makeTemporary("voice-malformed", "secret", event.JoinRuleInvite, nil)
	fx.hs.SetMemberState(permanent, fx.owner, event.MembershipJoin)
	fx.hs.SetMemberState(private, fx.owner, event.MembershipJoin)
	fx.hs.SetMemberState(public, fx.owner, event.MembershipJoin)
	fx.hs.SetMemberState(malformed, fx.owner, event.MembershipJoin)
	cache := fx.f.spaceCache(context.Background(), fx.root)
	if cache.targets[private] {
		t.Fatal("private marked temporary voice room was included in member-follow targets")
	}
	if cache.targets[malformed] {
		t.Fatal("malformed temporary voice room marker was included in member-follow targets")
	}
	if !cache.targets[public] {
		t.Fatal("public marked temporary voice room was missing from member-follow targets")
	}
	if !cache.targets[permanent] {
		t.Fatal("permanent call room was incorrectly excluded from member-follow targets")
	}
	if !cache.targets[fx.channel] {
		t.Fatal("ordinary channel missing from member-follow targets")
	}
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	if _, err := findJobRecord(t, fx.fx.App, private, fx.alice); err == nil {
		t.Fatal("member-follow queued an enrollment job for a private temporary room")
	}
	if _, err := findJobRecord(t, fx.fx.App, malformed, fx.alice); err == nil {
		t.Fatal("member-follow queued an enrollment job for a malformed temporary room")
	}
	publicJob, err := findJobRecord(t, fx.fx.App, public, fx.alice)
	if err != nil {
		t.Fatalf("member-follow did not enroll public temporary room: %v", err)
	}
	if publicJob.GetString(pb.FieldStatus) != pb.JobDone || publicJob.GetString("mode") != "forced" {
		t.Fatalf("public job status=%q mode=%q err=%q", publicJob.GetString(pb.FieldStatus), publicJob.GetString("mode"), publicJob.GetString(pb.FieldLastError))
	}
	if _, err := findJobRecord(t, fx.fx.App, permanent, fx.alice); err != nil {
		t.Fatalf("member-follow did not enroll the permanent call room: %v", err)
	}
	if fx.hs.Invites(private) != 0 || fx.hs.Invites(malformed) != 0 {
		t.Fatal("private or malformed temporary room received member-follow invitations")
	}
}

func TestNewSpaceMemberIsEnrolledInPublicTemporaryRoom(t *testing.T) {
	fx := newFixture(t, true)
	public, err := fx.f.host.Actions().CreateRoom(context.Background(), feature.RoomCreateRequest{
		Name: "voice-public", RoomType: feature.CallRoomType, JoinRule: event.JoinRuleRestricted, AllowedRoomIDs: []id.RoomID{fx.root}, Owner: fx.owner,
		InitialState: []feature.RoomStateEvent{{
			Type: feature.TemporaryRoomMarkerType, StateKey: "", Content: map[string]any{
				"version": 1, "owner": string(fx.owner), "space_id": string(fx.root), "destination_id": string(fx.root), "visibility": "public",
			},
		}},
	})
	if err != nil {
		t.Fatalf("create public temporary room: %v", err)
	}
	testsupport.Child(t, fx.fx.Bot, fx.root, public, true)
	fx.hs.SetMemberState(public, fx.owner, event.MembershipJoin)

	// Existing members are enrolled during the first reconciliation.
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())

	// A user who joins the Space later is enrolled into the public room too.
	bob := id.UserID("@bob:test")
	testsupport.Member(t, fx.fx.Bot, fx.root, bob, "join")
	fx.hs.SetMemberState(fx.root, bob, event.MembershipJoin)
	fx.f.reconcile(context.Background())
	fx.f.processJobs(context.Background())
	job, err := findJobRecord(t, fx.fx.App, public, bob)
	if err != nil {
		t.Fatalf("new Space member was not enrolled into public temporary room: %v", err)
	}
	if job.GetString(pb.FieldStatus) != pb.JobDone || job.GetString("mode") != "forced" {
		t.Fatalf("new member job status=%q mode=%q err=%q", job.GetString(pb.FieldStatus), job.GetString("mode"), job.GetString(pb.FieldLastError))
	}
}
