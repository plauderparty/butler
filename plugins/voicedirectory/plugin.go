// SPDX-License-Identifier: GPL-3.0-or-later

// Package voicedirectory is a small reference plugin. It demonstrates a
// public sub-page that consumes only the public directory API.
package voicedirectory

import (
	"bytes"
	"context"
	"html/template"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/plugin"
	"github.com/plauderparty/butler/internal/ui"
)

const key = "voice-directory"

// Plugin is the compiled-in voice directory module.
type Plugin struct{}

// New creates the plugin.
func New() *Plugin { return &Plugin{} }

// Manifest implements plugin.Plugin.
func (p *Plugin) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Key:              key,
		Name:             "Voice directory",
		Version:          "1",
		Description:      "Public list of voice and video rooms.",
		DefaultEnabled:   true,
		InviteKinds:      []string{"call"},
		InvitePublicOnly: true,
	}
}

// Register implements plugin.Plugin.
func (p *Plugin) Register(_ context.Context, host *plugin.Host) error {
	host.Pages.Register(ui.Page{
		Plugin: key,
		Title:  "Voice & video",
		Nav:    true,
		Order:  20,
		Render: render,
	})
	return nil
}

type voiceRoom struct {
	Slug        string
	Name        string
	ParentName  string
	MemberCount int
}

type voiceView struct {
	Available bool
	Rooms     []voiceRoom
}

var pageTemplate = template.Must(template.New("voice").Parse(`{{define "voice"}}
<div class="space-y-8">
  <div class="rounded-2xl border border-border bg-surface p-6">
    <h2 class="text-xl font-semibold text-foreground">Public voice and video rooms</h2>
    <p class="mt-2 max-w-3xl text-sm text-body">
      This page is provided by a compiled-in plugin. It only uses the public directory API and never exposes
      private rooms or member data.
    </p>
  </div>
  {{ if not .Available }}
    <div class="rounded-xl border border-accent-amber/40 bg-accent-amber/10 p-5 text-sm text-foreground">
      The public directory is temporarily unavailable, so no rooms are listed.
    </div>
  {{ else }}
    <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
      {{ range .Rooms }}
        <a class="channel-row" href="/r/{{ .Slug }}">
          <span class="flex min-w-0 items-center gap-3">
            <span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary-light text-primary"><i class="fa-solid fa-video" aria-hidden="true"></i></span>
            <span class="min-w-0">
              <span class="block truncate font-medium text-foreground">{{ .Name }}</span>
              <span class="block truncate text-xs text-muted">{{ .ParentName }} · {{ .MemberCount }} members</span>
            </span>
          </span>
          <i class="fa-solid fa-arrow-right text-primary" aria-hidden="true"></i>
        </a>
      {{ end }}
    </div>
    {{ if not .Rooms }}
      <div class="rounded-xl border border-border bg-surface p-6 text-sm text-body">No public voice or video rooms are listed right now.</div>
    {{ end }}
  {{ end }}
</div>
{{end}}`))

func render(_ context.Context, pctx *ui.PageContext) (template.HTML, error) {
	snap := pctx.Directory.Current()
	data := voiceView{Available: snap.Available}
	if snap.Available {
		for _, space := range snap.Spaces {
			if !space.Listed {
				continue
			}
			for _, child := range space.Children {
				if child.Kind != pb.RoomTypeCall || !child.Listed {
					continue
				}
				data.Rooms = append(data.Rooms, voiceRoom{
					Slug:        child.Slug,
					Name:        child.Name,
					ParentName:  space.Name,
					MemberCount: child.MemberCount,
				})
			}
		}
		for _, room := range snap.Rooms {
			if room.Kind != pb.RoomTypeCall || !room.Listed {
				continue
			}
			data.Rooms = append(data.Rooms, voiceRoom{
				Slug:        room.Slug,
				Name:        room.Name,
				ParentName:  "Public room",
				MemberCount: room.MemberCount,
			})
		}
	}
	var buf bytes.Buffer
	if err := pageTemplate.ExecuteTemplate(&buf, "voice", data); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}
