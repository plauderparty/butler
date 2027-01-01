// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/features/botfollow"
	"github.com/plauderparty/butler/internal/features/channelpolicy"
	"github.com/plauderparty/butler/internal/features/memberfollow"
	"github.com/plauderparty/butler/internal/features/publicdirectory"
	"github.com/plauderparty/butler/internal/features/reminder"
	"github.com/plauderparty/butler/internal/features/spacecleanup"
	"github.com/plauderparty/butler/internal/features/spacelinks"
	"github.com/plauderparty/butler/internal/features/voicerooms"
	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestBuildTurnCatalogUsesNativeToolsWithDescriptionsAndExamples(t *testing.T) {
	view := command.ChatView{Commands: []command.ChatCommand{
		{
			Feature: "voice", Command: "invite",
			Model: feature.ModelHint{Name: "voice_invite", Description: "Invite users", Priority: 10},
			Parameters: []feature.Parameter{{
				Name: "users", Summary: "long human summary", ModelSummary: "Members to invite", Type: feature.ParameterList,
				Required: true,
			}},
		},
		{
			Feature: "voice", Command: "mine",
			Model: feature.ModelHint{Name: "voice_mine", Description: "Show room", Priority: -10},
		},
		{
			Feature: "voice", Command: "create",
			Model: feature.ModelHint{Name: "voice_create", Description: "Create room"},
			Parameters: []feature.Parameter{
				{
					Name: "visibility", Summary: "human", ModelSummary: "Room visibility", Type: feature.ParameterEnum,
					Required: true, Values: []string{"private", "public"},
				},
				{Name: "users", Summary: "optional human", ModelSummary: "Optional invitees", Type: feature.ParameterList},
			},
		},
	}}
	catalog, err := buildTurnCatalog(view)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.commands) != 3 {
		t.Fatalf("actions = %d, want 3", len(catalog.commands))
	}
	if catalog.commands[0].Model.Name != "voice_mine" {
		t.Fatalf("priority ordering = %s, want voice_mine first", catalog.commands[0].Model.Name)
	}
	if len(catalog.tools) != 5 || catalog.tools[3].Function.Name != feature.ModelToolHelp || catalog.tools[4].Function.Name != feature.ModelToolAskUser {
		t.Fatalf("tools = %#v, want 3 actions, help and ask_user", catalog.tools)
	}
	encodeTools := func(tools []toolDefinition) string {
		t.Helper()
		raw, err := json.Marshal(tools)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	encoded := encodeTools(catalog.tools)
	for _, want := range []string{
		`"name":"voice_invite"`,
		`"description":"Invite users"`,
		`"description":"Members to invite"`,
		`"name":"voice_create"`,
		`"description":"Create room"`,
		`"enum":["private","public"]`,
		`"required":["visibility"]`,
		`"additionalProperties":false`,
		`"name":"butler_help"`,
		`"name":"ask_user"`,
	} {
		if !strings.Contains(encoded, want) {
			t.Fatalf("tool catalog missing %q: %s", want, encoded)
		}
	}
	for _, forbidden := range []string{"long human summary", "optional human", "propertyOrdering", `"target"`, `"schema"`, "response_format"} {
		if strings.Contains(catalog.prompt, forbidden) || strings.Contains(encoded, forbidden) {
			t.Fatalf("tool catalog contains forbidden %q", forbidden)
		}
	}
	if catalog.toolBytes <= len(encoded) {
		t.Fatalf("toolBytes = %d does not include JSON size %d and template reserve", catalog.toolBytes, len(encoded))
	}
}

func TestFixedSystemPromptStaysConciseAndCoversPolicy(t *testing.T) {
	if words := len(strings.Fields(systemPrompt)); words > 80 {
		t.Fatalf("fixed system prompt has %d words, want <= 80: %s", words, systemPrompt)
	}
	for _, want := range []string{
		"Only call listed tools",
		"plain text from verified context",
		"Use ask_user only for a missing choice",
		"pending action",
		"Never invent rooms, Spaces, users or state",
		"Never claim changes without an action",
		"Never disable or delete unless asked",
		"most specific tool",
		"Targets are fixed by Butler",
		"Never echo the user",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Fatalf("fixed system prompt is missing rule %q: %s", want, systemPrompt)
		}
	}
}

func TestTurnCatalogIsDeterministicForTheSameScope(t *testing.T) {
	view := command.ChatView{Commands: []command.ChatCommand{{
		Feature: "voice", Command: "list",
		Model: feature.ModelHint{Name: "voice_list", Description: "List rooms", Priority: 5},
	}}}
	first, err := buildTurnCatalog(view)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildTurnCatalog(view)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first.tools)
	secondJSON, _ := json.Marshal(second.tools)
	if first.prompt != second.prompt || string(firstJSON) != string(secondJSON) || first.toolBytes != second.toolBytes {
		t.Fatalf("catalog changed between equal scopes")
	}
}

