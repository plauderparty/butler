// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

type fakeAdminJoiner struct {
	mu       sync.Mutex
	checkErr error
	joinErr  error
	joins    []string
	checks   int
}

func (f *fakeAdminJoiner) Check(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.checkErr
}

func (f *fakeAdminJoiner) JoinLocalUser(_ context.Context, roomID id.RoomID, userID id.UserID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.joinErr != nil {
		return f.joinErr
	}
	f.joins = append(f.joins, string(roomID)+"|"+string(userID))
	return nil
}

func (f *fakeAdminJoiner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.joins)
}

func testEnrollment(t *testing.T, b *Bot, spaceID id.RoomID) *SpaceEnrollment {
	t.Helper()
	b.rooms[spaceID] = &RoomInfo{
		RoomID:     spaceID,
		Type:       pb.RoomTypeSpace,
		Membership: event.MembershipJoin,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{b.UserID(): 100},
		},
	}
	s := b.ensureEnrollment()
	s.Activate(context.Background(), spaceID, "@owner:example.org")
	return s
}

func TestSpaceEnrollmentActivationIsDefaultAndDisableIsSticky(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	spaceID := id.RoomID("!space:example.org")
	s := testEnrollment(t, b, spaceID)

	rec, err := s.enrollmentBySpace(spaceID)
	if err != nil {
		t.Fatalf("enrollment was not created: %v", err)
	}
	if !rec.GetBool(pb.FieldEnabled) {
		t.Fatal("space invite activation must enable enrollment by default")
	}
	if err := s.SetEnabled(context.Background(), spaceID, false, "@owner:example.org"); err != nil {
		t.Fatal(err)
	}
	s.Activate(context.Background(), spaceID, "@admin:example.org")
	rec, err = s.enrollmentBySpace(spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetBool(pb.FieldEnabled) {
		t.Fatal("a later invite must not silently re-enable an explicitly disabled enrollment")
	}
}

func TestEnrollmentTargetRequiresReciprocalParentAndInvitePower(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	b.cli = nil
	s := b.ensureEnrollment()
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!private:example.org")
	b.rooms[spaceID] = &RoomInfo{RoomID: spaceID, Type: pb.RoomTypeSpace, Membership: event.MembershipJoin}
	b.rooms[roomID] = &RoomInfo{
		RoomID: roomID, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin,
		JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{b.UserID(): 50},
			InvitePtr: func() *int {
				v := 50
				return &v
			}(),
		},
	}

	if status, detail := s.classifyTarget(context.Background(), spaceID, roomID, event.JoinRuleInvite, nil); status != pb.EnrollTargetEligible {
		t.Fatalf("eligible target classified as %q (%s)", status, detail)
	}
	b.rooms[roomID].ParentSpace = ""
	s.InvalidateSpaceParent(roomID, spaceID)
	if status, _ := s.classifyTarget(context.Background(), spaceID, roomID, event.JoinRuleInvite, nil); status != pb.EnrollTargetNoParent {
		t.Fatalf("missing parent classified as %q", status)
	}
	b.rooms[roomID].ParentSpace = spaceID
	s.InvalidateSpaceParent(roomID, spaceID)
	b.rooms[roomID].PowerLevels.Users[b.UserID()] = 0
	if status, _ := s.classifyTarget(context.Background(), spaceID, roomID, event.JoinRuleInvite, nil); status != pb.EnrollTargetNoPerm {
		t.Fatalf("missing invite permission classified as %q", status)
	}

	subSpace := id.RoomID("!subspace:example.org")
	b.rooms[subSpace] = &RoomInfo{
		RoomID: subSpace, Type: pb.RoomTypeSpace, Membership: event.MembershipJoin,
		JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{Users: map[id.UserID]int{b.UserID(): 100}},
	}
	if status, detail := s.classifyTarget(context.Background(), spaceID, subSpace, event.JoinRuleInvite, nil); status != pb.EnrollTargetEligible {
		t.Fatalf("eligible sub-space classified as %q (%s)", status, detail)
	}
}

