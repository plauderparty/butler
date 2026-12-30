// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/publicsite"
	"github.com/plauderparty/butler/internal/testsupport"
)

type staticProvider struct {
	snap *publicsite.Snapshot
	err  error
}

func (p *staticProvider) Build(context.Context) (*publicsite.Snapshot, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.snap, nil
}

type websiteFixture struct {
	server  *Server
	site    *publicsite.Service
	bot     *matrix.Bot
	handler http.Handler
}

func newWebsiteFixture(t *testing.T, snap *publicsite.Snapshot, directoryEnabled bool, providerErr error) *websiteFixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = directoryEnabled
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	site := publicsite.New(fx.Bot, t.TempDir(), zerolog.Nop())
	if providerErr != nil {
		site.SetProvider(&staticProvider{err: providerErr})
	} else if snap != nil {
		site.SetProvider(&staticProvider{snap: snap})
	}
	if directoryEnabled {
		_ = site.Refresh(context.Background())
	}
	srv, err := NewServer(fx.Bot, site, "test", zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	pbRouter, err := apis.NewRouter(fx.App)
	if err != nil {
		t.Fatal(err)
	}
	srv.Register(&core.ServeEvent{App: fx.App, Router: pbRouter})
	mux, err := pbRouter.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return &websiteFixture{server: srv, site: site, bot: fx.Bot, handler: mux}
}

