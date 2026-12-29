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
			"meta.home.title":           "Butler · Overview",
			"meta.home.description":     "Overview of published Matrix communities and Butler's public status.",
			"meta.status.title":         "Status · Butler",
			"meta.status.description":   "Public availability status of Butler.",
			"meta.notfound.title":       "Not found · Butler",
			"meta.notfound.description": "The requested page could not be found.",
			"notfound.title":            "Not found",

			"nav.overview":    "Overview",
			"nav.communities": "Communities",
			"nav.language":    "Language",
			"nav.siteHome":    "Butler home",

			"status.operational":            "Operational",
			"status.degraded":               "Degraded",
			"status.title":                  "Status",
			"status.intro":                  "Current public availability of Butler.",
			"status.operationalMessage":     "Butler is operating normally.",
			"status.degradedMessage":        "Butler is currently degraded. Some functions may be unavailable.",
			"status.affectedTitle":          "Affected areas",
			"status.issue.matrixConnection": "Connection to the Matrix homeserver",
			"status.issue.sync":             "Synchronization with Matrix",
			"status.issue.encryption":       "Encrypted messaging",
			"status.issue.directory":        "Public directory",
			"status.privacyNote":            "For security and privacy, no further diagnostic details are published.",

			"home.eyebrow":           "Public Matrix directory",
			"home.welcome":           "Welcome to Butler",
			"home.intro":             "This is the website of Butler, our loyal bot for our Matrix infrastructure. The overview lists communities that publish their Spaces in the public directory.",
			"home.overview":          "Overview",
			"home.overviewIntro":     "Active communities from the public directory.",
			"home.table.community":   "Community",
			"home.table.description": "Description",
			"home.table.channels":    "Channels",
			"home.table.members":     "Members",
			"home.table.inCall":      "In call",
			"home.empty.ready":       "No communities have been published yet.",
			"home.empty.disabled":    "The public directory is disabled.",
			"home.empty.unavailable": "Community data is temporarily unavailable.",

			"footer.tagline":                "Our loyal bot for our Matrix infrastructure",
			"footer.pages":                  "Public pages",
			"footer.communities":            "Communities",
			"footer.noCommunities":          "No communities published yet.",
			"footer.communitiesUnavailable": "Communities are currently unavailable.",

			"legal.imprint": "Imprint",
			"legal.privacy": "Privacy",

			"space.topicFallback":     "A published Matrix Space.",
			"community.channelsTitle": "Channels",
			"community.noChannels":    "No channels are currently listed.",
			"community.manual":        "manually listed",

			"room.topicFallback":       "A channel in a published Matrix Space.",
			"room.publicTitle":         "Public channel",
			"room.listedTitle":         "Listed channel",
			"room.publicDescription":   "This channel is publicly joinable, directly or through a public Space, and listed because its Space enabled the directory.",
			"room.listedDescription":   "This channel is not publicly joinable by default and was explicitly listed by the Space owner.",
			"room.openInMatrix":        "Open in Matrix",
			"room.activityTitle":       "Activity",
			"room.activityDescription": "Member count comes from Butler's verified room state. Call count is best-effort active m.call.member state, not a guarantee of audible participants.",
			"room.backTo":              "Back to %s",

			"kind.space": "Space",
			"kind.room":  "Channel",
			"kind.call":  "Voice / call",

			"notfound.community": "This community is not published or no longer listed.",
			"notfound.channel":   "This channel is not published or no longer listed.",
			"notfound.backHome":  "Back to overview",
		},
		plural: map[string]pluralMessage{
			"community.channelCount": {one: "%d listed channel", other: "%d listed channels"},
			"community.memberCount":  {one: "%d member", other: "%d members"},
			"community.callCount":    {one: "%d person in call", other: "%d people in call"},
		},
	}

	germanCatalog = catalog{
		text: map[string]string{
			"meta.home.title":           "Butler · Übersicht",
			"meta.home.description":     "Übersicht veröffentlichter Matrix-Communities und der öffentliche Status von Butler.",
			"meta.status.title":         "Status · Butler",
			"meta.status.description":   "Öffentlicher Verfügbarkeitsstatus von Butler.",
			"meta.notfound.title":       "Nicht gefunden · Butler",
			"meta.notfound.description": "Die angeforderte Seite wurde nicht gefunden.",
			"notfound.title":            "Nicht gefunden",

			"nav.overview":    "Übersicht",
			"nav.communities": "Communities",
			"nav.language":    "Sprache",
			"nav.siteHome":    "Butler-Startseite",

			"status.operational":            "Betriebsbereit",
			"status.degraded":               "Beeinträchtigt",
			"status.title":                  "Status",
			"status.intro":                  "Aktuelle öffentliche Verfügbarkeit von Butler.",
			"status.operationalMessage":     "Butler arbeitet normal.",
			"status.degradedMessage":        "Butler ist derzeit beeinträchtigt. Einige Funktionen sind möglicherweise nicht verfügbar.",
			"status.affectedTitle":          "Betroffene Bereiche",
			"status.issue.matrixConnection": "Verbindung zum Matrix-Homeserver",
			"status.issue.sync":             "Synchronisierung mit Matrix",
			"status.issue.encryption":       "Verschlüsselte Nachrichten",
			"status.issue.directory":        "Öffentliches Verzeichnis",
			"status.privacyNote":            "Aus Sicherheits- und Datenschutzgründen werden keine weiteren Diagnosedetails veröffentlicht.",

			"home.eyebrow":           "Öffentliches Matrix-Verzeichnis",
			"home.welcome":           "Willkommen bei Butler",
			"home.intro":             "Das ist die Website von Butler, unserem treuen Bot für unsere Matrix-Infrastruktur. In der Übersicht findest du Communities, die ihre Spaces im öffentlichen Verzeichnis veröffentlichen.",
			"home.overview":          "Übersicht",
			"home.overviewIntro":     "Aktive Communities im öffentlichen Verzeichnis.",
			"home.table.community":   "Community",
			"home.table.description": "Beschreibung",
			"home.table.channels":    "Kanäle",
			"home.table.members":     "Mitglieder",
			"home.table.inCall":      "Im Gespräch",
			"home.empty.ready":       "Es wurden noch keine Communities veröffentlicht.",
			"home.empty.disabled":    "Das öffentliche Verzeichnis ist deaktiviert.",
			"home.empty.unavailable": "Community-Daten sind vorübergehend nicht verfügbar.",

			"footer.tagline":                "Unser treuer Bot für unsere Matrix-Infrastruktur",
			"footer.pages":                  "Öffentliche Seiten",
			"footer.communities":            "Communities",
			"footer.noCommunities":          "Noch keine Communities veröffentlicht.",
			"footer.communitiesUnavailable": "Communities sind derzeit nicht verfügbar.",

			"legal.imprint": "Impressum",
			"legal.privacy": "Datenschutz",

			"space.topicFallback":     "Ein veröffentlichter Matrix-Space.",
			"community.channelsTitle": "Kanäle",
			"community.noChannels":    "Derzeit sind keine Kanäle gelistet.",
			"community.manual":        "manuell gelistet",

			"room.topicFallback":       "Ein Kanal in einem veröffentlichten Matrix-Space.",
			"room.publicTitle":         "Öffentlicher Kanal",
			"room.listedTitle":         "Gelisteter Kanal",
			"room.publicDescription":   "Dieser Kanal ist direkt oder über einen öffentlichen Space öffentlich beitretbar und gelistet, weil sein Space das Verzeichnis aktiviert hat.",
			"room.listedDescription":   "Dieser Kanal ist standardmäßig nicht öffentlich beitretbar und wurde vom Space-Eigentümer ausdrücklich gelistet.",
			"room.openInMatrix":        "In Matrix öffnen",
			"room.activityTitle":       "Aktivität",
			"room.activityDescription": "Die Mitgliederzahl stammt aus dem verifizierten Raumstatus von Butler. Die Anrufzahl basiert bestmöglich auf aktivem m.call.member-Status und garantiert keine hörbaren Teilnehmenden.",
			"room.backTo":              "Zurück zu %s",

			"kind.space": "Space",
			"kind.room":  "Kanal",
			"kind.call":  "Sprache / Anruf",

			"notfound.community": "Diese Community ist nicht veröffentlicht oder nicht mehr gelistet.",
			"notfound.channel":   "Dieser Kanal ist nicht veröffentlicht oder nicht mehr gelistet.",
			"notfound.backHome":  "Zurück zur Übersicht",
		},
		plural: map[string]pluralMessage{
			"community.channelCount": {one: "%d gelisteter Kanal", other: "%d gelistete Kanäle"},
			"community.memberCount":  {one: "%d Mitglied", other: "%d Mitglieder"},
			"community.callCount":    {one: "%d Person im Gespräch", other: "%d Personen im Gespräch"},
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
