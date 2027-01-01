// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	commands "github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type optInFeature struct {
	calls  int
	admins int
}

func (f *optInFeature) Manifest() feature.Manifest {
	return feature.Manifest{
		Key: "opt-in", Name: "Opt-in Probe", Description: "test opt-in feature",
		Role: access.Member, Chat: true, RequiresEnable: true,
	}
}

func (f *optInFeature) Register(h *feature.Host) error {
	if err := h.Command(feature.CommandSpec{
		Name: "ping", Summary: "Ping the opt-in probe", ContextOnly: true,
		Effect: feature.EffectReadOnly,
		Model:  &feature.ModelHint{Name: "optin_ping", Description: "Ping the opt-in probe"},
		Handler: func(context.Context, *feature.CommandContext) (feature.Response, error) {
			f.calls++
			return feature.Response{Text: "pong"}, nil
		},
	}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Name: "configure", Summary: "Configure the opt-in probe", DirectOnly: true,
		Targets: []feature.Kind{feature.KindSpace}, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "optin_configure", Description: "Configure the opt-in probe"},
		Handler: func(context.Context, *feature.CommandContext) (feature.Response, error) {
			f.admins++
			return feature.Response{Text: "configured"}, nil
		},
	})
}

func TestRequiresEnableFeatureIsOffInNewTargetsUntilEnabled(t *testing.T) {
	probe := &optInFeature{}
	h := newHarnessWith(t, probe)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)
	standalone := id.RoomID("!standalone:test")
	testsupport.Room(t, h.fx.Bot, standalone, "Standalone", "room", event.JoinRuleInvite, owner,
		map[id.UserID]int{owner: 100})
	dm := id.RoomID("!dm-opt-in:test")
	addDM(t, h, dm, owner)

	view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner})
	if _, ok := chatViewCommand(view, "opt-in", "ping"); ok {
		t.Fatalf("opt-in command was offered before enablement: %+v", view.Commands)
	}
	h.message(t, channel, owner, "!butler opt-in ping")
	if probe.calls != 0 || !strings.Contains(h.lastReply(t, channel), "not enabled") {
		t.Fatalf("disabled command executed: calls=%d reply=%q", probe.calls, h.lastReply(t, channel))
	}

	// Direct-chat administration stays available so the owner can configure it.
	dmView := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: dm, Actor: owner, IsDM: true})
	if _, ok := chatViewCommand(dmView, "opt-in", "configure"); !ok {
		t.Fatalf("owner DM did not offer opt-in configuration command: %+v", dmView.Commands)
	}

	if err := h.store.Set("opt-in", feature.KindSpace, root, true, nil, owner); err != nil {
		t.Fatal(err)
	}
	view = h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner})
	if _, ok := chatViewCommand(view, "opt-in", "ping"); !ok {
		t.Fatalf("enabled Space did not offer opt-in command: %+v", view.Commands)
	}
	h.message(t, channel, owner, "!butler opt-in ping")
	if probe.calls != 1 || h.lastReply(t, channel) != "pong" {
		t.Fatalf("enabled command failed: calls=%d reply=%q", probe.calls, h.lastReply(t, channel))
	}

	// An unrelated standalone room remains disabled until its own owner opt-in.
	h.message(t, standalone, owner, "!butler opt-in ping")
	if probe.calls != 1 || !strings.Contains(h.lastReply(t, standalone), "not enabled") {
		t.Fatalf("standalone room inherited another target's enablement: calls=%d reply=%q", probe.calls, h.lastReply(t, standalone))
	}
	if err := h.store.Set("opt-in", feature.KindRoom, standalone, true, nil, owner); err != nil {
		t.Fatal(err)
	}
	h.message(t, standalone, owner, "!butler opt-in ping")
	if probe.calls != 2 || h.lastReply(t, standalone) != "pong" {
		t.Fatalf("explicit standalone enable failed: calls=%d reply=%q", probe.calls, h.lastReply(t, standalone))
	}
}

func TestNewTargetDoesNotAdmitGroupChatUntilFeatureEnabled(t *testing.T) {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 8)
	reg := feature.NewRegistry()
	probe := &optInFeature{}
	if err := reg.Add(probe); err != nil {
		t.Fatal(err)
	}
	store := feature.NewStore(fx.App)
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, store); err != nil {
		t.Fatal(err)
	}
	router := commands.New(fx.Bot, sp, reg, log)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!new-space:test")
	channel := id.RoomID("!new-channel:test")
	testsupport.Room(t, fx.Bot, root, "New Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, fx.Bot, channel, "New Channel", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, fx.Bot, root, channel, true)

	if router.ChatActorAllowed(context.Background(), channel, owner, false) {
		t.Fatal("new target admitted group chat without an enabled feature")
	}
	if view := router.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner}); len(view.Commands) != 0 || len(view.Context.Facts) != 0 {
		t.Fatalf("new target exposed AI capabilities: %+v", view)
	}
	if err := store.Set("opt-in", feature.KindSpace, root, true, nil, owner); err != nil {
		t.Fatal(err)
	}
	if !router.ChatActorAllowed(context.Background(), channel, owner, false) {
		t.Fatal("enabled Space did not admit group chat")
	}
	if view := router.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner}); len(view.Commands) != 1 {
		t.Fatalf("enabled Space capabilities = %+v", view.Commands)
	}
}