func (f *websiteFixture) get(t *testing.T, target string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func testSpace(roomID, name, topic string, members, calls, channels int) *publicsite.Entry {
	space := &publicsite.Entry{
		RoomID: id.RoomID(roomID), Name: name, Topic: topic, Kind: pb.RoomTypeSpace,
		Public: true, MemberCount: members, ActivePeople: calls,
	}
	for i := 0; i < channels; i++ {
		space.Children = append(space.Children, &publicsite.Entry{
			RoomID: id.RoomID(roomID + "-" + string(rune('a'+i))), Name: name + " channel",
			Kind: pb.RoomTypeRoom, Public: true,
		})
	}
	return space
}

func testRoom(roomID, name string, members, calls int) *publicsite.Entry {
	return &publicsite.Entry{
		RoomID: id.RoomID(roomID), Name: name, Kind: pb.RoomTypeRoom,
		Public: true, MemberCount: members, ActivePeople: calls,
	}
}

func beforeFooter(body string) string {
	if index := strings.Index(body, "<footer"); index >= 0 {
		return body[:index]
	}
	return body
}

func TestCatalogsAreComplete(t *testing.T) {
	english := localeByCode[localeEnglish].catalog
	german := localeByCode[localeGerman].catalog
	for key, value := range english.text {
		if value == "" {
			t.Errorf("empty English text for %q", key)
		}
		other, ok := german.text[key]
		if !ok {
			t.Errorf("missing German text for %q", key)
			continue
		}
		if other == "" {
			t.Errorf("empty German text for %q", key)
		}
	}
	for key := range german.text {
		if _, ok := english.text[key]; !ok {
			t.Errorf("missing English text for %q", key)
		}
	}
	for key, forms := range english.plural {
		if forms.one == "" || forms.other == "" {
			t.Errorf("incomplete English plural %q", key)
		}
		other, ok := german.plural[key]
		if !ok {
			t.Errorf("missing German plural for %q", key)
			continue
		}
		if other.one == "" || other.other == "" {
			t.Errorf("incomplete German plural for %q", key)
		}
	}
	for key := range german.plural {
		if _, ok := english.plural[key]; !ok {
			t.Errorf("missing English plural for %q", key)
		}
	}
}

func TestTemplateMessageKeysExist(t *testing.T) {
	callPattern := regexp.MustCompile(`\b(T|P)\s+"([^"]+)"`)
	templates, err := fs.Glob(embedded, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	english := localeByCode[localeEnglish].catalog
	for _, name := range templates {
		data, err := fs.ReadFile(embedded, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range callPattern.FindAllStringSubmatch(string(data), -1) {
			kind, key := match[1], match[2]
			var ok bool
			if kind == "P" {
				_, ok = english.plural[key]
			} else {
				_, ok = english.text[key]
			}
			if !ok {
				t.Errorf("%s references missing message %s %q", name, kind, key)
			}
		}
	}
}

func TestDynamicMessageKeysExist(t *testing.T) {
	english := localeByCode[localeEnglish].catalog
	keys := []string{
		"directory.disabled", "directory.unavailable",
		"communities.empty", "rooms.empty",
		"notfound.community", "notfound.page",
		"notfound.backHome", "notfound.backCommunities", "notfound.backRooms",
		"footer.noCommunities", "footer.communitiesUnavailable",
	}
	for _, key := range keys {
		if english.text[key] == "" {
			t.Errorf("missing dynamic message key %q", key)
		}
	}
}

func TestNegotiateLocale(t *testing.T) {
	cases := map[string]locale{
		"":                        localeEnglish,
		"de":                      localeGerman,
		"de-DE,de;q=0.9,en;q=0.8": localeGerman,
		"de-AT":                   localeGerman,
		"en-GB,en;q=0.9,de;q=0.8": localeEnglish,
		"fr-FR,fr;q=0.9,de;q=0.5": localeGerman,
		"fr-FR,fr;q=0.9":          localeEnglish,
		"de;q=0,en;q=0.5":         localeEnglish,
		"not a valid language":    localeEnglish,
	}
	for header, want := range cases {
		if got := negotiateLocale(header); got != want {
			t.Errorf("negotiateLocale(%q) = %q, want %q", header, got, want)
		}
	}
}

func TestEvaluatePublicStatus(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	healthy := healthInput{
		Now: now, StartedAt: now.Add(-time.Hour), LastSync: now.Add(-time.Minute),
		Connected: true, E2EEEnabled: true, EncryptionReady: true,
		DirectoryEnabled: true, DirectoryAvailable: true,
	}
	if got := evaluatePublicStatus(healthy); !got.Operational || len(got.Issues) != 0 {
		t.Fatalf("healthy status = %+v", got)
	}

	tests := []struct {
		name string
		edit func(*healthInput)
		want []statusIssue
	}{
		{"auth error", func(in *healthInput) { in.AuthError = true }, []statusIssue{issueMatrixConnection}},
		{"disconnected", func(in *healthInput) { in.Connected = false }, []statusIssue{issueMatrixConnection}},
		{"stale sync", func(in *healthInput) { in.LastSync = now.Add(-6 * time.Minute) }, []statusIssue{issueSync}},
		{"startup grace", func(in *healthInput) { in.LastSync = time.Time{}; in.StartedAt = now.Add(-time.Minute) }, nil},
		{"sync never completed", func(in *healthInput) { in.LastSync = time.Time{}; in.StartedAt = now.Add(-3 * time.Minute) }, []statusIssue{issueSync}},
		{"encryption", func(in *healthInput) { in.EncryptionReady = false }, []statusIssue{issueEncryption}},
		{"encryption disabled", func(in *healthInput) { in.E2EEEnabled = false; in.EncryptionReady = false }, nil},
		{"directory unavailable", func(in *healthInput) { in.DirectoryAvailable = false }, []statusIssue{issueDirectory}},
		{"directory disabled", func(in *healthInput) { in.DirectoryEnabled = false; in.DirectoryAvailable = false }, nil},
		{"multiple areas", func(in *healthInput) {
			in.Connected = false
			in.EncryptionReady = false
			in.DirectoryAvailable = false
		}, []statusIssue{issueMatrixConnection, issueEncryption, issueDirectory}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := healthy
			tc.edit(&input)
			got := evaluatePublicStatus(input)
			if got.Operational != (len(tc.want) == 0) {
				t.Fatalf("operational = %v, issues = %v", got.Operational, got.Issues)
			}
			if len(got.Issues) != len(tc.want) {
				t.Fatalf("issues = %v, want %v", got.Issues, tc.want)
			}
			for i := range tc.want {
				if got.Issues[i] != tc.want[i] {
					t.Errorf("issue %d = %q, want %q", i, got.Issues[i], tc.want[i])
				}
			}
		})
	}
}

func TestHomeDirectoryDisabledNeverRendersNotFound(t *testing.T) {
	f := newWebsiteFixture(t, nil, false, nil)

	de := f.get(t, "/", "Accept-Language", "de-DE,de;q=0.9,en;q=0.8")
	if de.Code != http.StatusOK {
		t.Fatalf("German home status = %d", de.Code)
	}
	body := de.Body.String()
	assertContains(t, body,
		`<html lang="de">`, "Willkommen bei Butler", "Übersicht",
		"Das öffentliche Verzeichnis ist deaktiviert.",
		"Unser treuer Bot für unsere Matrix-Infrastruktur",
		`href="/de/status"`, `href="https://plauder.party/de/impressum.html"`,
		`href="https://plauder.party/de/datenschutz.html"`, "Impressum", "Datenschutz",
	)
	assertNotContains(t, body,
		"Not found", "The public directory is disabled.", "Back to overview",
		"name=\"description\" content=\"Public status",
	)
	if got := de.Header().Get("Content-Language"); got != "de" {
		t.Errorf("Content-Language = %q", got)
	}
	if got := de.Header().Get("Vary"); got != "Accept-Language" {
		t.Errorf("Vary = %q", got)
	}
	if !strings.Contains(body, `<span class="language-current" lang="de" aria-current="true">Deutsch</span>`) {
		t.Error("German language should be active")
	}
	if !strings.Contains(body, `<a class="language-link" href="/en/" lang="en" hreflang="en">English</a>`) {
		t.Error("English language switch link missing")
	}

	en := f.get(t, "/", "Accept-Language", "fr-FR,fr;q=0.9")
	if en.Code != http.StatusOK || !strings.Contains(en.Body.String(), "Welcome to Butler") {
		t.Fatalf("English fallback failed: %d", en.Code)
	}
	assertContains(t, en.Body.String(),
		"The public directory is disabled.", `href="https://plauder.party/en/imprint.html"`,
		`href="https://plauder.party/en/privacy.html"`, "Imprint", "Privacy",
	)
	if got := en.Header().Get("Content-Language"); got != "en" {
		t.Errorf("English Content-Language = %q", got)
	}
}

func TestHomeListsTopThreeActiveCommunitiesAndRoomsAsCards(t *testing.T) {
	spaces := []*publicsite.Entry{
		testSpace("!small:test", "Small", "", 5, 0, 1),
		testSpace("!large:test", "Large", "Largest", 30, 2, 2),
		testSpace("!medium:test", "Medium", "Middle", 20, 3, 0),
		testSpace("!rising:test", "Rising", "Calls", 10, 9, 1),
	}
	rooms := []*publicsite.Entry{
		testRoom("!r1:test", "Lobby", 40, 1),
		testRoom("!r2:test", "Cafe", 12, 0),
		testRoom("!r3:test", "Studio", 25, 5),
		testRoom("!r4:test", "Quiet", 2, 0),
	}
	rooms[2].Public = false
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: spaces, Rooms: rooms}, true, nil)

	res := f.get(t, "/en/", "Accept-Language", "de-DE")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}
	body := res.Body.String()
	main := beforeFooter(body)
	assertContains(t, main,
		"Welcome to Butler", "Most active communities", "Most active rooms",
		"Welcome to Butler", `class="entry-card"`, `href="/en/communities/large"`,
		`href="/en/communities/medium"`, `href="/en/communities/rising"`,
		`href="https://matrix.to/#/!r1:test"`, `href="https://matrix.to/#/!r3:test"`,
		`href="https://matrix.to/#/!r2:test"`, "Open in Matrix", "View community",
		"Lobby", "Studio", "Cafe", "30 members", "2 listed channels",
		"2 people in call", "Listed",
	)
	assertOrder(t, main, []string{"Large", "Medium", "Rising"})
	assertOrder(t, main, []string{"Lobby", "Studio", "Cafe"})
	if strings.Contains(main, "Small") {
		t.Error("fourth community should not be in the home top three")
	}
	if strings.Contains(main, "Quiet") {
		t.Error("fourth room should not be in the home top three")
	}
	assertNotContains(t, main, "<table")

	footerAt := strings.Index(body, "<footer")
	if footerAt < 0 {
		t.Fatal("missing footer")
	}
	footer := body[footerAt:]
	assertContains(t, footer, "Large", "Medium", "Rising")
	for _, name := range []string{"Small", "Hidden"} {
		if strings.Contains(footer, name) {
			t.Errorf("footer should contain only the top three communities, found %s", name)
		}
	}
	if got := res.Header().Get("Content-Language"); got != "en" {
		t.Errorf("forced English page Content-Language = %q", got)
	}

	// The same unprefixed URL must not reuse a cached page for another language.
	de := f.get(t, "/", "Accept-Language", "de")
	en := f.get(t, "/", "Accept-Language", "en")
	if !strings.Contains(de.Body.String(), "Willkommen bei Butler") || !strings.Contains(en.Body.String(), "Welcome to Butler") {
		t.Error("language negotiation or cache isolation failed")
	}
}

