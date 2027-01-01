// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	commands "github.com/plauderparty/butler/internal/framework/command"
	frameworkstore "github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/testsupport"
)

type contextProbeFeature struct {
	facts []string
	calls int
}

func (p *contextProbeFeature) Manifest() feature.Manifest {
	return feature.Manifest{Key: "context-probe", Name: "Context Probe", Description: "test context", Role: access.Member, Chat: true}
}

func (p *contextProbeFeature) Register(h *feature.Host) error {
	return h.ChatContext(func(context.Context, feature.TargetQuery) []string {
		p.calls++
		return append([]string(nil), p.facts...)
	})
}

func TestChatViewIncludesSanitizedBoundedTrustedContext(t *testing.T) {
	probe := &contextProbeFeature{facts: []string{
		"  Temporary voice rooms are enabled here. \nUse the request channel. ",
		"",
		"Temporary voice rooms are enabled here. Use the request channel.",
		strings.Repeat("x", 400),
		strings.Repeat("y", 400),
		strings.Repeat("z", 400),
		strings.Repeat("a", 400),
		strings.Repeat("b", 400),
		strings.Repeat("c", 400),
		strings.Repeat("d", 400),
		"extra fact beyond the cap",
	}}
	h := newHarnessWith(t, probe)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)

	view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner})
	if view.Context.Location != `Room "Channel" in Space "Space"` {
		t.Fatalf("location = %q", view.Context.Location)
	}
	if len(view.Context.Facts) == 0 || len(view.Context.Facts) > commands.MaxChatContextFacts {
		t.Fatalf("facts = %d, want 1..8", len(view.Context.Facts))
	}
	total := 0
	for _, fact := range view.Context.Facts {
		if strings.ContainsAny(fact, "\n\r\t\x00") {
			t.Fatalf("fact retained control characters: %q", fact)
		}
		if len([]rune(fact)) > commands.MaxChatContextFactRunes {
			t.Fatalf("fact length = %d, want <= 240", len([]rune(fact)))
		}
		total += len([]rune(fact))
	}
	if total > commands.MaxChatContextRunes {
		t.Fatalf("total context = %d runes, want <= %d", total, commands.MaxChatContextRunes)
	}
	for i := 1; i < len(view.Context.Facts); i++ {
		for j := 0; j < i; j++ {
			if view.Context.Facts[i] == view.Context.Facts[j] {
				t.Fatalf("duplicate context fact %q", view.Context.Facts[i])
			}
		}
	}
	if view.Context.Facts[0] != "Temporary voice rooms are enabled here. Use the request channel." {
		t.Fatalf("first fact = %q", view.Context.Facts[0])
	}
	_ = root
}

func TestChatContextFollowsChannelPolicyAndProtection(t *testing.T) {
	probe := &contextProbeFeature{facts: []string{"Feature context available."}}
	h := newHarnessWith(t, probe)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)

	view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner})
	if len(view.Context.Facts) != 1 {
		t.Fatalf("facts = %+v", view.Context.Facts)
	}
	ctx := context.Background()
	if err := h.store.SetPolicy(ctx, frameworkstore.Policy{
		Feature: "context-probe", RoomID: channel, Allowed: true, Chat: feature.PolicyChatDeny, ChangedBy: owner,
	}); err != nil {
		t.Fatal(err)
	}
	view = h.cmd.ChatView(ctx, commands.ChatMessage{RoomID: channel, Actor: owner})
	if len(view.Context.Facts) != 0 {
		t.Fatalf("chat-denied feature leaked context: %+v", view.Context.Facts)
	}

	// A room containing the protected account is sealed even if a provider
	// would otherwise return facts.
	protected := id.RoomID("!protected:test")
	testsupport.Room(t, h.fx.Bot, protected, "Protected", "room", event.JoinRuleInvite, owner,
		map[id.UserID]int{owner: 100, "@conduit:test": 100})
	view = h.cmd.ChatView(ctx, commands.ChatMessage{RoomID: protected, Actor: owner})
	if view.Context.Location != "" || len(view.Context.Facts) != 0 || len(view.Commands) != 0 {
		t.Fatalf("protected room context leaked: %+v", view)
	}
	_ = root
}

func TestContextOnlyFeatureAdmitsMentionChatWithoutCommands(t *testing.T) {
	probe := &contextProbeFeature{facts: []string{"Temporary voice rooms are not configured in this channel."}}
	h := newHarnessWith(t, probe)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)
	_ = root

	if !h.cmd.ChatActorAllowed(context.Background(), channel, owner, false) {
		t.Fatal("group actor with only context guidance was not admitted")
	}
	h.messageContent(t, channel, owner, map[string]any{
		"msgtype": "m.text", "body": "@butler:test create a temporary room",
		"m.mentions": map[string]any{"user_ids": []any{string(h.fx.Bot.UserID())}},
	})
	if len(h.chat.offers) != 1 {
		t.Fatalf("context-only chat message was not admitted: %+v", h.chat.offers)
	}
	view := h.cmd.ChatView(context.Background(), h.chat.offers[0])
	if len(view.Context.Facts) != 1 {
		t.Fatalf("context facts = %+v", view.Context.Facts)
	}
	for _, item := range view.Commands {
		if item.Feature == "context-probe" {
			t.Fatalf("context-only feature exposed a command: %+v", item)
		}
	}
}

func TestContextOnlyProtectedSenderNeverGetsProviderContext(t *testing.T) {
	probe := &contextProbeFeature{facts: []string{"Secret context."}}
	h := newHarnessWith(t, probe)
	room := id.RoomID("!room:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, h.fx.Bot, room, "Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	before := probe.calls
	view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: room, Actor: "@conduit:test"})
	if len(view.Context.Facts) != 0 || len(view.Commands) != 0 {
		t.Fatalf("protected actor received context: %+v", view)
	}
	if probe.calls != before {
		t.Fatalf("provider called for protected actor: %d -> %d", before, probe.calls)
	}
}
