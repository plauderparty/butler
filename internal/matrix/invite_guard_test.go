// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

func TestStrictInviteRejectsKnownNonAdminDespiteAllowlist(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	b.cfg.Bot.OwnerMXIDs = []string{"@owner:example.org"}
	b.settings.InviteRoomMode = config.InviteAllowlist
	b.settings.AutoJoinAllowlist = []string{"*"}
	roomID := id.RoomID("!room:example.org")
	evt := inviteEventWithPowerLevel(roomID, "@owner:example.org", 0, true)

	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})

	rec := mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusBlocked {
		t.Fatalf("status = %q, want blocked", got)
	}
	if b.inviteGuard.cooldownActive(roomID, "@owner:example.org") {
		t.Fatal("a known non-admin rejection must not use the temporary-join cooldown")
	}
}

func TestUnknownInviteTemporarilyJoinsVerifiesAndLeaves(t *testing.T) {
	var joined, left bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.Contains(path, "/join/"):
			joined = true
			_, _ = w.Write([]byte(`{"room_id":"!room:example.org"}`))
		case r.Method == http.MethodPost && strings.Contains(path, "/leave"):
			left = true
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.Contains(path, "/state/m.room.member/"):
			_, _ = w.Write([]byte(`{"membership":"join"}`))
		case r.Method == http.MethodGet && strings.Contains(path, "/state/m.room.power_levels"):
			_, _ = w.Write([]byte(`{"users":{"@member:example.org":0},"users_default":0}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	evt := inviteEventWithPowerLevel(roomID, "@member:example.org", 0, false)
	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})

	rec := mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusPending {
		t.Fatalf("status = %q, want pending verification (error %q)", got, rec.GetString(pb.FieldError))
	}
	if got := rec.GetString(pb.FieldDecidedBy); got != inviteDecisionVerification {
		t.Fatalf("decided_by = %q, want verification", got)
	}

	if !b.joins.processNext(context.Background()) {
		t.Fatal("no queued invite verification join")
	}

	if !joined || !left {
		t.Fatalf("joined=%t left=%t, want temporary join and immediate leave", joined, left)
	}
	rec = mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusBlocked {
		t.Fatalf("status after verification = %q, want blocked", got)
	}
	if !b.inviteGuard.cooldownActive(roomID, "@member:example.org") {
		t.Fatal("failed verification must create a room+inviter cooldown")
	}
	if b.inviteGuard.blocked(roomID) {
		t.Fatal("successful leave must clear the temporary room quarantine")
	}
	if info, ok := b.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
		t.Fatalf("rejected room remains joined: %+v", info)
	}
}

func TestVerificationCooldownIsPerRoomAndInviterAndInMemory(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	now := time.Unix(1_000_000, 0)
	b.inviteGuard.now = func() time.Time { return now }
	roomID := id.RoomID("!room:example.org")
	inviter := id.UserID("@member:example.org")
	b.inviteGuard.rejectVerifiedInvite(roomID, inviter, "not admin")
	b.inviteGuard.clearQuarantine(roomID)

	evt := inviteEventWithPowerLevel(roomID, inviter, 100, true)
	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
	rec := mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusBlocked {
		t.Fatalf("cooldown did not suppress invite: %q", got)
	}

	// Another administrator may verify the same room.
	other := id.UserID("@admin:example.org")
	evt = inviteEventWithPowerLevel(roomID, other, 100, true)
	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
	rec = mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusPending || rec.GetString(pb.FieldDecidedBy) != inviteDecisionVerification {
		t.Fatalf("different inviter was not queued for verification: %q/%q (%s)", got, rec.GetString(pb.FieldDecidedBy), rec.GetString(pb.FieldError))
	}

	// Cooldowns are not persisted: a fresh process has no entry.
	fresh := newInviteGuard()
	if fresh.cooldownActive(roomID, inviter) {
		t.Fatal("new guard unexpectedly inherited a cooldown")
	}

	now = now.Add(inviteFailureCooldown + time.Second)
	if b.inviteGuard.cooldownActive(roomID, inviter) {
		t.Fatal("cooldown did not expire after one hour")
	}
}

func TestSuccessfulVerificationAcceptsInvite(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/join/"):
			_, _ = w.Write([]byte(`{"room_id":"!room:example.org"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.member/"):
			_, _ = w.Write([]byte(`{"membership":"join"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.power_levels"):
			_, _ = w.Write([]byte(`{"users":{"@admin:example.org":100},"users_default":0}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	evt := inviteEventWithPowerLevel(roomID, "@admin:example.org", 100, false)
	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
	rec := mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusPending {
		t.Fatalf("status = %q, want pending verification", got)
	}
	if !b.joins.processNext(context.Background()) {
		t.Fatal("no queued invite verification join")
	}
	rec = mustInviteRecord(t, b, roomID)
	if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusAccepted {
		t.Fatalf("status = %q, want accepted", got)
	}
	if got := rec.GetString(pb.FieldDecidedBy); got != inviteDecisionPostJoin {
		t.Fatalf("decided_by = %q, want post-join verification", got)
	}
	if b.inviteGuard.blocked(roomID) {
		t.Fatal("successful verification left the room quarantined")
	}
}

func TestQuarantinedStateEventsAreMirroredWithoutAutomation(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	sink := &recordingSink{ch: make(chan *event.Event, 1)}
	b.SetSink(sink)
	roomID := id.RoomID("!probation:example.org")
	if !b.inviteGuard.beginProbation(roomID, "@admin:example.org") {
		t.Fatal("could not enter probation")
	}
	stateKey := ""
	evt := &event.Event{
		ID:       "$name:example.org",
		RoomID:   roomID,
		Sender:   "@admin:example.org",
		Type:     event.StateRoomName,
		StateKey: &stateKey,
		Content:  event.Content{Parsed: &event.RoomNameEventContent{Name: "Verified Soon"}},
	}
	evt.Type.Class = event.StateEventType

	b.handleEvent(context.Background(), evt)

	info, ok := b.RoomInfo(roomID)
	if !ok || info.Name != "Verified Soon" {
		t.Fatalf("state was not mirrored during probation: %+v (ok=%t)", info, ok)
	}
	if sink.count() != 0 {
		t.Fatal("state event from quarantined room reached the sink")
	}
}

func TestPendingInviteCapExcludesCurrentInvite(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	b.settings.MaxPendingInvites = 1
	roomID := id.RoomID("!first:example.org")
	evt := inviteEventWithPowerLevel(roomID, "@admin:example.org", 100, true)

	b.handleInvite(context.Background(), evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})

	rec := mustInviteRecord(t, b, roomID)
	if rec.GetString(pb.FieldStatus) == pb.InviteStatusBlocked {
		t.Fatalf("first invite was rejected by its own pending count: %s", rec.GetString(pb.FieldError))
	}
}