func TestHomeEmptyAndUnavailableStates(t *testing.T) {
	empty := newWebsiteFixture(t, &publicsite.Snapshot{}, true, nil)
	res := empty.get(t, "/en/")
	assertContains(t, res.Body.String(),
		"No communities have been published yet.",
		"No standalone public rooms have been published yet.",
		"No communities published yet.",
	)
	if res.Code != http.StatusOK {
		t.Fatalf("empty home status = %d", res.Code)
	}

	unavailable := newWebsiteFixture(t, nil, true, errors.New("secret backend detail"))
	res = unavailable.get(t, "/en/")
	if res.Code != http.StatusOK {
		t.Fatalf("unavailable home status = %d", res.Code)
	}
	assertContains(t, res.Body.String(), "Directory data is temporarily unavailable.")
	assertNotContains(t, res.Body.String(), "secret backend detail", "The public directory is disabled.")
	for _, target := range []string{"/en/communities", "/en/rooms"} {
		page := unavailable.get(t, target)
		if page.Code != http.StatusOK {
			t.Fatalf("%s unavailable status = %d", target, page.Code)
		}
		assertContains(t, page.Body.String(), "Directory data is temporarily unavailable.")
		assertNotContains(t, page.Body.String(), "secret backend detail")
	}
}

func TestCommunitiesListPaginationAndInvalidPages(t *testing.T) {
	communities := make([]*publicsite.Entry, 0, 25)
	for i := 0; i < 25; i++ {
		communities = append(communities, testSpace(
			fmt.Sprintf("!space-%02d:test", i+1),
			fmt.Sprintf("Community %02d", i+1), "", 100-i, 0, 1,
		))
	}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: communities}, true, nil)

	first := f.get(t, "/en/communities")
	if first.Code != http.StatusOK {
		t.Fatalf("communities first page = %d", first.Code)
	}
	firstBody := first.Body.String()
	firstMain := beforeFooter(firstBody)
	assertContains(t, firstMain, "Communities", "25 communities",
		`href="/en/communities/community-01"`, `href="/en/communities/community-20"`,
		`class="pagination"`, `aria-label="Pagination"`, `rel="next"`,
		`href="/en/communities?page=2"`, `aria-current="page"`, `>1</span>`,
	)
	assertOrder(t, firstMain, []string{"Community 01", "Community 02", "Community 20"})
	assertNotContains(t, firstMain, "community-21", "Community 21")
	// Language switch on the first page keeps the canonical list URL.
	assertContains(t, firstBody, `href="/de/communities"`)
	// Exactly 20 entries never renders pagination controls.
	exact := make([]*publicsite.Entry, 0, 20)
	for i := 0; i < 20; i++ {
		exact = append(exact, testSpace(fmt.Sprintf("!exact-%02d:test", i), fmt.Sprintf("Exact %02d", i), "", i, 0, 0))
	}
	exactFixture := newWebsiteFixture(t, &publicsite.Snapshot{Communities: exact}, true, nil)
	exactBody := exactFixture.get(t, "/en/communities").Body.String()
	assertNotContains(t, exactBody, `class="pagination"`)

	second := f.get(t, "/en/communities?page=2")
	if second.Code != http.StatusOK {
		t.Fatalf("communities second page = %d", second.Code)
	}
	secondBody := second.Body.String()
	secondMain := beforeFooter(secondBody)
	assertContains(t, secondMain, "25 communities", `href="/en/communities/community-25"`,
		`rel="prev"`, `href="/en/communities"`, "Community 21", `aria-disabled="true"`,
		"Page 2 of 2",
	)
	assertNotContains(t, secondMain, "community-01", "Community 01")
	// Page query survives language switching and cache keys are page-specific.
	assertContains(t, secondBody, `href="/de/communities?page=2"`)
	if second.Header().Get("ETag") == first.Header().Get("ETag") {
		t.Error("paginated pages shared an ETag")
	}

	for _, target := range []string{
		"/en/communities?page=0",
		"/en/communities?page=-1",
		"/en/communities?page=01",
		"/en/communities?page=abc",
		"/en/communities?page=1&page=2",
		"/en/communities?page=3",
		"/en/communities?page=999999999999999999999999",
	} {
		res := f.get(t, target)
		if res.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404", target, res.Code)
			continue
		}
		assertContains(t, res.Body.String(),
			"This page does not exist or is outside the available page range.",
			`href="/en/communities"`, "Back to communities",
		)
		if got := res.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q", target, got)
		}
	}
	pageOne := f.get(t, "/en/communities?page=1")
	if pageOne.Code != http.StatusOK {
		t.Fatalf("explicit page=1 status = %d", pageOne.Code)
	}
	// Unknown query parameters do not affect the rendered page or defeat caching.
	extra := f.get(t, "/en/communities?page=2&utm_source=test")
	if extra.Code != http.StatusOK || extra.Header().Get("ETag") != second.Header().Get("ETag") {
		t.Errorf("extra query changed page output: %d %q vs %q", extra.Code, extra.Header().Get("ETag"), second.Header().Get("ETag"))
	}
	german := f.get(t, "/de/communities?page=2")
	assertContains(t, german.Body.String(),
		"Seite 2 von 2", `href="/en/communities?page=2"`,
	)
}

