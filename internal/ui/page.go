// SPDX-License-Identifier: GPL-3.0-or-later

// Package ui contains the embedded public website: a status page, the public
// directory and public sub-pages contributed by plugins. It is read-only and
// intentionally has no login or write endpoints.
package ui

import (
	"context"
	"html/template"
	"net/http"
	"sort"
	"sync"

	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/matrix"
)

// Status is the public, redacted Butler status.
type Status struct {
	Name             string
	AvatarURL        string
	Version          string
	Online           bool
	Uptime           string
	SyncAge          string
	Crypto           bool
	Communities      int
	Channels         int
	DirectoryOK      bool
	DirectoryError   string
	DirectoryUpdated string
}

// PageContext is the only data a public plugin page receives. It deliberately
// excludes admin configuration, raw database access and private room state.
type PageContext struct {
	Context   context.Context
	Request   *http.Request
	Directory *directory.Service
	Bot       *matrix.Bot
	Status    Status
}

// Page is a public, read-only plugin sub-page.
type Page struct {
	Plugin string
	Slug   string
	Title  string
	Nav    bool
	Order  int
	Render func(context.Context, *PageContext) (template.HTML, error)
}

// Registry holds the public pages exposed by enabled plugins.
type Registry struct {
	mu    sync.RWMutex
	pages []Page
	gate  func(string) bool
}

// NewRegistry creates an empty page registry.
func NewRegistry() *Registry { return &Registry{} }

// SetGate installs the plugin-enabled check used for page visibility.
func (r *Registry) SetGate(fn func(string) bool) {
	r.mu.Lock()
	r.gate = fn
	r.mu.Unlock()
}

// Register adds a page. Duplicate plugin/slug combinations panic at startup.
func (r *Registry) Register(page Page) {
	if page.Plugin == "" {
		panic("public page needs a plugin key")
	}
	if page.Slug == "index" {
		page.Slug = ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.pages {
		if existing.Plugin == page.Plugin && existing.Slug == page.Slug {
			panic("public page registered twice: " + page.Plugin + "/" + page.Slug)
		}
	}
	r.pages = append(r.pages, page)
}

// Pages returns navigable pages for an enabled plugin set.
func (r *Registry) Pages() []Page {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Page, 0, len(r.pages))
	for _, page := range r.pages {
		if r.gate != nil && !r.gate(page.Plugin) {
			continue
		}
		out = append(out, page)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Title < out[j].Title
	})
	return out
}

// Find returns one page if the owning plugin is enabled.
func (r *Registry) Find(plugin, slug string) (Page, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.gate != nil && !r.gate(plugin) {
		return Page{}, false
	}
	for _, page := range r.pages {
		if page.Plugin == plugin && page.Slug == slug {
			return page, true
		}
	}
	return Page{}, false
}
