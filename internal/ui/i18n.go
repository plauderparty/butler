// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"fmt"
	"net/url"
	"strings"

	xlang "golang.org/x/text/language"
)

// locale is one of the languages supported by the public website.
type locale string

const (
	localeGerman  locale = "de"
	localeEnglish locale = "en"
)

const fallbackLocale = localeEnglish

type pluralMessage struct {
	one   string
	other string
}

type catalog struct {
	text   map[string]string
	plural map[string]pluralMessage
}

// localeDefinition is the single source of truth for a supported language:
// routing code, Accept-Language tag, chooser label, legal links and messages.
// The declaration order is also the language chooser order, matching
// Plauder.Party (German first, English second).
type localeDefinition struct {
	code       locale
	tag        xlang.Tag
	label      string
	imprintURL string
	privacyURL string
	catalog    catalog
}

var (
	englishCatalog = catalog{
		text: map[string]string{
			"meta.home.title":              "Butler · Public Matrix directory",
			"meta.home.description":        "Overview of active public Matrix communities and standalone rooms.",
			"meta.communities.title":       "Communities · Butler",
			"meta.communities.description": "Publicly listed Matrix communities with their spaces and channels.",
			"meta.rooms.title":             "Rooms · Butler",
			"meta.rooms.description":       "Public standalone Matrix rooms that are not part of a community.",
			"meta.status.title":            "Status · Butler",
			"meta.status.description":      "Public availability status of Butler.",
			"meta.notfound.title":          "Not found · Butler",
			"meta.notfound.description":    "The requested page could not be found.",
			"notfound.title":               "Not found",
			"notfound.community":           "This community is not published or no longer listed.",
			"notfound.page":                "This page does not exist or is outside the available page range.",
			"notfound.backHome":            "Back to overview",
			"notfound.backCommunities":     "Back to communities",
			"notfound.backRooms":           "Back to rooms",

			"nav.overview":    "Overview",
			"nav.communities": "Communities",
			"nav.rooms":       "Rooms",
			"nav.language":    "Language",
			"nav.siteHome":    "Butler home",
			"nav.primary":     "Primary navigation",
			"nav.skip":        "Skip to content",

			"status.operational":            "Operational",
			"status.degraded":               "Degraded",
			"status.title":                  "Status",
			"status.eyebrow":                "Public availability",
			"status.intro":                  "Current public availability of Butler.",
			"status.operationalMessage":     "Butler is operating normally.",
			"status.degradedMessage":        "Butler is currently degraded. Some functions may be unavailable.",
			"status.affectedTitle":          "Affected areas",
			"status.issue.matrixConnection": "Connection to the Matrix homeserver",
			"status.issue.sync":             "Synchronization with Matrix",
			"status.issue.encryption":       "Encrypted messaging",
			"status.issue.directory":        "Public directory",
			"status.privacyNote":            "For security and privacy, no further diagnostic details are published.",

			"home.eyebrow":             "Public Matrix directory",
			"home.welcome":             "Welcome to Butler",
			"home.intro":               "This is the website of Butler, our loyal bot for our Matrix infrastructure. Discover active communities and standalone public rooms from the directory.",
			"home.communities.eyebrow": "Communities",
			"home.communities.title":   "Most active communities",
			"home.communities.intro":   "Publicly listed communities ordered by member count.",
			"home.communities.viewAll": "All communities",
			"home.rooms.eyebrow":       "Rooms",
			"home.rooms.title":         "Most active rooms",
			"home.rooms.intro":         "Public standalone rooms ordered by member count.",
			"home.rooms.viewAll":       "All rooms",
			"directory.disabled":       "The public directory is disabled.",
			"directory.unavailable":    "Directory data is temporarily unavailable.",

			"communities.eyebrow": "Public directory",
			"communities.title":   "Communities",
			"communities.intro":   "Publicly listed Matrix Spaces with their subspaces and channels.",
			"communities.empty":   "No communities have been published yet.",
			"rooms.eyebrow":       "Public directory",
			"rooms.title":         "Rooms",
			"rooms.intro":         "Public standalone rooms that are not part of a Space.",
			"rooms.note":          "Rooms that belong to a community are listed on their community page.",
			"rooms.empty":         "No standalone public rooms have been published yet.",

			"footer.tagline":                "Our loyal bot for our Matrix infrastructure",
			"footer.pages":                  "Public pages",
			"footer.communities":            "Communities",
			"footer.noCommunities":          "No communities published yet.",
			"footer.communitiesUnavailable": "Communities are currently unavailable.",

			"legal.imprint": "Imprint",
			"legal.privacy": "Privacy",

			"breadcrumb.label":             "Breadcrumb",
			"card.viewCommunity":           "View community",
			"card.communityKind":           "Community",
			"card.roomKind":                "Room",
			"space.topicFallback":          "A published Matrix Space.",
			"room.topicFallback":           "A public Matrix room.",
			"community.eyebrow":            "Community overview",
			"community.noChannels":         "No channels are currently listed.",
			"community.listed":             "Listed",
			"community.publicLabel":        "Public",
			"community.visibility.listed":  "Listed in directory",
			"community.openInMatrix":       "Open in Matrix",
			"community.participantsLabel":  "People in call",
			"community.unnamedParticipant": "Unnamed participant",
			"community.unnamedSpace":       "Unnamed space",
			"community.unnamedChannel":     "Unnamed channel",
			"community.activityNote":       "Voice presence comes from MatrixRTC memberships in open call slots of channels Butler has joined and may be incomplete. Participants are shown by their room display name; call duration is calculated from their membership join time and refreshed in the browser. Manually listed channels may not be publicly joinable.",
			"community.channels.eyebrow":   "Directory",
			"community.channels.title":     "Channels & Spaces",
			"community.about.title":        "About this community",
			"community.info.members":       "Members",
			"community.info.channels":      "Listed channels",
			"community.info.calls":         "People in calls",
			"community.info.visibility":    "Visibility",
			"community.voice.title":        "Voice activity",
			"community.voice.intro":        "Channels with active Matrix call presence.",
			"community.voice.empty":        "No one is in a call right now.",

			"pagination.label":    "Pagination",
			"pagination.previous": "Previous",
			"pagination.next":     "Next",
			"pagination.page":     "Page %d of %d",
			"pagination.current":  "Current page",
			"pagination.goTo":     "Go to page %d",
		},
		plural: map[string]pluralMessage{
			"communities.count":          {one: "%d community", other: "%d communities"},
			"rooms.count":                {one: "%d room", other: "%d rooms"},
			"community.channelCount":     {one: "%d listed channel", other: "%d listed channels"},
			"community.memberCount":      {one: "%d member", other: "%d members"},
			"community.callCount":        {one: "%d person in call", other: "%d people in call"},
			"community.moreParticipants": {one: "%d more participant", other: "%d more participants"},
		},
	}

	germanCatalog = catalog{
		text: map[string]string{
			"meta.home.title":              "Butler · Öffentliches Matrix-Verzeichnis",
			"meta.home.description":        "Übersicht aktiver öffentlicher Matrix-Communities und eigenständiger Räume.",
			"meta.communities.title":       "Communities · Butler",
			"meta.communities.description": "Öffentlich gelistete Matrix-Communities mit ihren Spaces und Kanälen.",
			"meta.rooms.title":             "Räume · Butler",
			"meta.rooms.description":       "Öffentliche eigenständige Matrix-Räume, die nicht Teil einer Community sind.",
			"meta.status.title":            "Status · Butler",
			"meta.status.description":      "Öffentlicher Verfügbarkeitsstatus von Butler.",
			"meta.notfound.title":          "Nicht gefunden · Butler",
			"meta.notfound.description":    "Die angeforderte Seite wurde nicht gefunden.",
			"notfound.title":               "Nicht gefunden",
			"notfound.community":           "Diese Community ist nicht veröffentlicht oder nicht mehr gelistet.",
			"notfound.page":                "Diese Seite existiert nicht oder liegt außerhalb des verfügbaren Seitenbereichs.",
			"notfound.backHome":            "Zurück zur Übersicht",
			"notfound.backCommunities":     "Zurück zu den Communities",
			"notfound.backRooms":           "Zurück zu den Räumen",

			"nav.overview":    "Übersicht",
			"nav.communities": "Communities",
			"nav.rooms":       "Räume",
			"nav.language":    "Sprache",
			"nav.siteHome":    "Butler-Startseite",
			"nav.primary":     "Hauptnavigation",
			"nav.skip":        "Zum Inhalt springen",

			"status.operational":            "Betriebsbereit",
			"status.degraded":               "Beeinträchtigt",
			"status.title":                  "Status",
			"status.eyebrow":                "Öffentliche Verfügbarkeit",
			"status.intro":                  "Aktuelle öffentliche Verfügbarkeit von Butler.",
			"status.operationalMessage":     "Butler arbeitet normal.",
			"status.degradedMessage":        "Butler ist derzeit beeinträchtigt. Einige Funktionen sind möglicherweise nicht verfügbar.",
			"status.affectedTitle":          "Betroffene Bereiche",
			"status.issue.matrixConnection": "Verbindung zum Matrix-Homeserver",
			"status.issue.sync":             "Synchronisierung mit Matrix",
			"status.issue.encryption":       "Verschlüsselte Nachrichten",
			"status.issue.directory":        "Öffentliches Verzeichnis",
			"status.privacyNote":            "Aus Sicherheits- und Datenschutzgründen werden keine weiteren Diagnosedetails veröffentlicht.",

			"home.eyebrow":             "Öffentliches Matrix-Verzeichnis",
			"home.welcome":             "Willkommen bei Butler",
			"home.intro":               "Das ist die Website von Butler, unserem treuen Bot für unsere Matrix-Infrastruktur. Entdecke aktive Communities und eigenständige öffentliche Räume aus dem Verzeichnis.",
			"home.communities.eyebrow": "Communities",
			"home.communities.title":   "Aktivste Communities",
			"home.communities.intro":   "Öffentlich gelistete Communities, sortiert nach Mitgliederzahl.",
			"home.communities.viewAll": "Alle Communities",
			"home.rooms.eyebrow":       "Räume",
			"home.rooms.title":         "Aktivste Räume",
			"home.rooms.intro":         "Öffentliche eigenständige Räume, sortiert nach Mitgliederzahl.",
			"home.rooms.viewAll":       "Alle Räume",
			"directory.disabled":       "Das öffentliche Verzeichnis ist deaktiviert.",
			"directory.unavailable":    "Verzeichnisdaten sind vorübergehend nicht verfügbar.",

			"communities.eyebrow": "Öffentliches Verzeichnis",
			"communities.title":   "Communities",
			"communities.intro":   "Öffentlich gelistete Matrix-Spaces mit ihren Unterspaces und Kanälen.",
			"communities.empty":   "Es wurden noch keine Communities veröffentlicht.",
			"rooms.eyebrow":       "Öffentliches Verzeichnis",
			"rooms.title":         "Räume",
			"rooms.intro":         "Öffentliche eigenständige Räume, die nicht Teil eines Space sind.",
			"rooms.note":          "Räume, die zu einer Community gehören, werden auf deren Community-Seite gelistet.",
			"rooms.empty":         "Es wurden noch keine eigenständigen öffentlichen Räume veröffentlicht.",

			"footer.tagline":                "Unser treuer Bot für unsere Matrix-Infrastruktur",
			"footer.pages":                  "Öffentliche Seiten",
			"footer.communities":            "Communities",
			"footer.noCommunities":          "Noch keine Communities veröffentlicht.",
			"footer.communitiesUnavailable": "Communities sind derzeit nicht verfügbar.",

			"legal.imprint": "Impressum",
			"legal.privacy": "Datenschutz",

			"breadcrumb.label":             "Brotkrümelnavigation",
			"card.viewCommunity":           "Community ansehen",
			"card.communityKind":           "Community",
			"card.roomKind":                "Raum",
			"space.topicFallback":          "Ein veröffentlichter Matrix-Space.",
			"room.topicFallback":           "Ein öffentlicher Matrix-Raum.",
			"community.eyebrow":            "Community-Übersicht",
			"community.noChannels":         "Derzeit sind keine Kanäle gelistet.",
			"community.listed":             "Gelistet",
			"community.publicLabel":        "Öffentlich",
			"community.visibility.listed":  "Im Verzeichnis gelistet",
			"community.openInMatrix":       "In Matrix öffnen",
			"community.participantsLabel":  "Personen im Gespräch",
			"community.unnamedParticipant": "Unbenannte Person",
			"community.unnamedSpace":       "Unbenannter Space",
			"community.unnamedChannel":     "Unbenannter Kanal",
			"community.activityNote":       "Die Sprachpräsenz stammt aus MatrixRTC-Mitgliedschaften in offenen Anruf-Slots von Kanälen, denen Butler beigetreten ist, und kann unvollständig sein. Teilnehmende werden mit ihrem Raumnamen angezeigt; die Anrufdauer wird aus ihrem Beitrittszeitpunkt berechnet und im Browser aktualisiert. Manuell gelistete Kanäle sind möglicherweise nicht öffentlich beitretbar.",
			"community.channels.eyebrow":   "Verzeichnis",
			"community.channels.title":     "Kanäle & Spaces",
			"community.about.title":        "Über diese Community",
			"community.info.members":       "Mitglieder",
			"community.info.channels":      "Gelistete Kanäle",
			"community.info.calls":         "Personen im Gespräch",
			"community.info.visibility":    "Sichtbarkeit",
			"community.voice.title":        "Sprachaktivität",
			"community.voice.intro":        "Kanäle mit aktiver Matrix-Anrufspräsenz.",
			"community.voice.empty":        "Derzeit ist niemand im Gespräch.",

			"pagination.label":    "Seitennavigation",
			"pagination.previous": "Zurück",
			"pagination.next":     "Weiter",
			"pagination.page":     "Seite %d von %d",
			"pagination.current":  "Aktuelle Seite",
			"pagination.goTo":     "Zu Seite %d",
		},
		plural: map[string]pluralMessage{
			"communities.count":          {one: "%d Community", other: "%d Communities"},
			"rooms.count":                {one: "%d Raum", other: "%d Räume"},
			"community.channelCount":     {one: "%d gelisteter Kanal", other: "%d gelistete Kanäle"},
			"community.memberCount":      {one: "%d Mitglied", other: "%d Mitglieder"},
			"community.callCount":        {one: "%d Person im Gespräch", other: "%d Personen im Gespräch"},
			"community.moreParticipants": {one: "%d weitere Person", other: "%d weitere Personen"},
		},
	}

	localeDefinitions = []localeDefinition{
		{
			code:       localeGerman,
			tag:        xlang.German,
			label:      "Deutsch",
			imprintURL: "https://plauder.party/de/impressum.html",
			privacyURL: "https://plauder.party/de/datenschutz.html",
			catalog:    germanCatalog,
		},
		{
			code:       localeEnglish,
			tag:        xlang.English,
			label:      "English",
			imprintURL: "https://plauder.party/en/imprint.html",
			privacyURL: "https://plauder.party/en/privacy.html",
			catalog:    englishCatalog,
		},
	}

	localeByCode    = buildLocaleIndex(localeDefinitions)
	languageMatcher = buildLanguageMatcher(localeDefinitions)
)