func TestRoomsListPaginationAndNoDetailPage(t *testing.T) {
	rooms := make([]*publicsite.Entry, 0, 21)
	for i := 0; i < 21; i++ {
		room := testRoom(fmt.Sprintf("!room-%02d:test", i+1), fmt.Sprintf("Room %02d", i+1), 100-i, 0)
		if i == 20 {
			room.Public = false
		}
		rooms = append(rooms, room)
	}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Rooms: rooms}, true, nil)

	first := f.get(t, "/en/rooms")
	if first.Code != http.StatusOK {
		t.Fatalf("rooms first page = %d", first.Code)
	}
	main := beforeFooter(first.Body.String())
	assertContains(t, main, "Rooms", "21 rooms", "Room 01", "Room 20",
		`href="https://matrix.to/#/!room-01:test"`, `rel="next"`, `href="/en/rooms?page=2"`,
		"Rooms that belong to a community are listed on their community page.",
	)
	assertNotContains(t, main, "Room 21")
	second := f.get(t, "/en/rooms?page=2")
	if second.Code != http.StatusOK {
		t.Fatalf("rooms second page = %d", second.Code)
	}
	secondMain := beforeFooter(second.Body.String())
	assertContains(t, secondMain, "Room 21", "Listed", `aria-disabled="true"`, "Page 2 of 2")
	assertNotContains(t, secondMain, `href="https://matrix.to/#/!room-01:test"`)
	for _, target := range []string{"/en/rooms/room-01", "/rooms/1", "/en/r/" + publicsite.OpaqueID("!room-01:test")} {
		if res := f.get(t, target); res.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404", target, res.Code)
		}
	}
	invalid := f.get(t, "/de/rooms?page=3")
	if invalid.Code != http.StatusNotFound {
		t.Fatalf("invalid rooms page = %d", invalid.Code)
	}
	assertContains(t, invalid.Body.String(), "Zurück zu den Räumen", `href="/de/rooms"`)
}

