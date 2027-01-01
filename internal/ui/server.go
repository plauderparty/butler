// SPDX-License-Identifier: GPL-3.0-or-later

// Package ui renders the optional read-only public directory. It contains no
// write endpoints and only reads the cached publicsite snapshot.
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/publicsite"
)

//go:embed templates/*.html assets
var embedded embed.FS

const (
	pathHome        = "/"
	pathStatus      = "/status"
	pathCommunities = "/communities"
	pathRooms       = "/rooms"

	pageCacheTTL    = 10 * time.Second
	pageCacheStale  = 30 * time.Second
	localeEventKey  = "ui.locale"
	htmlContentType = "text/html; charset=utf-8"
	robotsTxt       = "User-agent: *\nAllow: /\nDisallow: /_\nDisallow: /api/\n"
	contentSecurity = "default-src 'self'; img-src 'self' https: data:; style-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

type cachedPage struct {
	body         []byte
	etag         string
	expires      time.Time
	maxAge       time.Duration
	language     string
	responseCode int
}

type assetMeta struct {
	etag        string
	contentType string
}

const snapshotEventKey = "ui.snapshot"

type pageContext struct {
	locale           locale
	snapshot         *publicsite.Snapshot
	communities      []*publicsite.Entry
	rooms            []*publicsite.Entry
	directoryState   directoryState
	directoryEnabled bool
	path             string
	query            string
	section          string
}

type Server struct {
	bot       *matrix.Bot
	site      *publicsite.Service
	version   string
	log       zerolog.Logger
	templates map[locale]*template.Template
	assetsFS  fs.FS
	assets    map[string]assetMeta

	mu    sync.Mutex
	cache map[string]cachedPage
}

func NewServer(bot *matrix.Bot, site *publicsite.Service, version string, log zerolog.Logger) (*Server, error) {
	templates, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	assetsFS, err := fs.Sub(embedded, "assets")
	if err != nil {
		return nil, fmt.Errorf("public assets: %w", err)
	}
	assets, err := indexAssets(assetsFS)
	if err != nil {
		return nil, err
	}
	return &Server{
		bot: bot, site: site, version: version,
		log:       log.With().Str("component", "ui").Logger(),
		templates: templates, assetsFS: assetsFS, assets: assets,
		cache: make(map[string]cachedPage),
	}, nil
}

func parseTemplates() (map[locale]*template.Template, error) {
	out := make(map[locale]*template.Template, len(localeDefinitions))
	for i := range localeDefinitions {
		loc := localeDefinitions[i].code
		locz := localizerFor(loc)
		funcs := template.FuncMap{
			"T":   locz.T,
			"P":   locz.P,
			"URL": func(target string) string { return URL(loc, target) },
		}
		tmpl, err := template.New("base").Funcs(funcs).ParseFS(embedded, "templates/*.html")
		if err != nil {
			return nil, fmt.Errorf("parse public templates (%s): %w", loc, err)
		}
		out[loc] = tmpl
	}
	return out, nil
}

func indexAssets(fsys fs.FS) (map[string]assetMeta, error) {
	out := make(map[string]assetMeta)
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		contentType := mime.TypeByExtension(path.Ext(name))
		if contentType == "" {
			contentType = http.DetectContentType(data)
		}
		switch path.Ext(name) {
		case ".woff2":
			contentType = "font/woff2"
		case ".webp":
			contentType = "image/webp"
		}
		sum := sha256.Sum256(data)
		out[name] = assetMeta{
			etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
			contentType: contentType,
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("index public assets: %w", err)
	}
	return out, nil
}

type routeDefinition struct {
	pattern string
	handler func(*core.RequestEvent) error
}

func (s *Server) Register(e *core.ServeEvent) {
	routes := []routeDefinition{
		{pattern: pathHome + "{$}", handler: s.handleHome},
		{pattern: pathStatus, handler: s.handleStatus},
		{pattern: pathCommunities, handler: s.handleCommunities},
		{pattern: pathCommunities + "/{$}", handler: s.redirectWithoutTrailingSlash},
		{pattern: pathCommunities + "/{slug}", handler: s.handleCommunity},
		{pattern: pathCommunities + "/{slug}/{$}", handler: s.redirectWithoutTrailingSlash},
		{pattern: pathRooms, handler: s.handleRooms},
		{pattern: pathRooms + "/{$}", handler: s.redirectWithoutTrailingSlash},
	}

	for i := range localeDefinitions {
		loc := localeDefinitions[i].code
		prefix := "/" + string(loc)
		group := e.Router.Group(prefix)
		group.BindFunc(s.fixedLocaleMiddleware(loc))
		for _, route := range routes {
			group.GET(route.pattern, route.handler)
		}
		e.Router.GET(prefix, func(re *core.RequestEvent) error {
			target := prefix + "/"
			if query := re.Request.URL.RawQuery; query != "" {
				target += "?" + query
			}
			return re.Redirect(http.StatusMovedPermanently, target)
		})
	}

	for _, route := range routes {
		e.Router.GET(route.pattern, route.handler).BindFunc(s.negotiatedLocaleMiddleware)
	}

	e.Router.GET("/assets/{path...}", s.handleAsset)
	e.Router.GET("/avatars/{token}/{file}", s.handleAvatar)
	e.Router.GET("/robots.txt", s.handleRobots)
}

func (s *Server) redirectWithoutTrailingSlash(re *core.RequestEvent) error {
	targetPath := strings.TrimSuffix(re.Request.URL.Path, "/")
	if targetPath == "" {
		targetPath = "/"
	}
	target := url.URL{Path: targetPath, RawQuery: re.Request.URL.RawQuery}
	return re.Redirect(http.StatusMovedPermanently, target.String())
}

func (s *Server) negotiatedLocaleMiddleware(re *core.RequestEvent) error {
	re.Set(localeEventKey, negotiateLocale(re.Request.Header.Get("Accept-Language")))
	return re.Next()
}

func (s *Server) fixedLocaleMiddleware(loc locale) func(*core.RequestEvent) error {
	return func(re *core.RequestEvent) error {
		re.Set(localeEventKey, loc)
		return re.Next()
	}
}

func requestLocale(re *core.RequestEvent) locale {
	if value, ok := re.Get(localeEventKey).(locale); ok && localeByCode[value] != nil {
		return value
	}
	return fallbackLocale
}

func canonicalPagePath(requestPath string) string {
	for i := range localeDefinitions {
		prefix := "/" + string(localeDefinitions[i].code)
		if requestPath == prefix {
			return "/"
		}
		if strings.HasPrefix(requestPath, prefix+"/") {
			return strings.TrimPrefix(requestPath, prefix)
		}
	}
	return requestPath
}

func (s *Server) Invalidate() {
	s.mu.Lock()
	s.cache = make(map[string]cachedPage)
	s.mu.Unlock()
}

func (s *Server) newPageContext(re *core.RequestEvent) pageContext {
	loc := requestLocale(re)
	snap := s.site.Current()
	re.Set(snapshotEventKey, snap)
	enabled := s.bot.Settings().DirectoryEnabled
	return pageContext{
		locale:           loc,
		snapshot:         snap,
		communities:      rankedCommunities(snap),
		rooms:            rankedRooms(snap),
		directoryState:   directoryStateFor(enabled, snap),
		directoryEnabled: enabled,
		path:             canonicalPagePath(re.Request.URL.Path),
	}
}

func (s *Server) handleHome(re *core.RequestEvent) error {
	page := s.newPageContext(re)
	page.section = "home"
	locz := localizerFor(page.locale)
	data := s.baseData(page)
	data.Title = locz.T("meta.home.title")
	data.Description = locz.T("meta.home.description")
	data.HomeCommunities = communityCards(page.locale, topEntries(page.communities, 3))
	data.HomeRooms = roomCards(page.locale, topEntries(page.rooms, 3))
	data.CommunitiesEmptyKey = listEmptyKey(page.directoryState, "communities.empty")
	data.RoomsEmptyKey = listEmptyKey(page.directoryState, "rooms.empty")
	return s.writePage(re, page.locale, "home", data, http.StatusOK, pageCacheTTL, "")
}

func (s *Server) handleStatus(re *core.RequestEvent) error {
	page := s.newPageContext(re)
	page.section = "status"
	locz := localizerFor(page.locale)
	data := s.baseData(page)
	data.Title = locz.T("meta.status.title")
	data.Description = locz.T("meta.status.description")
	return s.writePage(re, page.locale, "status", data, http.StatusOK, pageCacheTTL, "")
}

// listPageSpec describes one paginated directory list. Both list pages share
// the same validation, caching, error and pagination behaviour.
type listPageSpec struct {
	section        string
	path           string
	content        string
	titleKey       string
	descriptionKey string
	backLabelKey   string
	emptyKey       string
	entries        func(pageContext) []*publicsite.Entry
	cards          func(locale, []*publicsite.Entry) []cardView
	assign         func(data *templateData, cards []cardView, total int, pagination paginationView, emptyKey string)
}

var (
	communitiesListPage = listPageSpec{
		section: "communities", path: pathCommunities, content: "communities",
		titleKey: "meta.communities.title", descriptionKey: "meta.communities.description",
		backLabelKey: "notfound.backCommunities", emptyKey: "communities.empty",
		entries: func(page pageContext) []*publicsite.Entry { return page.communities },
		cards:   communityCards,
		assign: func(data *templateData, cards []cardView, total int, pagination paginationView, emptyKey string) {
			data.CommunityCards = cards
			data.TotalCommunities = total
			data.Pagination = pagination
			data.EmptyKey = emptyKey
		},
	}
	roomsListPage = listPageSpec{
		section: "rooms", path: pathRooms, content: "rooms",
		titleKey: "meta.rooms.title", descriptionKey: "meta.rooms.description",
		backLabelKey: "notfound.backRooms", emptyKey: "rooms.empty",
		entries: func(page pageContext) []*publicsite.Entry { return page.rooms },
		cards:   roomCards,
		assign: func(data *templateData, cards []cardView, total int, pagination paginationView, emptyKey string) {
			data.RoomCards = cards
			data.TotalRooms = total
			data.Pagination = pagination
			data.EmptyKey = emptyKey
		},
	}
)

func (s *Server) handleCommunities(re *core.RequestEvent) error {
	return s.handleList(re, communitiesListPage)
}

func (s *Server) handleRooms(re *core.RequestEvent) error {
	return s.handleList(re, roomsListPage)
}

func (s *Server) handleList(re *core.RequestEvent, spec listPageSpec) error {
	page := s.newPageContext(re)
	page.section = spec.section
	entries := spec.entries(page)
	total := len(entries)
	pageNumber, ok := parsePageQuery(re.Request.URL.Query(), total)
	if !ok {
		return s.writeNotFound(re, page, "notfound.page", spec.path, spec.backLabelKey)
	}
	page.query = pageQuery(pageNumber)
	locz := localizerFor(page.locale)
	data := s.baseData(page)
	data.Title = locz.T(spec.titleKey)
	data.Description = locz.T(spec.descriptionKey)
	spec.assign(&data,
		spec.cards(page.locale, pageEntries(entries, pageNumber)),
		total,
		buildPagination(page.locale, spec.path, pageNumber, total),
		listEmptyKey(page.directoryState, spec.emptyKey),
	)
	return s.writePage(re, page.locale, spec.content, data, http.StatusOK, pageCacheTTL, "page="+strconv.Itoa(pageNumber))
}

func (s *Server) handleCommunity(re *core.RequestEvent) error {
	page := s.newPageContext(re)
	page.section = "communities"
	identifier := re.Request.PathValue("slug")
	target, ok := publicsite.Resolve(page.snapshot, identifier)
	if !ok || target.Community == nil || target.Entry == nil {
		return s.writeNotFound(re, page, "notfound.community", pathCommunities, "notfound.backCommunities")
	}
	canonical := target.Community.Slug
	if canonical == "" {
		return s.writeNotFound(re, page, "notfound.community", pathCommunities, "notfound.backCommunities")
	}
	if target.Entry.RoomID != target.Community.RoomID {
		fragment := "channel-" + target.Entry.Anchor
		if target.Entry.IsSpace() {
			fragment = "space-" + target.Entry.Anchor
		}
		return s.redirectCommunity(re, target.Community, fragment)
	}
	if identifier != canonical {
		return s.redirectCommunity(re, target.Community, "")
	}
	locz := localizerFor(page.locale)
	data := s.baseData(page)
	name := target.Community.Name
	if name == "" {
		name = locz.T("community.unnamedSpace")
	}
	data.Title = name + " · Butler"
	data.Description = target.Community.Topic
	if data.Description == "" {
		data.Description = locz.T("space.topicFallback")
	}
	data.Community = buildCommunityView(locz, target.Community, time.Now())
	return s.writePage(re, page.locale, "community", data, http.StatusOK, pageCacheTTL, "")
}

// redirectCommunity sends alternate identifiers and sub-Space addresses to
// the one canonical community page while preserving the request's explicit
// language prefix and query string.
func (s *Server) redirectCommunity(re *core.RequestEvent, community *publicsite.Entry, fragment string) error {
	prefix := ""
	for i := range localeDefinitions {
		candidate := "/" + string(localeDefinitions[i].code)
		if strings.HasPrefix(re.Request.URL.Path, candidate+"/") {
			prefix = candidate
			break
		}
	}
	target := url.URL{
		Path:     prefix + pathCommunities + "/" + community.Slug,
		RawQuery: re.Request.URL.RawQuery,
		Fragment: fragment,
	}
	return re.Redirect(http.StatusFound, target.String())
}

func (s *Server) handleAsset(re *core.RequestEvent) error {
	name := path.Clean(re.Request.PathValue("path"))
	if name == "." || !fs.ValidPath(name) {
		http.NotFound(re.Response, re.Request)
		return nil
	}
	meta, ok := s.assets[name]
	if !ok {
		http.NotFound(re.Response, re.Request)
		return nil
	}
	header := re.Response.Header()
	header.Set("Content-Type", meta.contentType)
	header.Set("Cache-Control", "public, max-age=86400")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("ETag", meta.etag)
	return re.FileFS(s.assetsFS, name)
}

func (s *Server) handleAvatar(re *core.RequestEvent) error {
	token := re.Request.PathValue("token")
	file := re.Request.PathValue("file")
	if !strings.HasSuffix(file, ".png") {
		return re.NoContent(http.StatusNotFound)
	}
	digest := strings.TrimSuffix(file, ".png")
	avatar, err := s.site.OpenAvatar(token, digest)
	if err != nil {
		return re.NoContent(http.StatusNotFound)
	}
	defer avatar.Close()
	etag := `"` + digest + `"`
	header := re.Response.Header()
	header.Set("Content-Type", "image/png")
	header.Set("Cache-Control", "public, max-age=300, must-revalidate")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("ETag", etag)
	if re.Request.Header.Get("If-None-Match") == etag {
		return re.NoContent(http.StatusNotModified)
	}
	http.ServeContent(re.Response, re.Request, digest+".png", time.Time{}, avatar)
	return nil
}

func (s *Server) handleRobots(re *core.RequestEvent) error {
	re.Response.Header().Set("Cache-Control", "public, max-age=3600")
	return re.String(http.StatusOK, robotsTxt)
}

func (s *Server) baseData(page pageContext) templateData {
	def := localeDefinitionFor(page.locale)
	languages := make([]languageOption, 0, len(localeDefinitions))
	target := page.path
	if page.query != "" {
		target += "?" + page.query
	}
	for i := range localeDefinitions {
		language := &localeDefinitions[i]
		languages = append(languages, languageOption{
			Label:  language.label,
			Code:   string(language.code),
			URL:    URL(language.code, target),
			Active: language.code == page.locale,
		})
	}
	return templateData{
		Language:  string(page.locale),
		Version:   s.version,
		Section:   page.section,
		Status:    s.statusFor(page.snapshot, page.directoryEnabled),
		Languages: languages,
		LegalLinks: []legalLink{
			{LabelKey: "legal.imprint", URL: def.imprintURL},
			{LabelKey: "legal.privacy", URL: def.privacyURL},
		},
		Footer: footerView{
			Communities: topEntries(page.communities, 3),
			EmptyKey:    footerEmptyKey(page.directoryState),
		},
	}
}

func (s *Server) statusFor(snap *publicsite.Snapshot, directoryEnabled bool) publicStatus {
	return evaluatePublicStatus(healthInput{
		Now:                time.Now(),
		StartedAt:          s.bot.StartedAt(),
		LastSync:           s.bot.LastSync(),
		Connected:          s.bot.Connected(),
		AuthError:          s.bot.AuthError() != "",
		E2EEEnabled:        s.bot.E2EEEnabled(),
		EncryptionReady:    s.bot.CryptoReady(),
		DirectoryEnabled:   directoryEnabled,
		DirectoryAvailable: snap != nil && snap.Available,
	})
}

func (s *Server) writeNotFound(re *core.RequestEvent, page pageContext, noticeKey, backPath, backLabelKey string) error {
	if backPath == "" {
		backPath = "/"
	}
	if backLabelKey == "" {
		backLabelKey = "notfound.backHome"
	}
	locz := localizerFor(page.locale)
	data := s.baseData(page)
	data.Title = locz.T("meta.notfound.title")
	data.Description = locz.T("meta.notfound.description")
	data.NoticeKey = noticeKey
	data.BackPath = backPath
	data.BackLabelKey = backLabelKey
	return s.writePage(re, page.locale, "notfound", data, http.StatusNotFound, 0, "")
}

func (s *Server) writePage(re *core.RequestEvent, loc locale, contentName string, data templateData, responseCode int, ttl time.Duration, variant string) error {
	generation := s.site.Generation()
	if snap, ok := re.Get(snapshotEventKey).(*publicsite.Snapshot); ok && snap != nil && !snap.FetchedAt.IsZero() {
		refresh := time.Duration(s.bot.Settings().DirectoryRefreshSeconds) * time.Second
		remaining := refresh - time.Since(snap.FetchedAt)
		if remaining < 0 {
			remaining = 0
		}
		if ttl > remaining {
			ttl = remaining
		}
	}
	key := fmt.Sprintf("%d|%s|%s|%s|%s", generation, loc, re.Request.URL.Path, contentName, variant)
	if ttl > 0 {
		s.mu.Lock()
		if cached, ok := s.cache[key]; ok && time.Now().Before(cached.expires) {
			s.mu.Unlock()
			return s.servePage(re, cached)
		}
		s.mu.Unlock()
	}
	body, err := s.render(loc, data, contentName)
	if err != nil {
		s.log.Error().Err(err).Str("page", contentName).Str("language", string(loc)).Msg("render public page failed")
		return re.String(http.StatusInternalServerError, "internal server error")
	}
	sum := sha256.Sum256(body)
	entry := cachedPage{
		body:         body,
		etag:         `"` + hex.EncodeToString(sum[:8]) + `"`,
		language:     string(loc),
		maxAge:       ttl,
		responseCode: responseCode,
	}
	if ttl > 0 && responseCode == http.StatusOK {
		entry.expires = time.Now().Add(ttl)
		// Only cache if no newer snapshot was published while rendering.
		if s.site.Generation() == generation {
			s.mu.Lock()
			s.cache[key] = entry
			s.mu.Unlock()
		}
	}
	return s.servePage(re, entry)
}

func (s *Server) servePage(re *core.RequestEvent, entry cachedPage) error {
	header := re.Response.Header()
	header.Set("Content-Type", htmlContentType)
	header.Set("Content-Language", entry.language)
	header.Set("ETag", entry.etag)
	header.Set("Vary", "Accept-Language")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", contentSecurity)
	if entry.responseCode == http.StatusOK && !entry.expires.IsZero() {
		maxAge := entry.maxAge
		if maxAge > pageCacheTTL {
			maxAge = pageCacheTTL
		}
		if maxAge < 0 {
			maxAge = 0
		}
		header.Set("Cache-Control", fmt.Sprintf(
			"public, max-age=%d, stale-while-revalidate=%d",
			int(maxAge/time.Second), int(pageCacheStale/time.Second),
		))
	} else {
		header.Set("Cache-Control", "no-store")
	}
	if entry.responseCode != http.StatusOK {
		re.Response.WriteHeader(entry.responseCode)
		if re.Request.Method != http.MethodHead {
			_, err := re.Response.Write(entry.body)
			return err
		}
		return nil
	}
	http.ServeContent(re.Response, re.Request, "", time.Time{}, bytes.NewReader(entry.body))
	return nil
}

func (s *Server) render(loc locale, data templateData, contentName string) ([]byte, error) {
	tmpl := s.templates[loc]
	if tmpl == nil {
		tmpl = s.templates[fallbackLocale]
	}
	var content bytes.Buffer
	if contentName != "" {
		if err := tmpl.ExecuteTemplate(&content, contentName, data); err != nil {
			return nil, err
		}
		data.Content = template.HTML(content.String())
	}
	var out bytes.Buffer
	if err := tmpl.ExecuteTemplate(&out, "base", data); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
