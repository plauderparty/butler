// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"testing"

	"maunium.net/go/mautrix/id"
)

func TestSortAndIndexSortsNestedChildren(t *testing.T) {
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space", Listed: true}
	sub := &Entry{RoomID: "!sub:test", Name: "Sub", Kind: "space", Listed: true, ParentID: space.RoomID}
	sub.Children = []*Entry{
		{RoomID: "!b:test", Name: "Beta", Kind: "room", Listed: true, ParentID: sub.RoomID},
		{RoomID: "!a:test", Name: "Alpha", Kind: "room", Listed: true, ParentID: sub.RoomID},
	}
	space.Children = []*Entry{sub}
	snap := &Snapshot{Spaces: []*Entry{space}}
	SortAndIndex(snap)
	if got := sub.Children[0].Name; got != "Alpha" {
		t.Fatalf("first nested child = %q, want Alpha", got)
	}
}

func TestLimitSnapshotCapsEntries(t *testing.T) {
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space", Listed: true}
	space.Children = []*Entry{
		{RoomID: "!one:test", Name: "One", Listed: true},
		{RoomID: "!two:test", Name: "Two", Listed: true},
	}
	snap := &Snapshot{Spaces: []*Entry{space}}
	limitSnapshot(snap, 2)
	SortAndIndex(snap)
	if snap.Total != 2 {
		t.Fatalf("total = %d, want 2", snap.Total)
	}
	if len(space.Children) != 1 || space.Children[0].RoomID != id.RoomID("!one:test") {
		t.Fatalf("children = %+v", space.Children)
	}
}