func TestStatusPageIsPublicSafe(t *testing.T) {
	f := newWebsiteFixture(t, &publicsite.Snapshot{}, false, nil)
	de := f.get(t, "/de/status")
	if de.Code != http.StatusOK {
		t.Fatalf("status page = %d", de.Code)
	}
	assertContains(t, de.Body.String(), `<html lang="de">`, "Beeinträchtigt", "Betroffene Bereiche",
		"Verbindung zum Matrix-Homeserver", "keine weiteren Diagnosedetails",
		`href="/en/status"`,
	)
	assertNotContains(t, de.Body.String(), "127.0.0.1", "http://", "auth", "error")

	en := f.get(t, "/status", "Accept-Language", "en")
	if en.Code != http.StatusOK {
		t.Fatalf("English status page = %d", en.Code)
	}
	assertContains(t, en.Body.String(), "Status", `href="/en/status"`, "Affected areas")
}

func TestCommunityPageUsesTSViewerLikeTreeAndSidebar(t *testing.T) {
	space := testSpace("!space:test", "Community", "A place for testing", 3, 2, 1)
	space.Aliases = []id.RoomAlias{"#community:test", "#alternate:test"}
	channel := space.Children[0]
	channel.Name = "Lounge"
	channel.Aliases = []id.RoomAlias{"#lounge:test"}
	channel.Participants = []publicsite.Participant{{Name: "Alice"}, {Name: ""}}
	space.Children = append(space.Children, &publicsite.Entry{
		RoomID: "!sub:test", Name: "Nested Space", Aliases: []id.RoomAlias{"#nested:test"},
		Kind: pb.RoomTypeSpace, Public: true,
		Children: []*publicsite.Entry{{
			RoomID: "!nested-channel:test", Name: "Nested Lounge", Kind: pb.RoomTypeRoom,
			Public: true, MemberCount: 2,
			Participants: []publicsite.Participant{{Name: "Bob"}},
		}},
	})
	space.Children = append(space.Children, &publicsite.Entry{
		RoomID: "!private-channel:test", Name: "Listed Only", Kind: pb.RoomTypeRoom,
		Public: false, MemberCount: 1,
	})
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)

	community := f.get(t, "/de/communities/community")
	if community.Code != http.StatusOK {
		t.Fatalf("community page = %d", community.Code)
	}
	body := community.Body.String()
	assertContains(t, body, `<html lang="de">`, `href="/de/"`, `href="/de/communities"`, "Übersicht",
		"Community", "A place for testing", "3 Mitglieder", "3 gelistete Kanäle",
		"2 Personen im Gespräch", "Öffentlich", "In Matrix öffnen",
		"Kanäle &amp; Spaces", "Über diese Community", "Sprachaktivität",
		"Lounge", "Alice", "Unbenannte Person", "Nested Space", "Nested Lounge", "Bob",
		"Listed Only", "Gelistet", `<details class="tree-space" open id="space-`,
		`id="channel-`, `aria-label="Personen im Gespräch"`,
		"Teilnehmende werden mit ihrem Raumnamen angezeigt",
	)
	assertNotContains(t, body, "Zurück zur Community", "Öffentlicher Kanal", ">"+string(space.RoomID)+"<")

	legacy := f.get(t, "/de/c/community")
	if legacy.Code != http.StatusNotFound {
		t.Errorf("legacy community route still exists: %d", legacy.Code)
	}
	oldRoomPage := f.get(t, "/de/r/"+publicsite.OpaqueID(channel.RoomID))
	if oldRoomPage.Code != http.StatusNotFound {
		t.Errorf("channel page route still exists: %d", oldRoomPage.Code)
	}

	opaque := f.get(t, "/de/communities/"+publicsite.OpaqueID(space.RoomID)+"?from=old")
	if opaque.Code != http.StatusFound {
		t.Fatalf("opaque ID status = %d", opaque.Code)
	}
	if got := opaque.Header().Get("Location"); got != "/de/communities/community?from=old" {
		t.Errorf("opaque ID redirect = %q", got)
	}
	alias := f.get(t, "/en/communities/%23alternate:test")
	if alias.Code != http.StatusFound || alias.Header().Get("Location") != "/en/communities/community" {
		t.Errorf("alternate alias = %d %q", alias.Code, alias.Header().Get("Location"))
	}
	unprefixed := f.get(t, "/communities/"+publicsite.OpaqueID(space.RoomID), "Accept-Language", "de")
	if unprefixed.Code != http.StatusFound || unprefixed.Header().Get("Location") != "/communities/community" {
		t.Errorf("unprefixed redirect = %d %q", unprefixed.Code, unprefixed.Header().Get("Location"))
	}
	rawID := f.get(t, "/en/communities/!space:test")
	if rawID.Code != http.StatusFound || rawID.Header().Get("Location") != "/en/communities/community" {
		t.Errorf("Matrix room ID redirect = %d %q", rawID.Code, rawID.Header().Get("Location"))
	}
	namespace := f.get(t, "/de/communities/nested")
	if namespace.Code != http.StatusFound {
		t.Fatalf("sub-Space identifier status = %d", namespace.Code)
	}
	if got := namespace.Header().Get("Location"); got != "/de/communities/community#space-"+publicsite.OpaqueID("!sub:test") {
		t.Errorf("sub-Space redirect = %q", got)
	}
	channelLink := f.get(t, "/en/communities/"+publicsite.OpaqueID(channel.RoomID))
	if channelLink.Code != http.StatusFound || channelLink.Header().Get("Location") != "/en/communities/community#channel-"+publicsite.OpaqueID(channel.RoomID) {
		t.Errorf("channel anchor redirect = %d %q", channelLink.Code, channelLink.Header().Get("Location"))
	}
	missing := f.get(t, "/en/communities/missing")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing community = %d", missing.Code)
	}
	assertContains(t, missing.Body.String(), "This community is not published or no longer listed.", "Back to communities", `href="/en/communities"`)
	assertNotContains(t, missing.Body.String(), "The public directory is disabled.")
}

