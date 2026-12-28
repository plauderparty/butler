// SPDX-License-Identifier: GPL-3.0-or-later

package publicdirectory

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/publicsite"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	fx      *testsupport.Fixture
	f       *Feature
	site    *publicsite.Service
	owner   id.UserID
	root    id.RoomID
	pub     id.RoomID
	private id.RoomID
}

func newFixture(t *testing.T, global bool) *fixture {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = global
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	site := publicsite.New(fx.Bot, log)
	f := New(site)
	reg := feature.NewRegistry()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	ff := &fixture{fx: fx, f: f, site: site, owner: id.UserID("@owner:test"),
		root: id.RoomID("!space:test"), pub: id.RoomID("!public:test"), private: id.RoomID("!private:test")}
	testsupport.Room(t, fx.Bot, ff.root, "Space", "space", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Room(t, fx.Bot, ff.pub, "Public", "room", event.JoinRulePublic, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Room(t, fx.Bot, ff.private, "Private", "room", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	testsupport.Child(t, fx.Bot, ff.root, ff.pub, true)
	testsupport.Child(t, fx.Bot, ff.root, ff.private, true)
	if err := f.host.Store().Set(Key, spaces.KindSpace, ff.root, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	return ff
}

func child(snap *publicsite.Snapshot, id id.RoomID) *publicsite.Entry {
	if e, ok := snap.ByID[id]; ok && e.RoomID != snap.Spaces[0].RoomID {
		return e
	}
	return nil
}

func TestPublicListedPrivateHiddenAndManualOverride(t *testing.T) {
	fx := newFixture(t, true)
	snap, err := fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	if len(snap.Spaces) != 1 {
		t.Fatalf("spaces = %d", len(snap.Spaces))
	}
	if e := child(snap, fx.pub); e == nil || !e.Listed || !e.Public || e.Manual {
		t.Fatalf("public channel = %+v", e)
	}
	if e := child(snap, fx.private); e != nil {
		t.Fatalf("private channel listed without opt-in: %+v", e)
	}
	if err := fx.f.host.Store().Set(Key, spaces.KindRoom, fx.private, true, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, err = fx.f.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	publicsite.SortAndIndex(snap)
	if e := child(snap, fx.private); e == nil || !e.Listed || e.Public || !e.Manual {
		t.Fatalf("manually listed private channel = %+v", e)
	}
	if err := fx.f.host.Store().Set(Key, spaces.KindRoom, fx.pub, false, nil, fx.owner); err != nil {
		t.Fatal(err)
	}
	snap, _ = fx.f.Build(context.Background())
	publicsite.SortAndIndex(snap)
	if e := child(snap, fx.pub); e != nil {
		t.Fatalf("explicitly hidden public channel still listed: %+v", e)
	}
}

func TestEnableCommandRequiresGlobalSwitch(t *testing.T) {
	fx := newFixture(t, false)
	target := feature.Target{Kind: spaces.KindSpace, ID: fx.root}
	ctx := &feature.CommandContext{Feature: Key, Actor: fx.owner, Role: access.Owner, Target: target}
	if _, err := fx.f.cmdEnable(context.Background(), ctx); err == nil {
		t.Fatal("enable succeeded while server-wide directory switch was off")
	}
	if _, err := fx.f.Build(context.Background()); err == nil {
		t.Fatal("build succeeded while server-wide directory switch was off")
	}
}