func TestEnrollmentJoinsOnlyEligibleLocalUsersAndRespectsMembership(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!room:example.org")
	s := testEnrollment(t, b, spaceID)

	b.rooms[roomID] = &RoomInfo{
		RoomID: roomID, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin,
		JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{b.UserID(): 100},
		},
	}
	alice := id.UserID("@alice:example.org")
	existing := id.UserID("@existing:example.org")
	left := id.UserID("@left:example.org")
	remote := id.UserID("@remote:other.org")
	b.members[spaceID] = map[id.UserID]MemberState{
		alice:      {Membership: event.MembershipJoin},
		existing:   {Membership: event.MembershipJoin},
		left:       {Membership: event.MembershipJoin},
		remote:     {Membership: event.MembershipJoin},
		b.UserID(): {Membership: event.MembershipJoin},
	}
	b.members[roomID] = map[id.UserID]MemberState{
		existing: {Membership: event.MembershipJoin},
		left:     {Membership: event.MembershipLeave},
	}
	rec, err := s.enrollmentBySpace(spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.upsertTarget(rec, roomID, pb.EnrollTargetEligible, ""); err != nil {
		t.Fatal(err)
	}
	joiner := &fakeAdminJoiner{}
	s.SetAdminJoiner(joiner)
	s.queueTargetMembers(context.Background(), rec, roomID)
	joined, skipped, failed := s.processDueJoins(context.Background())

	if joined != 2 || skipped != 1 || failed != 0 {
		t.Fatalf("results joined=%d skipped=%d failed=%d, want 2/1/0", joined, skipped, failed)
	}
	if joiner.count() != 1 {
		t.Fatalf("admin join called %d times, want only Alice", joiner.count())
	}
	if got := joiner.joins[0]; got != string(roomID)+"|"+string(alice) {
		t.Fatalf("unexpected admin join target: %s", got)
	}

	work, _ := b.app.FindAllRecords(pb.CollectionEnrollJoins)
	statuses := map[string]string{}
	for _, item := range work {
		statuses[item.GetString(pb.FieldUserID)] = item.GetString(pb.FieldStatus)
	}
	if statuses[string(alice)] != pb.EnrollJoinJoined ||
		statuses[string(existing)] != pb.EnrollJoinJoined ||
		statuses[string(left)] != pb.EnrollJoinSkipped {
		t.Fatalf("unexpected work statuses: %#v", statuses)
	}
	if _, ok := statuses[string(remote)]; ok {
		t.Fatal("remote user must not receive an admin join")
	}
	if _, ok := statuses[string(b.UserID())]; ok {
		t.Fatal("bot itself must not be enrolled as a member")
	}
}

func TestEnrollmentDoesNotJoinWithoutAdminCapability(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!room:example.org")
	s := testEnrollment(t, b, spaceID)
	b.rooms[roomID] = &RoomInfo{
		RoomID: roomID, Membership: event.MembershipJoin, JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{Users: map[id.UserID]int{b.UserID(): 100}},
	}
	b.members[spaceID] = map[id.UserID]MemberState{"@alice:example.org": {Membership: event.MembershipJoin}}
	rec, _ := s.enrollmentBySpace(spaceID)
	_, _ = s.upsertTarget(rec, roomID, pb.EnrollTargetEligible, "")
	s.queueTargetMembers(context.Background(), rec, roomID)
	joiner := &fakeAdminJoiner{checkErr: ErrNotServerAdmin}
	s.SetAdminJoiner(joiner)

	s.ProcessOnce(context.Background())

	if joiner.count() != 0 {
		t.Fatal("forced joins must not run without server admin capability")
	}
	work, _ := b.app.FindFirstRecordByFilter(pb.CollectionEnrollJoins,
		"user_id = {:user}", map[string]any{"user": "@alice:example.org"})
	if work.GetString(pb.FieldStatus) != pb.EnrollJoinPending {
		t.Fatalf("work status = %q, want pending", work.GetString(pb.FieldStatus))
	}
}

func TestEnrollmentTransientFailureQueuesRetry(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!room:example.org")
	s := testEnrollment(t, b, spaceID)
	b.rooms[roomID] = &RoomInfo{
		RoomID: roomID, Membership: event.MembershipJoin, JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{Users: map[id.UserID]int{b.UserID(): 100}},
	}
	b.members[spaceID] = map[id.UserID]MemberState{"@alice:example.org": {Membership: event.MembershipJoin}}
	rec, _ := s.enrollmentBySpace(spaceID)
	_, _ = s.upsertTarget(rec, roomID, pb.EnrollTargetEligible, "")
	s.queueTargetMembers(context.Background(), rec, roomID)
	joiner := &fakeAdminJoiner{joinErr: errors.New("temporary network failure")}
	s.SetAdminJoiner(joiner)

	_, _, failed := s.processDueJoins(context.Background())
	if failed != 1 {
		t.Fatalf("failed = %d, want 1", failed)
	}
	work, _ := b.app.FindFirstRecordByFilter(pb.CollectionEnrollJoins,
		"user_id = {:user}", map[string]any{"user": "@alice:example.org"})
	if work.GetString(pb.FieldStatus) != pb.EnrollJoinFailed || work.GetInt(pb.FieldAttempts) != 1 {
		t.Fatalf("work = status %q attempts %d", work.GetString(pb.FieldStatus), work.GetInt(pb.FieldAttempts))
	}
}

