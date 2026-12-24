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

func TestInviteAuthorityUsesStrippedPowerLevels(t *testing.T) {
	settings := pb.DefaultSettings(nil)
	details := inviteDetails{
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{
				"@admin:example.org":  100,
				"@member:example.org": 0,
			},
		},
	}

	admin := (&Bot{}).evaluateInviteAuthority(&event.Event{Sender: "@admin:example.org"}, details, settings)
	if !admin.Known || !admin.IsAdmin {
		t.Fatalf("admin authority = %+v", admin)
	}
	member := (&Bot{}).evaluateInviteAuthority(&event.Event{Sender: "@member:example.org"}, details, settings)
	if !member.Known || member.IsAdmin {
		t.Fatalf("member authority = %+v", member)
	}
}

func TestCanManageInviteIsScopedToTargetRoom(t *testing.T) {
	b, app := newMatrixTestBot(t, "https://example.org")
	actor := id.UserID("@alice:example.org")
	target := id.RoomID("!target:example.org")
	b.rooms[target] = &RoomInfo{
		RoomID:     target,
		Type:       pb.RoomTypeRoom,
		Membership: event.MembershipJoin,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{actor: 0},
		},
	}

	collection, err := app.FindCollectionByNameOrId(pb.CollectionInvites)
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, string(target))
	rec.Set(pb.FieldRoomType, pb.RoomTypeRoom)
	rec.Set(pb.FieldStatus, pb.InviteStatusPending)
	rec.Set(pb.FieldRoomPLKnown, true)
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}

	if ok, _ := b.CanManageInvite(actor, target); ok {
		t.Fatal("a non-admin must not manage an invite")
	}

	b.rooms[target] = &RoomInfo{
		RoomID:     target,
		Type:       pb.RoomTypeRoom,
		Membership: event.MembershipJoin,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{actor: 100},
		},
	}
	if ok, reason := b.CanManageInvite(actor, target); !ok {
		t.Fatalf("target admin should be allowed: %s", reason)
	}
}

func TestCanManageDMRequiresOwner(t *testing.T) {
	b, app := newMatrixTestBot(t, "https://example.org")
	target := id.RoomID("!dm:example.org")
	collection, _ := app.FindCollectionByNameOrId(pb.CollectionInvites)
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, string(target))
	rec.Set(pb.FieldRoomType, pb.RoomTypeDM)
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if ok, _ := b.CanManageInvite("@stranger:example.org", target); ok {
		t.Fatal("a DM invite must not be manageable by a non-owner")
	}
}

func TestVerifyJoinedInviteUsesLivePowerLevels(t *testing.T) {
	b, _ := newMatrixTestBot(t, "https://example.org")
	b.settings.RequireAdminInvites = true
	roomID := id.RoomID("!room:example.org")
	b.cli = nil
	b.rooms[roomID] = &RoomInfo{
		RoomID:     roomID,
		Type:       pb.RoomTypeRoom,
		Membership: event.MembershipJoin,
		PowerLevels: &event.PowerLevelsEventContent{
			Users: map[id.UserID]int{"@admin:example.org": 100, "@member:example.org": 0},
		},
	}
	b.members[roomID] = map[id.UserID]MemberState{
		"@admin:example.org":  {Membership: event.MembershipJoin},
		"@member:example.org": {Membership: event.MembershipJoin},
	}
	if reason, ok := b.verifyJoinedInvite(context.Background(), roomID, "@admin:example.org"); !ok {
		t.Fatalf("admin rejected: %s", reason)
	}
	if _, ok := b.verifyJoinedInvite(context.Background(), roomID, "@member:example.org"); ok {
		t.Fatal("member accepted")
	}
}