func TestResponseToolSchemaEnforcesRequiredAndOptionalFields(t *testing.T) {
	catalog, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{
		Feature: "voice", Command: "create", Model: feature.ModelHint{Name: "voice_create", Description: "Create room"},
		Parameters: []feature.Parameter{
			{Name: "visibility", Type: feature.ParameterEnum, Required: true, Values: []string{"private", "public"}},
			{Name: "users", Type: feature.ParameterList},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.tools) != 3 || catalog.tools[0].Function.Name != "voice_create" {
		t.Fatalf("tools = %#v", catalog.tools)
	}
	params := catalog.tools[0].Function.Parameters
	if params["additionalProperties"] != false {
		t.Fatalf("parameters allow extra fields: %#v", params)
	}
	required := params["required"].([]string)
	if len(required) != 1 || required[0] != "visibility" {
		t.Fatalf("required = %#v, want visibility", required)
	}
	props := params["properties"].(map[string]any)
	visibility := props["visibility"].(map[string]any)
	if len(visibility["enum"].([]string)) != 2 {
		t.Fatalf("visibility schema = %#v", visibility)
	}
	if _, exists := props["users"].(map[string]any)["enum"]; exists {
		t.Fatalf("optional users unexpectedly enum: %#v", props["users"])
	}
	if _, ok := props["target"]; ok {
		t.Fatal("action schema unexpectedly exposes a model-selected target")
	}
	askParams := catalog.tools[2].Function.Parameters
	askProps := askParams["properties"].(map[string]any)
	action := askProps["action"].(map[string]any)
	if len(action["enum"].([]string)) != 1 || action["enum"].([]string)[0] != "voice_create" {
		t.Fatalf("ask_user action enum = %#v", action)
	}
}

func TestBuildTurnCatalogRejectsMissingOrCollidingNames(t *testing.T) {
	if _, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{Feature: "p", Command: "x"}}}); err == nil {
		t.Fatal("accepted command without model action name")
	}
	if _, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{
		{Feature: "p", Command: "x", Model: feature.ModelHint{Name: "probe", Description: "a"}},
		{Feature: "p", Command: "y", Model: feature.ModelHint{Name: "probe", Description: "b"}},
	}}); err == nil {
		t.Fatal("accepted colliding model action names")
	}
	for _, reserved := range []string{feature.ModelToolAskUser, feature.ModelToolHelp} {
		if _, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{
			Feature: "p", Command: "x", Model: feature.ModelHint{Name: reserved, Description: "x"},
		}}}); err == nil {
			t.Fatalf("accepted reserved model action name %q", reserved)
		}
	}
}

// TestCompiledChatCatalogFitsPromptBudget builds the largest possible chat
// catalog from every chat-exposed compiled feature. Tool JSON is sent inside
// the chat template, so the same byte budget includes its conservative
// envelope and serialized size. The deployment plan measures actual rendered
// tokens with llama.cpp's tokenizer.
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
		spacelinks.New(),
		reminder.New(),
	} {
		if err := reg.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	view := command.ChatView{Context: command.ChatContext{
		Location: `Room "General" in Space "Community"`,
		Facts: []string{
			`No active voice room.`,
			`Cannot create voice rooms here; an owner must configure a request channel.`,
		},
	}}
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
				Command:    spec.ID(),
				Parameters: append([]feature.Parameter(nil), spec.Parameters...),
				Model:      *spec.Model,
			})
		}
	}
	if len(view.Commands) == 0 {
		t.Fatal("compiled catalog has no chat commands")
	}
	catalog, err := buildTurnCatalog(view)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults().Assistant
	svc := New(cfg, nil, log)
	worst := command.ChatMessage{
		Body: strings.Repeat("x", 255),
		Clarification: &command.Clarification{
			Question: strings.Repeat("q", command.MaxClarificationQuestionChars),
			Remember: strings.Repeat("r", command.MaxClarificationRememberChars),
			Users:    strings.Repeat("u", command.MaxClarificationUsersChars),
			Action: &command.PendingAction{
				Name: "voice_create", Feature: "voice-rooms", Command: "voice/room/create",
				Arguments: map[string]string{"users": "alice,bob"},
			},
		},
	}
	messages, err := svc.messages(worst, catalog, strings.Repeat("c", 200))
	if err != nil {
		t.Fatalf("compiled catalog does not fit default prompt budget: %v (commands=%d, tools=%d bytes, budget=%d)",
			err, len(view.Commands), catalog.toolBytes, svc.promptBudgetByte)
	}
	total := len(messages[0].Content) + catalog.toolBytes + len(messages[1].Content)
	t.Logf("compiled chat catalog: %d commands, %d tool bytes, total worst prompt %d bytes, budget %d bytes",
		len(view.Commands), catalog.toolBytes, total, svc.promptBudgetByte)
	if total > svc.promptBudgetByte {
		t.Fatalf("compiled prompt = %d bytes, budget = %d", total, svc.promptBudgetByte)
	}
	if !strings.Contains(messages[1].Content, "Act: voice_create users=alice,bob") {
		t.Fatalf("budgeted clarification lost pending action: %q", messages[1].Content)
	}
}