func TestVerifiedSpaceInviteActivatesButRoomInviteDoesNot(t *testing.T) {
	run := func(t *testing.T, kind string) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/join/"):
				_, _ = w.Write([]byte(`{"room_id":"!invited:example.org"}`))
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.member/"):
				_, _ = w.Write([]byte(`{"membership":"join"}`))
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.power_levels"):
				_, _ = w.Write([]byte(`{"users":{"@admin:example.org":100,"@butler:example.org":100},"users_default":0}`))
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.create"):
				if kind == pb.RoomTypeSpace {
					_, _ = w.Write([]byte(`{"type":"m.space"}`))
				} else {
					_, _ = w.Write([]byte(`{}`))
				}
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer server.Close()

		b, _ := newMatrixTestBot(t, server.URL)
		roomID := id.RoomID("!invited:example.org")
		evt := inviteEventWithPowerLevel(roomID, "@admin:example.org", 100, true)
		if kind == pb.RoomTypeSpace {
			create := &event.Event{
				Type: event.StateCreate, StateKey: ptrString(""), Sender: "@admin:example.org",
				Content: event.Content{Parsed: &event.CreateEventContent{Type: event.RoomTypeSpace}},
			}
			evt.Unsigned.InviteRoomState = append(evt.Unsigned.InviteRoomState, create)
		}
		b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: kind})
		if !b.joins.processNext(context.Background()) {
			t.Fatal("no queued join request")
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			b.walkMu.Lock()
			running := len(b.walking) > 0
			b.walkMu.Unlock()
			if !running {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		enrollments, _ := b.app.FindAllRecords(pb.CollectionEnrollments)
		if kind == pb.RoomTypeSpace {
			if len(enrollments) != 1 || !enrollments[0].GetBool(pb.FieldEnabled) {
				t.Fatalf("verified space invite did not activate enrollment: %d", len(enrollments))
			}
		} else if len(enrollments) != 0 {
			t.Fatal("a room invite must never activate space enrollment")
		}
	}
	t.Run("space", func(t *testing.T) { run(t, pb.RoomTypeSpace) })
	t.Run("room", func(t *testing.T) { run(t, pb.RoomTypeRoom) })
}

func TestEnrollmentSkipsUsersWithPendingInvite(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!room:example.org")
	s := testEnrollment(t, b, spaceID)
	b.rooms[roomID] = &RoomInfo{
		RoomID: roomID, Membership: event.MembershipJoin, JoinRule: event.JoinRuleInvite, ParentSpace: spaceID,
		PowerLevels: &event.PowerLevelsEventContent{Users: map[id.UserID]int{b.UserID(): 100}},
	}
	invited := id.UserID("@invited:example.org")
	b.members[spaceID] = map[id.UserID]MemberState{invited: {Membership: event.MembershipJoin}}
	b.members[roomID] = map[id.UserID]MemberState{invited: {Membership: event.MembershipInvite}}
	rec, _ := s.enrollmentBySpace(spaceID)
	_, _ = s.upsertTarget(rec, roomID, pb.EnrollTargetEligible, "")
	s.queueTargetMembers(context.Background(), rec, roomID)
	joiner := &fakeAdminJoiner{}
	s.SetAdminJoiner(joiner)

	joined, skipped, failed := s.processDueJoins(context.Background())
	if joined != 0 || skipped != 1 || failed != 0 {
		t.Fatalf("results joined=%d skipped=%d failed=%d, want 0/1/0", joined, skipped, failed)
	}
	if joiner.count() != 0 {
		t.Fatal("user with pending invite must not receive an admin join")
	}
	work, _ := b.app.FindFirstRecordByFilter(pb.CollectionEnrollJoins,
		"user_id = {:user}", map[string]any{"user": string(invited)})
	if work.GetString(pb.FieldStatus) != pb.EnrollJoinSkipped {
		t.Fatalf("status = %q, want skipped", work.GetString(pb.FieldStatus))
	}
}

func TestCanForceJoinRequiresInvitePermissionForNonPublicRooms(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	pl := &event.PowerLevelsEventContent{
		Users:     map[id.UserID]int{b.UserID(): 0},
		InvitePtr: func() *int { v := 50; return &v }(),
	}
	if b.canForceJoin(RoomInfo{Membership: event.MembershipJoin, JoinRule: event.JoinRuleRestricted, PowerLevels: pl}) {
		t.Fatal("restricted room must require invite permission for forced joins")
	}
	if b.canForceJoin(RoomInfo{Membership: event.MembershipJoin, JoinRule: event.JoinRuleInvite, PowerLevels: pl}) {
		t.Fatal("invite room must require invite permission for forced joins")
	}
	if b.canForceJoin(RoomInfo{Membership: event.MembershipJoin, JoinRule: event.JoinRulePublic}) == false {
		t.Fatal("public room does not require invite permission")
	}
	if b.canForceJoin(RoomInfo{Membership: event.MembershipJoin, JoinRule: event.JoinRulePrivate, PowerLevels: pl}) {
		t.Fatal("unknown/private join rule must fail closed")
	}
}

func TestReconcileRetainsTargetsWhenDiscoveryIsIncomplete(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	b.cli = nil
	spaceID := id.RoomID("!space:example.org")
	roomID := id.RoomID("!stale:example.org")
	s := testEnrollment(t, b, spaceID)
	rec, _ := s.enrollmentBySpace(spaceID)
	if _, err := s.upsertTarget(rec, roomID, pb.EnrollTargetEligible, ""); err != nil {
		t.Fatal(err)
	}
	// With no live client and no mirrored child rows, discovery is incomplete
	// and must not mark the existing target as left.
	if _, _, err := s.reconcileTargets(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	stored, err := s.findTarget(spaceID, roomID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetString(pb.FieldStatus) == pb.EnrollTargetLeft {
		t.Fatal("incomplete discovery pruned an existing target")
	}
}