func TestCommunityPageRendersLiveCallDuration(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	space := testSpace("!space:test", "Garden", "", 0, 1, 0)
	channel := &publicsite.Entry{
		RoomID: "!channel:test", Name: "Voice", Kind: pb.RoomTypeRoom, Public: true,
		Participants: []publicsite.Participant{
			{Name: "Alice", JoinedAt: now.Add(-90 * time.Minute)},
			{Name: "Bob", JoinedAt: now.Add(-30 * time.Second)},
		},
	}
	space.Children = []*publicsite.Entry{channel}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	body := f.get(t, "/en/communities/garden").Body.String()
	since := fmt.Sprintf(`data-since="%d"`, now.Add(-90*time.Minute).Unix())
	assertContains(t, body, `class="call-duration participant-duration"`, since,
		`/assets/js/call-duration.js?v=test`, "1h 30m", "Alice", "Bob",
	)
	script := f.get(t, "/assets/js/call-duration.js")
	if script.Code != http.StatusOK || !strings.Contains(script.Body.String(), "formatDuration") {
		t.Fatalf("call duration script = %d %q", script.Code, script.Body.String())
	}
	if got := formatCallDuration(25 * time.Hour); got != "1d 1h" {
		t.Fatalf("formatCallDuration(25h) = %q", got)
	}
	if got := formatCallDuration(59 * time.Second); got != "59s" {
		t.Fatalf("formatCallDuration(59s) = %q", got)
	}
}