func buildLocaleIndex(definitions []localeDefinition) map[locale]*localeDefinition {
	index := make(map[locale]*localeDefinition, len(definitions))
	for i := range definitions {
		index[definitions[i].code] = &definitions[i]
	}
	return index
}

func buildLanguageMatcher(definitions []localeDefinition) xlang.Matcher {
	tags := make([]xlang.Tag, len(definitions))
	for i := range definitions {
		tags[i] = definitions[i].tag
	}
	return xlang.NewMatcher(tags)
}

func localeDefinitionFor(loc locale) *localeDefinition {
	if def := localeByCode[loc]; def != nil {
		return def
	}
	return localeByCode[fallbackLocale]
}

// negotiateLocale chooses the best supported language from an Accept-Language
// header. Missing, invalid or unsupported preferences fall back to English.
func negotiateLocale(header string) locale {
	header = strings.TrimSpace(header)
	if header == "" {
		return fallbackLocale
	}
	tags, _, err := xlang.ParseAcceptLanguage(header)
	if err != nil || len(tags) == 0 {
		return fallbackLocale
	}
	_, index, confidence := languageMatcher.Match(tags...)
	if confidence == xlang.No || index < 0 || index >= len(localeDefinitions) {
		return fallbackLocale
	}
	return localeDefinitions[index].code
}

