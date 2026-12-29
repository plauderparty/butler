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
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space", Listed: true}
	sub := &Entry{RoomID: "!sub:test", Name: "Sub", Kind: "space", Listed: true, ParentID: space.RoomID}
	sub.Children = []*Entry{
		{RoomID: "!b:test", Name: "Beta", Kind: "room", Listed: true, ParentID: sub.RoomID},
		{RoomID: "!a:test", Name: "Alpha", Kind: "room", Listed: true, ParentID: sub.RoomID},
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
	space := &Entry{RoomID: "!space:test", Name: "Space", Kind: "space", Listed: true}
	space.Children = []*Entry{
		{RoomID: "!one:test", Name: "One", Listed: true},
		{RoomID: "!two:test", Name: "Two", Listed: true},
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
		RoomID: "!aliased:test", Name: "Display Name", Kind: "space", Listed: true,
		Aliases: []id.RoomAlias{"#Kandru:test", "#other:test"},
	}
	named := &Entry{RoomID: "!named:test", Name: "Grüne  Community!", Kind: "space", Listed: true}
	opaque := &Entry{RoomID: "!opaque:test", Kind: "space", Listed: true}
	snap := &Snapshot{Communities: []*Entry{aliased, named, opaque}, Available: true}
	SortAndIndex(snap)
	if aliased.Slug != "kandru" {
		t.Fatalf("alias slug = %q, want kandru", aliased.Slug)
	}
	if named.Slug != "grüne-community" {
		t.Fatalf("name slug = %q", named.Slug)
	}
	if opaque.Slug != Slug(opaque.RoomID) {
		t.Fatalf("opaque slug = %q", opaque.Slug)
	}
}

func TestDuplicateReadableNamesGetDeterministicSuffix(t *testing.T) {
	first := &Entry{RoomID: "!a:test", Name: "Garden", Kind: "space", Listed: true}
	second := &Entry{RoomID: "!b:test", Name: "Garden", Kind: "space", Listed: true}
	snap := &Snapshot{Communities: []*Entry{second, first}, Available: true}
	SortAndIndex(snap)
	if first.Slug != "garden" {
		t.Fatalf("first slug = %q", first.Slug)
	}
	if second.Slug != "garden-"+Slug(second.RoomID) {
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
		RoomID: "!root:test", Name: "Root", Kind: "space", Listed: true,
		Aliases: []id.RoomAlias{"#kandru:test", "#alternate:test"},
	}
	sub := &Entry{
		RoomID: "!sub:test", Name: "Nested Space", Kind: "space", Listed: true, ParentID: root.RoomID,
		Aliases: []id.RoomAlias{"#nested:test"},
	}
	channel := &Entry{RoomID: "!channel:test", Name: "General", Kind: "room", Listed: true, ParentID: sub.RoomID}
	sub.Children = []*Entry{channel}
	root.Children = []*Entry{sub}
	snap := &Snapshot{Communities: []*Entry{root}, Available: true}
	SortAndIndex(snap)

	for _, identifier := range []string{"kandru", "Kandru", "#kandru:test", string(root.RoomID), Slug(root.RoomID), "Root"} {
		target, ok := Resolve(snap, identifier)
		if !ok || target.Community != root || target.Entry != root {
			t.Errorf("Resolve(%q) = %+v, %v", identifier, target, ok)
		}
	}
	for _, identifier := range []string{"nested", "#nested:test", string(sub.RoomID), Slug(sub.RoomID), "Nested Space"} {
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