func TestCommunityPageParticipantOverflowAndEmptyChannels(t *testing.T) {
	space := testSpace("!space:test", "Garden", "", 0, 0, 0)
	channel := &publicsite.Entry{RoomID: "!channel:test", Name: "Voice", Kind: pb.RoomTypeRoom, Public: true}
	for i := 1; i <= 10; i++ {
		channel.Participants = append(channel.Participants, publicsite.Participant{Name: fmt.Sprintf("Guest %02d", i)})
	}
	space.Children = []*publicsite.Entry{channel}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	body := beforeFooter(f.get(t, "/en/communities/garden").Body.String())
	assertContains(t, body, "Guest 01", "Guest 08", "2 more participants", "Guest 09", "Guest 10",
		`class="participant-more"`, "Voice", "Voice activity", "1 listed channel",
	)
	empty := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{
		testSpace("!empty:test", "Empty", "", 0, 0, 0),
	}}, true, nil)
	assertContains(t, empty.get(t, "/en/communities/empty").Body.String(),
		"No channels are currently listed.", "No one is in a call right now.",
	)
}

func TestUnicodeCommunitySlugAndTrailingSlashRedirects(t *testing.T) {
	space := testSpace("!unicode:test", "Grüne Community!", "", 1, 0, 0)
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	res := f.get(t, "/de/communities/gr%C3%BCne-community")
	if res.Code != http.StatusOK {
		t.Fatalf("unicode slug status = %d", res.Code)
	}
	assertContains(t, res.Body.String(), "Grüne Community!")
	slash := f.get(t, "/en/communities/gr%C3%BCne-community/?x=1")
	if slash.Code != http.StatusMovedPermanently || slash.Header().Get("Location") != "/en/communities/gr%C3%BCne-community?x=1" {
		t.Errorf("community trailing slash = %d %q", slash.Code, slash.Header().Get("Location"))
	}
	listSlash := f.get(t, "/de/communities/?page=2")
	if listSlash.Code != http.StatusMovedPermanently || listSlash.Header().Get("Location") != "/de/communities?page=2" {
		t.Errorf("list trailing slash = %d %q", listSlash.Code, listSlash.Header().Get("Location"))
	}
	roomsSlash := f.get(t, "/rooms/")
	if roomsSlash.Code != http.StatusMovedPermanently || roomsSlash.Header().Get("Location") != "/rooms" {
		t.Errorf("rooms trailing slash = %d %q", roomsSlash.Code, roomsSlash.Header().Get("Location"))
	}
}

func TestLanguagePrefixedRoutesAndRedirect(t *testing.T) {
	f := newWebsiteFixture(t, nil, false, nil)
	de := f.get(t, "/de/", "Accept-Language", "en")
	if !strings.Contains(de.Body.String(), "Willkommen bei Butler") {
		t.Fatal("/de/ did not force German")
	}
	en := f.get(t, "/en/", "Accept-Language", "de")
	if !strings.Contains(en.Body.String(), "Welcome to Butler") {
		t.Fatal("/en/ did not force English")
	}
	redirect := f.get(t, "/de?from=test")
	if redirect.Code != http.StatusMovedPermanently {
		t.Fatalf("/de status = %d", redirect.Code)
	}
	if got := redirect.Header().Get("Location"); got != "/de/?from=test" {
		t.Errorf("/de redirect = %q", got)
	}
}

