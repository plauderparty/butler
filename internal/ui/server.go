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
	"path"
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

const pageCacheTTL = 10 * time.Second

type cachedPage struct {
	body        []byte
	etag        string
	expires     time.Time
	contentType string
	status      int
}

type asset struct {
	data        []byte
	etag        string
	contentType string
}

type Server struct {
	bot     *matrix.Bot
	site    *publicsite.Service
	version string
	log     zerolog.Logger
	tmpl    *template.Template
	assets  map[string]asset

	mu    sync.Mutex
	cache map[string]cachedPage
}

func NewServer(bot *matrix.Bot, site *publicsite.Service, version string, log zerolog.Logger) (*Server, error) {
	funcs := template.FuncMap{"initial": initial}
	tmpl, err := template.New("base").Funcs(funcs).ParseFS(embedded, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse public templates: %w", err)
	}
	assets, err := loadAssets()
	if err != nil {
		return nil, err
	}
	return &Server{
		bot: bot, site: site, version: version,
		log:  log.With().Str("component", "ui").Logger(),
		tmpl: tmpl, assets: assets, cache: make(map[string]cachedPage),
	}, nil
}

func loadAssets() (map[string]asset, error) {
	fsys, err := fs.Sub(embedded, "assets")
	if err != nil {
		return nil, fmt.Errorf("public assets: %w", err)
	}
	out := make(map[string]asset)
	err = fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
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
		out[name] = asset{data: data, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, contentType: contentType}
		return nil
	})
	return out, err
}

func (s *Server) Register(e *core.ServeEvent) {
	e.Router.GET("/{$}", s.handleHome)
	e.Router.GET("/c/{slug}", s.handleCommunity)
	e.Router.GET("/r/{slug}", s.handleRoom)
	e.Router.GET("/assets/{path...}", s.handleAsset)
	e.Router.GET("/robots.txt", s.handleRobots)
}

func (s *Server) Invalidate() {
	s.mu.Lock()
	s.cache = make(map[string]cachedPage)
	s.mu.Unlock()
}

type pageData struct {
	Title       string
	Description string
	Content     template.HTML
	Status      Status
	Spaces      []*publicsite.Entry
	Space       *publicsite.Entry
	Room        *publicsite.Entry
	Parent      *publicsite.Entry
	Notice      string
}

type Status struct {
	Version          string
	Online           bool
	Uptime           string
	SyncAge          string
	Crypto           bool
	Communities      int
	DirectoryEnabled bool
	DirectoryOK      bool
	DirectoryUpdated string
}

func (s *Server) handleHome(re *core.RequestEvent) error {
	if !s.bot.Settings().DirectoryEnabled {
		return s.writeNotFound(re, "The public directory is disabled.")
	}
	data := s.homeData()
	return s.writePage(re, "home", data, http.StatusOK, pageCacheTTL)
}

func (s *Server) handleCommunity(re *core.RequestEvent) error {
	space, ok := publicsite.Lookup(s.site.Current(), re.Request.PathValue("slug"))
	if !ok || space.Kind != "space" {
		return s.writeNotFound(re, "This community is not published or no longer listed.")
	}
	data := s.pageBase()
	data.Title = space.Name + " · Butler"
	data.Description = space.Topic
	data.Space = space
	return s.writePage(re, "community", data, http.StatusOK, pageCacheTTL)
}

func (s *Server) handleRoom(re *core.RequestEvent) error {
	room, ok := publicsite.Lookup(s.site.Current(), re.Request.PathValue("slug"))
	if !ok || room.Kind == "space" {
		return s.writeNotFound(re, "This channel is not published or no longer listed.")
	}
	data := s.pageBase()
	data.Title = room.Name + " · Butler"
	data.Description = room.Topic
	data.Room = room
	if parent, found := publicsite.Lookup(s.site.Current(), publicsite.Slug(room.ParentID)); found {
		data.Parent = parent
	}
	return s.writePage(re, "room", data, http.StatusOK, pageCacheTTL)
}

func (s *Server) handleAsset(re *core.RequestEvent) error {
	name := path.Clean(re.Request.PathValue("path"))
	if name == "." || strings.HasPrefix(name, "../") || !fs.ValidPath(name) {
		http.NotFound(re.Response, re.Request)
		return nil
	}
	file, ok := s.assets[name]
	if !ok {
		http.NotFound(re.Response, re.Request)
		return nil
	}
	re.Response.Header().Set("Content-Type", file.contentType)
	re.Response.Header().Set("Cache-Control", "public, max-age=86400")
	re.Response.Header().Set("X-Content-Type-Options", "nosniff")
	re.Response.Header().Set("ETag", file.etag)
	if re.Request.Header.Get("If-None-Match") == file.etag {
		re.Response.WriteHeader(http.StatusNotModified)
		return nil
	}
	re.Response.Header().Set("Content-Length", fmt.Sprint(len(file.data)))
	if re.Request.Method == http.MethodHead {
		re.Response.WriteHeader(http.StatusOK)
		return nil
	}
	_, err := re.Response.Write(file.data)
	return err
}

