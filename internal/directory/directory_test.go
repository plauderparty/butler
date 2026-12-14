// SPDX-License-Identifier: GPL-3.0-or-later

package directory

import (
	"testing"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestEntryFromPublicKinds(t *testing.T) {
	space := entryFromPublic("!space:example.org", &mautrix.PublicRoomInfo{
		RoomID: "!space:example.org", Name: "Space", RoomType: event.RoomTypeSpace,
	}, nil)
	if space.Kind != pb.RoomTypeSpace {
		t.Fatalf("space kind = %q", space.Kind)
	}
	call := entryFromPublic("!call:example.org", &mautrix.PublicRoomInfo{
		RoomID: "!call:example.org", Name: "Call", RoomType: "org.matrix.msc3417.call",
	}, nil)
	if call.Kind != pb.RoomTypeCall {
		t.Fatalf("call kind = %q", call.Kind)
	}
}

func TestSlugIsStableAndOpaque(t *testing.T) {
	a := Slug("!room:example.org")
	b := Slug("!room:example.org")
	if a != b || len(a) != 16 {
		t.Fatalf("slug = %q / %q", a, b)
	}
	if Slug("!other:example.org") == a {
		t.Fatal("different rooms must have different slugs")
	}
}

func TestMatrixLinkPrefersAlias(t *testing.T) {
	link := MatrixToLink(id.RoomID("!room:example.org"), id.RoomAlias("#welcome:example.org"))
	if link != "https://matrix.to/#/#welcome:example.org" {
		t.Fatalf("link = %q", link)
	}
}

func TestSameServer(t *testing.T) {
	if !sameServer("!room:example.org", "@butler:example.org") {
		t.Fatal("same server should match")
	}
	if sameServer("!room:other.org", "@butler:example.org") {
		t.Fatal("different servers must not match")
	}
}