func TestAssetsAndConditionalRequests(t *testing.T) {
	f := newWebsiteFixture(t, nil, false, nil)
	res := f.get(t, "/assets/css/site.css")
	if res.Code != http.StatusOK {
		t.Fatalf("asset status = %d", res.Code)
	}
	if !strings.HasPrefix(res.Header().Get("Content-Type"), "text/css") {
		t.Errorf("asset content type = %q", res.Header().Get("Content-Type"))
	}
	if res.Header().Get("Cache-Control") != "public, max-age=86400" {
		t.Errorf("asset cache control = %q", res.Header().Get("Cache-Control"))
	}
	etag := res.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing asset ETag")
	}
	conditional := f.get(t, "/assets/css/site.css", "If-None-Match", etag)
	if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 {
		t.Errorf("conditional asset = %d, body %d", conditional.Code, conditional.Body.Len())
	}
	missing := f.get(t, "/assets/does-not-exist.css")
	if missing.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d", missing.Code)
	}
}

func TestPageConditionalRequestAndCacheInvalidation(t *testing.T) {
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{testSpace("!a:test", "Alpha", "", 1, 0, 0)}}, true, nil)
	first := f.get(t, "/en/")
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") == "no-store" {
		t.Fatalf("page headers missing: %v", first.Header())
	}
	conditional := f.get(t, "/en/", "If-None-Match", etag)
	if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 {
		t.Errorf("conditional page = %d, body %d", conditional.Code, conditional.Body.Len())
	}
	f.server.Invalidate()
	again := f.get(t, "/en/")
	if again.Code != http.StatusOK || again.Body.Len() == 0 {
		t.Errorf("page after invalidation = %d", again.Code)
	}
}

func TestPaginationPageTwoIsCachedAndConditional(t *testing.T) {
	communities := make([]*publicsite.Entry, 0, 25)
	for i := 0; i < 25; i++ {
		communities = append(communities, testSpace(fmt.Sprintf("!space-%02d:test", i), fmt.Sprintf("C%02d", i), "", i, 0, 0))
	}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: communities}, true, nil)
	first := f.get(t, "/en/communities?page=2")
	if first.Code != http.StatusOK || first.Header().Get("Cache-Control") == "no-store" {
		t.Fatalf("page two not cacheable: %d %q", first.Code, first.Header().Get("Cache-Control"))
	}
	etag := first.Header().Get("ETag")
	second := f.get(t, "/en/communities?page=2&utm=ignored", "If-None-Match", etag)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("conditional paginated page = %d, body %d", second.Code, second.Body.Len())
	}
	if etag == "" {
		t.Fatal("missing paginated ETag")
	}
}

func TestRankingUsesMemberCountOnly(t *testing.T) {
	entries := []*publicsite.Entry{
		{RoomID: "!z:test", Name: "Zulu", MemberCount: 10, ActivePeople: 99},
		{RoomID: "!a:test", Name: "Alpha", MemberCount: 10, ActivePeople: 0},
		{RoomID: "!b:test", Name: "Beta", MemberCount: 20, ActivePeople: 1},
	}
	snap := &publicsite.Snapshot{Available: true, Communities: entries}
	ranked := rankedCommunities(snap)
	want := []string{"Beta", "Alpha", "Zulu"}
	for i, name := range want {
		if ranked[i].Name != name {
			t.Fatalf("ranked[%d] = %q, want %q (all=%v)", i, ranked[i].Name, name, ranked)
		}
	}
	if entries[0].Name != "Zulu" {
		t.Fatal("ranking mutated the snapshot slice")
	}
}

func assertContains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, fragment := range want {
		if !strings.Contains(body, fragment) {
			t.Errorf("page does not contain %q", fragment)
		}
	}
}

func assertNotContains(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, fragment := range unwanted {
		if strings.Contains(body, fragment) {
			t.Errorf("page unexpectedly contains %q", fragment)
		}
	}
}

func assertOrder(t *testing.T, body string, values []string) {
	t.Helper()
	last := -1
	for _, value := range values {
		index := strings.Index(body, value)
		if index < 0 {
			t.Errorf("missing %q", value)
			continue
		}
		if index < last {
			t.Errorf("%q is out of order", value)
		}
		last = index
	}
}

func TestCommunityPagePreservesMatrixSpaceOrder(t *testing.T) {
	space := testSpace("!space:test", "Community", "", 0, 0, 0)
	space.Children = []*publicsite.Entry{
		{RoomID: "!alpha:test", Name: "Alpha", Kind: pb.RoomTypeRoom, Public: true, Order: "02"},
		{RoomID: "!other:test", Name: "Other", Kind: pb.RoomTypeRoom, Public: true},
		{RoomID: "!zulu:test", Name: "Zulu", Kind: pb.RoomTypeRoom, Public: true, Order: "01"},
	}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)
	body := beforeFooter(f.get(t, "/en/communities/community").Body.String())
	assertOrder(t, body, []string{"Zulu", "Alpha", "Other"})
}
