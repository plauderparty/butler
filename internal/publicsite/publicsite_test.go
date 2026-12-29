// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestSortAndIndexSortsNestedChildren(t *testing.T) {
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space"}
	sub := &Entry{RoomID: "!sub:test", Name: "Sub", Kind: "space"}
	sub.Children = []*Entry{
		{RoomID: "!b:test", Name: "Beta", Kind: "room"},
		{RoomID: "!a:test", Name: "Alpha", Kind: "room"},
	}
	space.Children = []*Entry{sub}
	snap := &Snapshot{Communities: []*Entry{space}, Available: true}
	SortAndIndex(snap)
	if got := sub.Children[0].Name; got != "Alpha" {
		t.Fatalf("first nested child = %q, want Alpha", got)
	}
	if space.ChannelCount != 2 {
		t.Fatalf("recursive channel count = %d, want 2", space.ChannelCount)
	}
}

func TestLimitSnapshotCapsEntries(t *testing.T) {
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space"}
	space.Children = []*Entry{
		{RoomID: "!one:test", Name: "One"},
		{RoomID: "!two:test", Name: "Two"},
	}
	snap := &Snapshot{Communities: []*Entry{space}}
	limitSnapshot(snap, 2)
	SortAndIndex(snap)
	if snap.Total != 2 {
		t.Fatalf("total = %d, want 2", snap.Total)
	}
	if len(space.Children) != 1 || space.Children[0].RoomID != id.RoomID("!one:test") {
		t.Fatalf("children = %+v", space.Children)
	}
}

func TestReadableSlugUsesFirstAdvertisedAliasThenName(t *testing.T) {
	aliased := &Entry{
		RoomID: "!aliased:test", Name: "Display Name", Kind: "space",
		Aliases: []id.RoomAlias{"#Kandru:test", "#other:test"},
	}
	named := &Entry{RoomID: "!named:test", Name: "Grüne  Community!", Kind: "space"}
	opaque := &Entry{RoomID: "!opaque:test", Kind: "space"}
	snap := &Snapshot{Communities: []*Entry{aliased, named, opaque}, Available: true}
	SortAndIndex(snap)
	if aliased.Slug != "kandru" {
		t.Fatalf("alias slug = %q, want kandru", aliased.Slug)
	}
	if named.Slug != "grüne-community" {
		t.Fatalf("name slug = %q", named.Slug)
	}
	if opaque.Slug != OpaqueID(opaque.RoomID) {
		t.Fatalf("opaque slug = %q", opaque.Slug)
	}
}

func TestDuplicateReadableNamesGetDeterministicSuffix(t *testing.T) {
	first := &Entry{RoomID: "!a:test", Name: "Garden", Kind: "space"}
	second := &Entry{RoomID: "!b:test", Name: "Garden", Kind: "space"}
	snap := &Snapshot{Communities: []*Entry{second, first}, Available: true}
	SortAndIndex(snap)
	if first.Slug != "garden" {
		t.Fatalf("first slug = %q", first.Slug)
	}
	if second.Slug != "garden-"+OpaqueID(second.RoomID) {
		t.Fatalf("second slug = %q", second.Slug)
	}
}

func TestPresenceExpirySchedulesRefreshBeforeDirectoryInterval(t *testing.T) {
	now := time.Now()
	svc := &Service{
		provider:    &staticProvider{},
		snap:        &Snapshot{Available: true, NextExpiry: now.Add(-time.Second)},
		lastSuccess: now,
	}
	settings := pb.Settings{DirectoryRefreshSeconds: 3600}
	if !svc.startRefresh(settings, true) {
		t.Fatal("expired call presence did not make refresh due")
	}
}

type staticProvider struct{}

func (*staticProvider) Build(context.Context) (*Snapshot, error) { return &Snapshot{}, nil }

