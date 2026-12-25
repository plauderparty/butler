// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func inviteEventWithPowerLevel(roomID id.RoomID, inviter id.UserID, level int, includePL bool) *event.Event {
	evt := &event.Event{
		ID:     "$invite:example.org",
		RoomID: roomID,
		Sender: inviter,
		Type:   event.StateMember,
		StateKey: func() *string {
			stateKey := "@butler:example.org"
			return &stateKey
		}(),
		Timestamp: 1000,
		Content: event.Content{Raw: map[string]any{
			"membership": "invite",
		}},
	}
	evt.Type.Class = event.StateEventType
	_ = evt.Content.ParseRaw(event.StateMember)

	var state []*event.Event
	if includePL {
		state = append(state, &event.Event{
			Type:     event.StatePowerLevels,
			StateKey: ptrString(""),
			Sender:   inviter,
			Content: event.Content{Parsed: &event.PowerLevelsEventContent{
				Users: map[id.UserID]int{
					inviter:               level,
					"@butler:example.org": 0,
				},
				UsersDefault: 0,
			}},
		})
	}
	evt.Unsigned.InviteRoomState = state
	return evt
}

func ptrString(value string) *string { return &value }

func TestAdminInviteModeAcceptsOnlyVerifiedRoomAdmins(t *testing.T) {
	ctx := context.Background()

	t.Run("admin accepted without plugin claim", func(t *testing.T) {
		b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
		b.cfg.Bot.OwnerMXIDs = nil
		claimerCalled := false
		b.SetInviteClaimer(func(id.RoomID, string, event.JoinRule, id.UserID) (string, bool) {
			claimerCalled = true
			return "", false
		})
		roomID := id.RoomID("!room:example.org")
		evt := inviteEventWithPowerLevel(roomID, "@admin:example.org", 100, true)
		b.handleInvite(ctx, evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
		rec := mustInviteRecord(t, b, roomID)
		if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusPending {
			t.Fatalf("status = %q, want pending verification (error %q)", got, rec.GetString(pb.FieldError))
		}
		if got := rec.GetString(pb.FieldDecidedBy); got != inviteDecisionVerification {
			t.Fatalf("decided_by = %q, want verification", got)
		}
		if claimerCalled {
			t.Fatal("admin policy must not require a plugin claim")
		}
	})

	t.Run("member rejected", func(t *testing.T) {
		b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
		roomID := id.RoomID("!room:example.org")
		evt := inviteEventWithPowerLevel(roomID, "@member:example.org", 0, true)
		b.handleInvite(ctx, evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
		rec := mustInviteRecord(t, b, roomID)
		if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusBlocked {
			t.Fatalf("status = %q, want blocked", got)
		}
		if rec.GetString(pb.FieldError) == "" {
			t.Fatal("expected rejection reason")
		}
	})

	t.Run("unknown authority queues verification", func(t *testing.T) {
		b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
		b.SetEventBus(nil)
		roomID := id.RoomID("!room:example.org")
		evt := inviteEventWithPowerLevel(roomID, "@stranger:example.org", 0, false)
		b.handleInvite(ctx, evt, RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom})
		rec := mustInviteRecord(t, b, roomID)
		if got := rec.GetString(pb.FieldStatus); got != pb.InviteStatusPending {
			t.Fatalf("status = %q, want pending", got)
		}
	})
}

func mustInviteRecord(t *testing.T, b *Bot, roomID id.RoomID) *core.Record {
	t.Helper()
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		t.Fatalf("invite record: %v", err)
	}
	return rec
}
