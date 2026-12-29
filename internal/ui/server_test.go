// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"context"
	"errors"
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
			t.Errorf("incomplete German plural %q", key)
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
	assertContains(t, de.Body.String(),
		`<html lang="de">`, "Willkommen bei Butler", "Übersicht",
		"Das öffentliche Verzeichnis ist deaktiviert.",
		"Unser treuer Bot für unsere Matrix-Infrastruktur",
		`href="/de/status"`, `href="https://plauder.party/de/impressum.html"`,
		`href="https://plauder.party/de/datenschutz.html"`, "Impressum", "Datenschutz",
	)
	assertNotContains(t, de.Body.String(),
		"Not found", "The public directory is disabled.", "Back to status",
		"A public window into this Matrix community",
		"Only Spaces explicitly published by their owner", "name=\"description\" content=\"Public status",
	)
	if got := de.Header().Get("Content-Language"); got != "de" {
		t.Errorf("Content-Language = %q", got)
	}
	if got := de.Header().Get("Vary"); got != "Accept-Language" {
		t.Errorf("Vary = %q", got)
	}
	if !strings.Contains(de.Body.String(), `<span class="text-primary font-semibold" lang="de" aria-current="true">Deutsch</span>`) {
		t.Error("German language should be active")
	}
	if !strings.Contains(de.Body.String(), `<a class="text-body hover:text-primary" href="/en/" lang="en" hreflang="en">English</a>`) {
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

func TestHomeListsActiveCommunitiesAndFooterTopThree(t *testing.T) {
	spaces := []*publicsite.Entry{
		testSpace("!small:test", "Small", "", 5, 0, 1),
		testSpace("!large:test", "Large", "Largest", 30, 2, 2),
		testSpace("!medium:test", "Medium", "Middle", 20, 3, 0),
		testSpace("!rising:test", "Rising", "Calls", 10, 9, 1),
	}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: spaces}, true, nil)

	res := f.get(t, "/en/", "Accept-Language", "de-DE")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}
	body := res.Body.String()
	assertContains(t, body, "Welcome to Butler", "<h2", "Overview", "<table", ">Community</th>",
		">Members</th>", ">In call</th>", "Large", "Medium", "Rising", "Small", `href="/en/c/large"`,
		`href="/en/c/rising"`)
	if strings.Contains(body, "Hidden") {
		t.Error("unlisted Space leaked to public table")
	}
	footerAt := strings.Index(body, "<footer")
	if footerAt < 0 {
		t.Fatal("missing footer")
	}
	tablePart, footerPart := body[:footerAt], body[footerAt:]
	assertOrder(t, tablePart, []string{"Large", "Medium", "Rising", "Small"})
	assertContains(t, footerPart, "Large", "Medium", "Rising")
	for _, name := range []string{"Small", "Hidden"} {
		if strings.Contains(footerPart, name) {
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
	assertContains(t, res.Body.String(), "No communities have been published yet.", "No communities published yet.")
	if res.Code != http.StatusOK {
		t.Fatalf("empty home status = %d", res.Code)
	}

	unavailable := newWebsiteFixture(t, nil, true, errors.New("secret backend detail"))
	res = unavailable.get(t, "/en/")
	if res.Code != http.StatusOK {
		t.Fatalf("unavailable home status = %d", res.Code)
	}
	assertContains(t, res.Body.String(), "Community data is temporarily unavailable.", "Communities are currently unavailable.")
	assertNotContains(t, res.Body.String(), "secret backend detail", "The public directory is disabled.")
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

func TestCommunityPageIsTheOnlyPageAndHasCompactNestedTree(t *testing.T) {
	space := testSpace("!space:test", "Community", "Topic", 3, 1, 1)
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
			Public: true,
		}},
	})
	f := newWebsiteFixture(t, &publicsite.Snapshot{Communities: []*publicsite.Entry{space}}, true, nil)

	community := f.get(t, "/de/c/community")
	if community.Code != http.StatusOK {
		t.Fatalf("community page = %d", community.Code)
	}
	body := community.Body.String()
	assertContains(t, body, `<html lang="de">`, `href="/de/"`, "Übersicht", "Community",
		"2 gelistete Kanäle", "2 Personen im Gespräch", "Lounge", "Alice", "Unbenannte Person",
		"Nested Space", "Nested Lounge", `<details class="community-space" open id="space-`,
		`id="channel-`, "In Matrix öffnen", "Teilnehmende werden mit ihrem Raumnamen angezeigt",
	)
	assertNotContains(t, body, "Zurück zu Community", "Öffentlicher Kanal", string(space.RoomID)+`"`)

	legacy := f.get(t, "/de/c/"+publicsite.OpaqueID(space.RoomID)+"?from=old")
	if legacy.Code != http.StatusFound {
		t.Fatalf("opaque ID status = %d", legacy.Code)
	}
	if got := legacy.Header().Get("Location"); got != "/de/c/community?from=old" {
		t.Errorf("opaque ID redirect = %q", got)
	}
	alias := f.get(t, "/en/c/%23alternate:test")
	if alias.Code != http.StatusFound || alias.Header().Get("Location") != "/en/c/community" {
		t.Errorf("alternate alias = %d %q", alias.Code, alias.Header().Get("Location"))
	}
	unprefixed := f.get(t, "/c/"+publicsite.OpaqueID(space.RoomID), "Accept-Language", "de")
	if unprefixed.Code != http.StatusFound || unprefixed.Header().Get("Location") != "/c/community" {
		t.Errorf("unprefixed redirect = %d %q", unprefixed.Code, unprefixed.Header().Get("Location"))
	}
	rawID := f.get(t, "/en/c/!space:test")
	if rawID.Code != http.StatusFound || rawID.Header().Get("Location") != "/en/c/community" {
		t.Errorf("Matrix room ID redirect = %d %q", rawID.Code, rawID.Header().Get("Location"))
	}
	namespace := f.get(t, "/de/c/nested")
	if namespace.Code != http.StatusFound {
		t.Fatalf("sub-Space identifier status = %d", namespace.Code)
	}
	if got := namespace.Header().Get("Location"); got != "/de/c/community#space-"+publicsite.OpaqueID("!sub:test") {
		t.Errorf("sub-Space redirect = %q", got)
	}
	roomPage := f.get(t, "/de/r/"+publicsite.OpaqueID(channel.RoomID))
	if roomPage.Code != http.StatusNotFound {
		t.Errorf("channel page route still exists: %d", roomPage.Code)
	}

	missing := f.get(t, "/en/c/missing")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing community = %d", missing.Code)
	}
	assertContains(t, missing.Body.String(), "This community is not published or no longer listed.", "Back to overview", `href="/en/"`)
	assertNotContains(t, missing.Body.String(), "Back to status", "The public directory is disabled.")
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

func TestHomeListsStandalonePublicRooms(t *testing.T) {
	room := &publicsite.Entry{RoomID: "!lobby:test", Name: "Lobby", Kind: pb.RoomTypeRoom, Public: true, MemberCount: 4, ActivePeople: 1}
	f := newWebsiteFixture(t, &publicsite.Snapshot{Rooms: []*publicsite.Entry{room}}, true, nil)
	res := f.get(t, "/en/")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}
	body := res.Body.String()
	assertContains(t, body, "Public rooms", "Lobby", `href="https://matrix.to/#/!lobby:test"`)
}
