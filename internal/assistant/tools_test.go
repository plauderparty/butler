// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/features/botfollow"
	"github.com/plauderparty/butler/internal/features/channelpolicy"
	"github.com/plauderparty/butler/internal/features/memberfollow"
	"github.com/plauderparty/butler/internal/features/publicdirectory"
	"github.com/plauderparty/butler/internal/features/spacecleanup"
	"github.com/plauderparty/butler/internal/features/voicerooms"
	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestBuildToolsUsesCompactHandcraftedSchema(t *testing.T) {
	view := command.ChatView{Commands: []command.ChatCommand{
		{
			Feature: "voice", Command: "invite",
			Model: feature.ModelHint{Name: "voice_invite", Description: "Invite users"},
			Parameters: []feature.Parameter{{
				Name: "users", Summary: "long human summary", Type: feature.ParameterList,
				Required: true, Model: "comma-separated usernames",
			}},
		},
		{
			Feature: "voice", Command: "mine",
			Model: feature.ModelHint{Name: "voice_mine", Description: "Show room"},
		},
		{
			Feature: "voice", Command: "create",
			Model: feature.ModelHint{Name: "voice_create", Description: "Create room"},
			Parameters: []feature.Parameter{{
				Name: "visibility", Summary: "human", Type: feature.ParameterEnum,
				Required: true, Values: []string{"private", "public"},
			}},
		},
	}}
	tools, err := buildTools(view)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.definitions) != 4 {
		t.Fatalf("definitions = %d, want 3 commands + ask_user", len(tools.definitions))
	}
	encoded, err := json.Marshal(tools.definitions)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Required.", "Optional.", "This changes state", "This is read-only", "additionalProperties", "long human summary", "human"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("schema contains %q: %s", forbidden, encoded)
		}
	}
	if !strings.Contains(string(encoded), `"Name":"voice_invite"`) {
		t.Fatalf("handcrafted tool name missing: %s", encoded)
	}
	if strings.Contains(string(encoded), "butler_voice") {
		t.Fatalf("generated tool name leaked: %s", encoded)
	}
	var invite modelTool
	for _, def := range tools.definitions {
		if def.Name == "voice_invite" {
			invite = def
		}
	}
	props := invite.Parameters["properties"].(map[string]any)
	users := props["users"].(map[string]any)
	if users["description"] != "comma-separated usernames" || users["type"] != "string" {
		t.Fatalf("parameter hint = %#v", users)
	}
	if _, ok := invite.Parameters["additionalProperties"]; ok {
		t.Fatalf("additionalProperties present: %#v", invite.Parameters)
	}
	var mine modelTool
	for _, def := range tools.definitions {
		if def.Name == "voice_mine" {
			mine = def
		}
	}
	if mine.Parameters != nil {
		t.Fatalf("zero-parameter tool has parameters: %#v", mine.Parameters)
	}
	var ask modelTool
	for _, def := range tools.definitions {
		if def.Name == feature.ModelToolAskUser {
			ask = def
		}
	}
	if ask.Parameters == nil {
		t.Fatal("ask_user definition missing")
	}
}

func TestBuildToolsRejectsMissingOrCollidingNames(t *testing.T) {
	if _, err := buildTools(command.ChatView{Commands: []command.ChatCommand{{Feature: "p", Command: "x"}}}); err == nil {
		t.Fatal("accepted command without model tool name")
	}
	_, err := buildTools(command.ChatView{Commands: []command.ChatCommand{{
		Feature: "p", Command: "x", Model: feature.ModelHint{Name: feature.ModelToolAskUser, Description: "clash"},
	}}})
	if err == nil {
		t.Fatal("accepted command colliding with built-in ask_user")
	}
}

// TestCompiledChatCatalogFitsPromptBudget builds the largest possible chat
// catalog from every compiled feature and verifies the serialized system
// prompt + tools + worst-case user message stays bounded for the 2048-token
// llama.cpp slot (leaving room for output tokens).
func TestCompiledChatCatalogFitsPromptBudget(t *testing.T) {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	bus.Start(context.Background(), 1)
	t.Cleanup(bus.Stop)
	reg := feature.NewRegistry()
	for _, f := range []feature.Feature{
		botfollow.New(),
		memberfollow.New(),
		publicdirectory.New(nil),
		spacecleanup.New(),
		voicerooms.New(12),
		channelpolicy.New(),
	} {
		if err := reg.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	view := command.ChatView{}
	for _, manifest := range reg.Features() {
		if !manifest.Chat {
			continue
		}
		for _, spec := range reg.Commands(manifest.Key) {
			if spec.HiddenFromChat {
				continue
			}
			view.Commands = append(view.Commands, command.ChatCommand{
				Feature:    manifest.Key,
				Command:    spec.Name,
				Parameters: append([]feature.Parameter(nil), spec.Parameters...),
				Model:      *spec.Model,
			})
		}
	}
	if len(view.Commands) == 0 {
		t.Fatal("compiled catalog has no chat commands")
	}
	tools, err := buildTools(view)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"messages": []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: strings.Repeat("x", 255)},
		},
		"tools": tools.definitions,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled chat catalog: %d commands, %d bytes serialized", len(view.Commands), len(encoded))
	// Keep the regular request compact enough for the 2048-token era slot and
	// leave headroom in the 4096-token deployment for a maximal one-shot note.
	const normalBudgetBytes = 5600
	if len(encoded) > normalBudgetBytes {
		t.Fatalf("chat catalog payload = %d bytes, budget = %d", len(encoded), normalBudgetBytes)
	}
	note := clarificationNote(&command.Clarification{
		Question: strings.Repeat("q", command.MaxClarificationQuestionChars),
		Remember: strings.Repeat("r", command.MaxClarificationRememberChars),
		Users:    strings.Repeat("u", command.MaxClarificationUsersChars),
	})
	worst, err := json.Marshal(map[string]any{
		"messages": []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: note + "\n" + strings.Repeat("x", 255)},
		},
		"tools": tools.definitions,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("worst-case clarification payload: %d bytes serialized", len(worst))
	if len(worst) > 8500 {
		t.Fatalf("worst-case clarification payload = %d bytes, budget = 8500", len(worst))
	}
}