func (s *Server) handleRobots(re *core.RequestEvent) error {
	re.Response.Header().Set("Content-Type", "text/plain; charset=utf-8")
	re.Response.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = re.Response.Write([]byte("User-agent: *\nAllow: /\nDisallow: /_\nDisallow: /api/\n"))
	return nil
}

func (s *Server) homeData() pageData {
	snap := s.site.Current()
	data := s.pageBaseWithStatus(s.statusFor(snap))
	data.Title = "Butler · Public Matrix directory"
	data.Description = "Public status and published Spaces for a Matrix homeserver."
	if snap.Available {
		for _, space := range snap.Spaces {
			if space.Listed {
				data.Spaces = append(data.Spaces, space)
			}
		}
	}
	return data
}

func (s *Server) pageBase() pageData { return s.pageBaseWithStatus(s.status()) }

func (s *Server) pageBaseWithStatus(status Status) pageData {
	return pageData{Status: status}
}

func (s *Server) status() Status { return s.statusFor(s.site.Current()) }

func (s *Server) statusFor(snap *publicsite.Snapshot) Status {
	last := s.bot.LastSync()
	age := time.Duration(0)
	if !last.IsZero() {
		age = time.Since(last)
	}
	online := s.bot.AuthError() == "" && s.bot.Connected() &&
		((!last.IsZero() && age < 5*time.Minute) || (last.IsZero() && time.Since(s.bot.StartedAt()) < 2*time.Minute))
	status := Status{
		Version: s.version, Online: online,
		Uptime: humanDuration(time.Since(s.bot.StartedAt())), SyncAge: syncAge(last),
		Crypto: s.bot.CryptoReady(), DirectoryEnabled: s.bot.Settings().DirectoryEnabled,
		DirectoryOK: snap.Available,
	}
	if snap.Available {
		for _, space := range snap.Spaces {
			if space.Listed {
				status.Communities++
			}
		}
		status.DirectoryUpdated = humanDuration(time.Since(snap.FetchedAt)) + " ago"
	}
	return status
}

func (s *Server) writeNotFound(re *core.RequestEvent, notice string) error {
	data := s.pageBase()
	data.Title = "Not found · Butler"
	data.Notice = notice
	return s.writePage(re, "notfound", data, http.StatusNotFound, 0)
}

func (s *Server) writePage(re *core.RequestEvent, contentName string, data pageData, status int, ttl time.Duration) error {
	if re.Request.Method != http.MethodGet && re.Request.Method != http.MethodHead {
		re.Response.Header().Set("Allow", "GET, HEAD")
		re.Response.WriteHeader(http.StatusMethodNotAllowed)
		return nil
	}
	key := re.Request.URL.Path + "|" + contentName
	if re.Request.URL.RawQuery != "" {
		ttl = 0
	}
	if ttl > 0 {
		s.mu.Lock()
		if cached, ok := s.cache[key]; ok && time.Now().Before(cached.expires) {
			s.mu.Unlock()
			return s.serveCached(re, cached)
		}
		s.mu.Unlock()
	}
	body, err := s.render(data, contentName)
	if err != nil {
		s.log.Error().Err(err).Str("page", contentName).Msg("render public page failed")
		http.Error(re.Response, "internal server error", http.StatusInternalServerError)
		return nil
	}
	sum := sha256.Sum256(body)
	entry := cachedPage{body: body, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, contentType: "text/html; charset=utf-8", status: status}
	if ttl > 0 {
		entry.expires = time.Now().Add(ttl)
		s.mu.Lock()
		s.cache[key] = entry
		s.mu.Unlock()
	}
	return s.serveCached(re, entry)
}

func (s *Server) serveCached(re *core.RequestEvent, entry cachedPage) error {
	re.Response.Header().Set("Content-Type", entry.contentType)
	re.Response.Header().Set("ETag", entry.etag)
	if entry.status == http.StatusOK && !entry.expires.IsZero() {
		re.Response.Header().Set("Cache-Control", "public, max-age=10, stale-while-revalidate=30")
	} else {
		re.Response.Header().Set("Cache-Control", "no-store")
	}
	re.Response.Header().Set("X-Content-Type-Options", "nosniff")
	re.Response.Header().Set("Referrer-Policy", "no-referrer")
	re.Response.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: data:; style-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'")
	if re.Request.Header.Get("If-None-Match") == entry.etag {
		re.Response.WriteHeader(http.StatusNotModified)
		return nil
	}
	re.Response.Header().Set("Content-Length", fmt.Sprint(len(entry.body)))
	re.Response.WriteHeader(entry.status)
	if re.Request.Method == http.MethodHead {
		return nil
	}
	_, err := re.Response.Write(entry.body)
	return err
}

func (s *Server) render(data pageData, contentName string) ([]byte, error) {
	var content bytes.Buffer
	if contentName != "" {
		if err := s.tmpl.ExecuteTemplate(&content, contentName, data); err != nil {
			return nil, err
		}
		data.Content = template.HTML(content.String())
	}
	var out bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&out, "base", data); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func initial(value string) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) == 0 {
		return "?"
	}
	return strings.ToUpper(string(runes[0]))
}

func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func syncAge(last time.Time) string {
	if last.IsZero() {
		return "never"
	}
	return humanDuration(time.Since(last)) + " ago"
}
