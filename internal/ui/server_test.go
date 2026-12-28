// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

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

func TestPageTemplatesRenderPublishedSnapshot(t *testing.T) {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = true
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	site := publicsite.New(fx.Bot, zerolog.Nop())
	space := &publicsite.Entry{RoomID: "!space:test", Name: "Space", Topic: "Topic", Kind: "space", Listed: true, Public: true, MemberCount: 3, CallCount: 1}
	room := &publicsite.Entry{RoomID: "!room:test", Name: "Channel", Kind: "room", Listed: true, Public: true, ParentID: space.RoomID, MemberCount: 2}
	space.Children = []*publicsite.Entry{room}
	provider := &staticProvider{snap: &publicsite.Snapshot{Spaces: []*publicsite.Entry{space}}}
	site.SetProvider(provider)
	if err := site.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(fx.Bot, site, "test", zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	home := srv.homeData()
	if len(home.Spaces) != 1 || home.Spaces[0].Name != "Space" {
		t.Fatalf("home data = %+v", home)
	}
	if _, err := srv.render(home, "home"); err != nil {
		t.Fatal(err)
	}
	snap := site.Current()
	published, ok := publicsite.Lookup(snap, publicsite.Slug(space.RoomID))
	if !ok {
		t.Fatal("space lookup failed")
	}
	comm := srv.pageBase()
	comm.Space = published
	if _, err := srv.render(comm, "community"); err != nil {
		t.Fatal(err)
	}
	roomData := srv.pageBase()
	roomData.Room = published.Children[0]
	roomData.Parent = published
	if _, err := srv.render(roomData, "room"); err != nil {
		t.Fatal(err)
	}
}

func TestProviderFailureHidesEverything(t *testing.T) {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = true
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	site := publicsite.New(fx.Bot, zerolog.Nop())
	site.SetProvider(&staticProvider{err: errors.New("boom")})
	_ = site.Refresh(context.Background())
	snap := site.Current()
	if snap.Available || len(snap.Spaces) != 0 || len(snap.ByID) != 0 {
		t.Fatalf("failed snapshot exposed data: %+v", snap)
	}
	_ = time.Second
}

var _ = id.RoomID("")
