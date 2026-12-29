// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/plauderparty/butler/internal/publicsite"
)

func TestPublicPagesRenderAvatarsWithTypeBadge(t *testing.T) {
	space := testSpace("!space:test", "Garden", "A garden", 5, 0, 1)
	room := testRoom("!room:test", "Lobby", 4, 0)
	snap := &publicsite.Snapshot{Communities: []*publicsite.Entry{space}, Rooms: []*publicsite.Entry{room}}
	fx := newWebsiteFixture(t, snap, true, nil)
	current := fx.site.Current()
	if current == nil || len(current.Communities) != 1 || len(current.Communities[0].Children) != 1 || len(current.Rooms) != 1 {
		t.Fatal("fixture snapshot missing")
	}
	group := current.Communities[0]
	channel := group.Children[0]
	standalone := current.Rooms[0]
	group.AvatarURL = "/avatars/0123456789ab/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png"
	channel.AvatarURL = "/avatars/abcdefabcdef/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"
	standalone.AvatarURL = "/avatars/fedcbafedcba/cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc.png"
	fx.server.Invalidate()

	home := fx.get(t, "/")
	if home.Code != http.StatusOK {
		t.Fatalf("home status = %d", home.Code)
	}
	homeBody := home.Body.String()
	for _, want := range []string{group.AvatarURL, standalone.AvatarURL, "entry-avatar-badge", `src="` + group.AvatarURL + `"`} {
		if !strings.Contains(homeBody, want) {
			t.Errorf("home missing %q", want)
		}
	}

	community := fx.get(t, "/en/communities/garden")
	if community.Code != http.StatusOK {
		t.Fatalf("community status = %d", community.Code)
	}
	communityBody := community.Body.String()
	for _, want := range []string{group.AvatarURL, channel.AvatarURL, "entry-avatar-badge"} {
		if !strings.Contains(communityBody, want) {
			t.Errorf("community page missing %q", want)
		}
	}

	rooms := fx.get(t, "/en/rooms")
	if rooms.Code != http.StatusOK {
		t.Fatalf("rooms status = %d", rooms.Code)
	}
	if !strings.Contains(rooms.Body.String(), standalone.AvatarURL) {
		t.Errorf("rooms page missing standalone avatar %q", standalone.AvatarURL)
	}
}

func TestPublicPagesKeepFallbackWhenAvatarIsUnavailable(t *testing.T) {
	space := testSpace("!space:test", "Garden", "A garden", 5, 0, 1)
	room := testRoom("!room:test", "Lobby", 4, 0)
	fx := newWebsiteFixture(t, &publicsite.Snapshot{
		Communities: []*publicsite.Entry{space},
		Rooms:       []*publicsite.Entry{room},
	}, true, nil)
	home := fx.get(t, "/")
	if home.Code != http.StatusOK {
		t.Fatalf("home status = %d", home.Code)
	}
	homeBody := home.Body.String()
	for _, want := range []string{"entry-avatar-fallback", "entry-avatar-badge", ">G<", ">L<"} {
		if !strings.Contains(homeBody, want) {
			t.Errorf("home fallback missing %q", want)
		}
	}
	if strings.Contains(homeBody, "entry-avatar-image") {
		t.Fatal("home rendered an avatar image without cached media")
	}

	community := fx.get(t, "/en/communities/garden")
	if community.Code != http.StatusOK {
		t.Fatalf("community status = %d", community.Code)
	}
	if !strings.Contains(community.Body.String(), "entry-avatar-fallback") {
		t.Fatal("community did not render fallback avatar")
	}
	if strings.Contains(community.Body.String(), "entry-avatar-image") {
		t.Fatal("community rendered an avatar image without cached media")
	}
}

func TestAvatarRouteDoesNotServeUnknownImages(t *testing.T) {
	space := testSpace("!space:test", "Garden", "A garden", 5, 0, 1)
	fx := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	response := fx.get(t, "/avatars/0123456789ab/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png")
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown avatar status = %d, want 404", response.Code)
	}
}
