// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestRebuildSpaceIndexIncludesTransitiveAncestors(t *testing.T) {
	b, app := newMatrixTestBot(t, "https://example.org")
	parent := id.RoomID("!parent:example.org")
	childSpace := id.RoomID("!child-space:example.org")
	room := id.RoomID("!room:example.org")
	for _, id := range []id.RoomID{parent, childSpace, room} {
		b.rooms[id] = &RoomInfo{RoomID: id, Type: pb.RoomTypeRoom, Membership: event.MembershipJoin}
	}
	b.rooms[parent].Type = pb.RoomTypeSpace
	b.rooms[childSpace].Type = pb.RoomTypeSpace

	collection, err := app.FindCollectionByNameOrId(pb.CollectionSpaceChildren)
	if err != nil {
		t.Fatal(err)
	}
	add := func(space, child id.RoomID) {
		rec := core.NewRecord(collection)
		rec.Set(pb.FieldSpaceID, string(space))
		rec.Set(pb.FieldChildID, string(child))
		rec.Set(pb.FieldJoinStatus, pb.JoinStatusJoined)
		if err := app.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	add(parent, childSpace)
	add(childSpace, room)

	b.rebuildSpaceIndex()
	b.roomsMu.RLock()
	spaces := append([]id.RoomID(nil), b.spaces[room]...)
	b.roomsMu.RUnlock()
	if len(spaces) != 2 {
		t.Fatalf("room spaces = %v, want parent and child-space", spaces)
	}
}
