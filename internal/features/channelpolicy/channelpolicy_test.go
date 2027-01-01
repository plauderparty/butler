// SPDX-License-Identifier: GPL-3.0-or-later

package channelpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	framework "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type probeFeature struct{}

func (probeFeature) Manifest() framework.Manifest {
	return framework.Manifest{Key: "probe", Name: "Probe", Role: access.Member, Chat: true}
}
func (probeFeature) Register(h *framework.Host) error {
	return h.Command(framework.CommandSpec{Name: "show", Summary: "show", Effect: framework.EffectReadOnly, Model: &framework.ModelHint{Name: "probe_show", Description: "show"}, Handler: func(context.Context, *framework.CommandContext) (framework.Response, error) {
		return framework.Response{Text: "ok"}, nil
	}})
}

type allowlistFeature struct{}

func (allowlistFeature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key: "allowlisted", Name: "Allowlisted", Role: access.Member, Chat: true,
		ChannelAccess: framework.ChannelAllowlist,
	}
}
func (allowlistFeature) Register(*framework.Host) error { return nil }

func TestChannelPolicyFeatureManagesNarrowingPolicies(t *testing.T) {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	bus := events.New(log, 16)
	host := &Feature{}
	reg := framework.NewRegistry()
	if err := reg.Add(probeFeature{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(allowlistFeature{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(host); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, spaces.New(fx.Bot, log), forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	room := id.RoomID("!room:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	ctx := &framework.CommandContext{Feature: Key, Actor: owner, Role: access.Owner, Target: framework.Target{Kind: framework.KindRoom, ID: room}, Arguments: framework.Arguments{"feature": "probe", "commands": "probe/show"}}
	if _, err := host.cmdAllow(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	policy, ok, err := host.host.GetChannelPolicy(context.Background(), "probe", room)
	if err != nil || !ok || !policy.Allowed || len(policy.Commands) != 1 || policy.Commands[0] != "probe/show" {
		t.Fatalf("policy=%+v ok=%v err=%v", policy, ok, err)
	}
	ctx.Arguments = framework.Arguments{"feature": "probe", "mode": "deny"}
	if _, err := host.cmdChat(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	policy, _, _ = host.host.GetChannelPolicy(context.Background(), "probe", room)
	if policy.Chat != "deny" || !policy.Allowed || len(policy.Commands) != 1 {
		t.Fatalf("chat policy update lost fields: %+v", policy)
	}
	ctx.Arguments = framework.Arguments{"feature": "probe"}
	if _, err := host.cmdDeny(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	policy, _, _ = host.host.GetChannelPolicy(context.Background(), "probe", room)
	if policy.Allowed || policy.Chat != "deny" {
		t.Fatalf("deny lost fields: %+v", policy)
	}
	resp, err := host.cmdShow(context.Background(), ctx)
	if err != nil || !strings.Contains(resp.Text, "Allowed: false") {
		t.Fatalf("show=%q err=%v", resp.Text, err)
	}
	if _, err := host.cmdReset(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := host.host.GetChannelPolicy(context.Background(), "probe", room); ok {
		t.Fatal("policy not reset")
	}
	ctx.Arguments = framework.Arguments{"feature": "missing"}
	if _, err := host.cmdAllow(context.Background(), ctx); err == nil {
		t.Fatal("unknown feature accepted")
	}
	ctx.Arguments = framework.Arguments{"feature": "probe", "commands": "nope"}
	if _, err := host.cmdAllow(context.Background(), ctx); err == nil {
		t.Fatal("unknown command accepted")
	}

	// Setting chat policy on an allowlist-only feature must not implicitly
	// create a disabled feature policy. The feature must be allowed first.
	ctx.Arguments = framework.Arguments{"feature": "allowlisted", "mode": "deny"}
	if _, err := host.cmdChat(context.Background(), ctx); err == nil {
		t.Fatal("chat policy was created for a feature not allowed in this channel")
	}
	ctx.Arguments = framework.Arguments{"feature": "allowlisted"}
	if _, err := host.cmdAllow(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	ctx.Arguments = framework.Arguments{"feature": "allowlisted", "mode": "deny"}
	if _, err := host.cmdChat(context.Background(), ctx); err != nil {
		t.Fatal(err)
	}
	policy, ok, err = host.host.GetChannelPolicy(context.Background(), "allowlisted", room)
	if err != nil || !ok || !policy.Allowed || policy.Chat != "deny" {
		t.Fatalf("allowlist chat policy = %+v ok=%v err=%v", policy, ok, err)
	}
}