func TestResolveIDsAliasesNamesAndSubspaces(t *testing.T) {
	root := &Entry{
		RoomID: "!root:test", Name: "Root", Kind: "space",
		Aliases: []id.RoomAlias{"#kandru:test", "#alternate:test"},
	}
	sub := &Entry{
		RoomID: "!sub:test", Name: "Nested Space", Kind: "space",
		Aliases: []id.RoomAlias{"#nested:test"},
	}
	channel := &Entry{RoomID: "!channel:test", Name: "General", Kind: "room"}
	sub.Children = []*Entry{channel}
	root.Children = []*Entry{sub}
	snap := &Snapshot{Communities: []*Entry{root}, Available: true}
	SortAndIndex(snap)

	for _, identifier := range []string{"kandru", "Kandru", "#kandru:test", string(root.RoomID), OpaqueID(root.RoomID), "Root"} {
		target, ok := Resolve(snap, identifier)
		if !ok || target.Community != root || target.Entry != root {
			t.Errorf("Resolve(%q) = %+v, %v", identifier, target, ok)
		}
	}
	for _, identifier := range []string{"nested", "#nested:test", string(sub.RoomID), OpaqueID(sub.RoomID), "Nested Space"} {
		target, ok := Resolve(snap, identifier)
		if !ok || target.Community != root || target.Entry != sub {
			t.Errorf("Resolve subspace %q = %+v, %v", identifier, target, ok)
		}
	}
	if _, ok := Resolve(snap, "general"); ok {
		t.Fatal("channel must not resolve to a standalone page")
	}
	if _, ok := Resolve(snap, "#alternate:test"); !ok {
		t.Fatal("alternate alias did not resolve")
	}
	snap.Available = false
	if _, ok := Resolve(snap, "kandru"); ok {
		t.Fatal("unavailable snapshot resolved")
	}
}

func TestSortAndIndexEnrichesAndIndexesStandaloneRooms(t *testing.T) {
	room := &Entry{RoomID: "!lobby:test", Name: "Lobby", Kind: pb.RoomTypeCall, Public: true}
	snap := &Snapshot{Rooms: []*Entry{room}, Available: true}
	SortAndIndex(snap)
	if room.Anchor != OpaqueID(room.RoomID) || room.MatrixURL == "" || room.Initial != "L" || room.IconClass != "fa-solid fa-phone" {
		t.Fatalf("standalone room not enriched: %+v", room)
	}
	if room.Slug != "" || room.ChannelCount != 0 {
		t.Fatalf("standalone room received community fields: %+v", room)
	}
	if snap.Total != 1 {
		t.Fatalf("total = %d, want 1", snap.Total)
	}
	if target, ok := snap.byOpaque[room.Anchor]; !ok || target.Entry != room || target.Community != nil {
		t.Fatalf("standalone room avatar index = %+v, %v", target, ok)
	}
}

func TestLimitSnapshotCountsStandaloneRooms(t *testing.T) {
	roomA := &Entry{RoomID: "!a:test", Name: "A", Kind: pb.RoomTypeRoom}
	roomB := &Entry{RoomID: "!b:test", Name: "B", Kind: pb.RoomTypeRoom}
	snap := &Snapshot{Rooms: []*Entry{roomA, roomB}}
	limitSnapshot(snap, 1)
	if len(snap.Rooms) != 1 || snap.Rooms[0] != roomA {
		t.Fatalf("limited rooms = %+v", snap.Rooms)
	}
}

func TestSortAndIndexUsesMatrixSpaceChildOrder(t *testing.T) {
	root := &Entry{
		RoomID: "!space:test", Name: "Space", Kind: pb.RoomTypeSpace,
		Children: []*Entry{
			{RoomID: "!unordered-b:test", Name: "Unordered B", Kind: pb.RoomTypeRoom},
			{RoomID: "!second:test", Name: "Second", Kind: pb.RoomTypeRoom, Order: "02"},
			{RoomID: "!first:test", Name: "First", Kind: pb.RoomTypeRoom, Order: "01"},
			{RoomID: "!unordered-a:test", Name: "Unordered A", Kind: pb.RoomTypeRoom},
			{RoomID: "!sub:test", Name: "Sub First", Kind: pb.RoomTypeSpace, Order: "00",
				Children: []*Entry{{RoomID: "!nested:test", Name: "Nested", Kind: pb.RoomTypeRoom}}},
		},
	}
	snap := &Snapshot{Communities: []*Entry{root}, Available: true}
	SortAndIndex(snap)
	want := []string{"Sub First", "First", "Second", "Unordered A", "Unordered B"}
	if len(root.Children) != len(want) {
		t.Fatalf("children = %+v", root.Children)
	}
	for i, name := range want {
		if root.Children[i].Name != name {
			t.Fatalf("child %d = %q, want %q", i, root.Children[i].Name, name)
		}
	}
	if root.Children[0].Order != "00" || root.Children[1].Order != "01" || root.Children[2].Order != "02" {
		t.Fatalf("orders not preserved: %+v", root.Children)
	}
}
