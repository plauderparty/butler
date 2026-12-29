// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/plauderparty/butler/internal/publicsite"
)

func TestPublicPagesRenderRoomAvatarsWithTypeBadge(t *testing.T) {
	space := testSpace("!space:test", "Garden", "A garden", 5, 0, 1)
	snap := &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}
	fx := newWebsiteFixture(t, snap, true, nil)
	current := fx.site.Current()
	if current == nil || len(current.Communities) != 1 || len(current.Communities[0].Children) != 1 {
		t.Fatal("fixture snapshot missing")
	}
	group := current.Communities[0]
	channel := group.Children[0]
	group.AvatarURL = "/avatars/0123456789ab/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png"
	channel.AvatarURL = "/avatars/abcdefabcdef/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.png"
	fx.server.Invalidate()

	home := fx.get(t, "/")
	if home.Code != http.StatusOK {
		t.Fatalf("home status = %d", home.Code)
	}
	body := home.Body.String()
	if !strings.Contains(body, `src="`+group.AvatarURL+`"`) || !strings.Contains(body, "entry-avatar-badge") {
		t.Fatalf("home did not render the space avatar with a type badge: %s", body)
	}

	community := fx.get(t, "/c/garden")
	if community.Code != http.StatusOK {
		t.Fatalf("community status = %d", community.Code)
	}
	body = community.Body.String()
	for _, want := range []string{group.AvatarURL, channel.AvatarURL, `class="entry-avatar-badge entry-avatar-badge-lg"`, `class="entry-avatar-badge"`} {
		if !strings.Contains(body, want) {
			t.Errorf("community page missing %q", want)
		}
	}
}

func TestPublicPagesKeepFallbackWhenAvatarIsUnavailable(t *testing.T) {
	space := testSpace("!space:test", "Garden", "A garden", 5, 0, 1)
	fx := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	home := fx.get(t, "/")
	if strings.Contains(home.Body.String(), "entry-avatar") {
		t.Fatal("home rendered an avatar wrapper without an avatar")
	}
	community := fx.get(t, "/c/garden")
	if strings.Contains(community.Body.String(), "entry-avatar") {
		t.Fatal("community rendered an avatar wrapper without an avatar")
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
