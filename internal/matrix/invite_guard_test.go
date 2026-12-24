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

	req := <-b.joins.ch
	b.joins.process(context.Background(), req)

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
	b.joins.process(context.Background(), <-b.joins.ch)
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