// localizer formats catalog messages for one locale. Missing messages fall back
// to English so a partial extension cannot break navigation or status text.
type localizer struct {
	definition *localeDefinition
	fallback   *localeDefinition
}

func localizerFor(loc locale) localizer {
	return localizer{
		definition: localeDefinitionFor(loc),
		fallback:   localeByCode[fallbackLocale],
	}
}

func (l localizer) T(key string, args ...any) string {
	message, ok := l.definition.catalog.text[key]
	if !ok {
		message, ok = l.fallback.catalog.text[key]
	}
	if !ok {
		return key
	}
	if len(args) == 0 {
		return message
	}
	return fmt.Sprintf(message, args...)
}

func (l localizer) P(key string, count int, args ...any) string {
	forms, ok := l.definition.catalog.plural[key]
	if !ok {
		forms, ok = l.fallback.catalog.plural[key]
	}
	if !ok {
		return key
	}
	message := forms.other
	if count == 1 {
		message = forms.one
	}
	return fmt.Sprintf(message, append([]any{count}, args...)...)
}

// URL builds an internal link in the given locale. The result keeps the
// language prefix for subsequent navigations, while query strings and
// fragments, such as #communities, are preserved.
func URL(loc locale, target string) string {
	if target == "" {
		target = "/"
	}
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.IsAbs() || parsed.Host != "" {
		return target
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	parsed.Path = "/" + string(loc) + parsed.Path
	return parsed.String()
}
