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

func TestBuildTurnCatalogUsesCompactExecutableActions(t *testing.T) {
	view := command.ChatView{Commands: []command.ChatCommand{
		{
			Feature: "voice", Command: "invite",
			Model: feature.ModelHint{Name: "voice_invite", Description: "Invite users", Priority: 10},
			Parameters: []feature.Parameter{{
				Name: "users", Summary: "long human summary", Type: feature.ParameterList,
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
					Name: "visibility", Summary: "human", Type: feature.ParameterEnum,
					Required: true, Values: []string{"private", "public"},
				},
				{Name: "users", Summary: "optional human", Type: feature.ParameterList},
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
	if catalog.commands[0].item.Model.Name != "voice_mine" {
		t.Fatalf("priority ordering = %s, want voice_mine first", catalog.commands[0].item.Model.Name)
	}
	for _, forbidden := range []string{"long human summary", "comma-separated usernames", "optional human", "Required.", "This changes state", "This is read-only", "additionalProperties"} {
		if strings.Contains(catalog.prompt, forbidden) {
			t.Fatalf("prompt contains %q:\n%s", forbidden, catalog.prompt)
		}
	}
	for _, want := range []string{
		"voice_invite users - Invite users",
		"voice_mine - Show room",
		"voice_create visibility=private|public [users] - Create room",
	} {
		if !strings.Contains(catalog.prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, catalog.prompt)
		}
	}
	schema, err := json.Marshal(catalog.schema)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(schema)
	if strings.Contains(encoded, "butler_voice") || strings.Contains(encoded, "tool") {
		t.Fatalf("legacy tool schema leaked: %s", encoded)
	}
	if !strings.Contains(encoded, `"const":"voice_create"`) {
		t.Fatalf("action schema missing: %s", encoded)
	}
}

func TestFixedSystemPromptStaysTerse(t *testing.T) {
	if words := len(strings.Fields(systemPrompt)); words > 75 {
		t.Fatalf("fixed system prompt has %d words, want <= 75: %s", words, systemPrompt)
	}
	for _, want := range []string{
		`Use "say" for ordinary questions and chat`,
		`use "do" only for an explicit matching request`,
		`Never disable, remove or delete unless explicitly requested`,
		`Choose the most specific matching action`,
		`omit them from actions`,
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Fatalf("fixed system prompt is missing routing rule %q: %s", want, systemPrompt)
		}
	}
	for _, forbidden := range []string{"discreet", "unflappable", "wealthy household", "validates", "confirms changes"} {
		if strings.Contains(systemPrompt, forbidden) {
			t.Fatalf("fixed system prompt contains legacy prose %q", forbidden)
		}
	}
}

func TestTurnCatalogPromptIsDeterministicForTheSameScope(t *testing.T) {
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
	if !strings.HasPrefix(first.prompt, systemPrompt) {
		t.Fatalf("fixed instructions are not the prompt prefix: %s", first.prompt)
	}
	if first.prompt != second.prompt {
		t.Fatalf("prompt changed between equal scopes:\n%s\n---\n%s", first.prompt, second.prompt)
	}
	firstSchema, err := json.Marshal(first.schema)
	if err != nil {
		t.Fatal(err)
	}
	secondSchema, err := json.Marshal(second.schema)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstSchema) != string(secondSchema) {
		t.Fatalf("schema changed between equal scopes:\n%s\n---\n%s", firstSchema, secondSchema)
	}
}

func TestResponseSchemaEnforcesRequiredAndOptionalActionFields(t *testing.T) {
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
	branches := catalog.schema["oneOf"].([]any)
	var action map[string]any
	for _, branch := range branches {
		obj := branch.(map[string]any)
		props := obj["properties"].(map[string]any)
		if do, ok := props["do"].(map[string]any); ok && do["const"] == "voice_create" {
			action = obj
		}
	}
	if action == nil {
		t.Fatal("voice_create branch missing")
	}
	required := action["required"].([]string)
	if len(required) != 2 || required[1] != "args" {
		t.Fatalf("required = %#v, want do and args", required)
	}
	args := action["properties"].(map[string]any)["args"].(map[string]any)
	if args["additionalProperties"] != false {
		t.Fatalf("args allow extra fields: %#v", args)
	}
	argsRequired := args["required"].([]string)
	if len(argsRequired) != 1 || argsRequired[0] != "visibility" {
		t.Fatalf("args required = %#v", argsRequired)
	}
	props := args["properties"].(map[string]any)
	visibility := props["visibility"].(map[string]any)
	if len(visibility["enum"].([]string)) != 2 {
		t.Fatalf("visibility schema = %#v", visibility)
	}
	if _, exists := props["users"].(map[string]any)["enum"]; exists {
		t.Fatalf("optional users unexpectedly enum: %#v", props["users"])
	}
	if _, ok := action["properties"].(map[string]any)["target"]; ok {
		t.Fatal("action branch unexpectedly exposes a model-selected target")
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
	for _, reserved := range []string{"do", "ask", "say"} {
		if _, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{
			Feature: "p", Command: "x", Model: feature.ModelHint{Name: reserved, Description: "x"},
		}}}); err == nil {
			t.Fatalf("accepted reserved model action name %q", reserved)
		}
	}
}

// TestCompiledChatCatalogFitsPromptBudget builds the largest possible chat
// catalog from every compiled feature. Bytes are a conservative regression
// guard; the deployment plan measures actual rendered tokens with llama.cpp's
// tokenizer. The schema is sent only as constrained-output configuration and
// therefore does not consume prompt tokens.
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
	catalog, err := buildTurnCatalog(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(catalog.prompt, `{"name"`) || strings.Contains(catalog.prompt, `"parameters"`) {
		t.Fatalf("JSON tool schema leaked into prompt: %s", catalog.prompt)
	}
	normal, err := json.Marshal(map[string]any{
		"messages": []chatMessage{
			{Role: "system", Content: catalog.prompt},
			{Role: "user", Content: strings.Repeat("x", 255)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled chat catalog: %d commands, %d prompt/system bytes; system prompt %d bytes, %d words",
		len(view.Commands), len(normal), len(catalog.prompt), len(strings.Fields(catalog.prompt)))
	const normalBudgetBytes = 2300
	if len(normal) > normalBudgetBytes {
		t.Fatalf("chat prompt payload = %d bytes, budget = %d", len(normal), normalBudgetBytes)
	}
	note := clarificationNote(&command.Clarification{
		Question: strings.Repeat("q", command.MaxClarificationQuestionChars),
		Remember: strings.Repeat("r", command.MaxClarificationRememberChars),
		Users:    strings.Repeat("u", command.MaxClarificationUsersChars),
	})
	worst, err := json.Marshal(map[string]any{
		"messages": []chatMessage{
			{Role: "system", Content: catalog.prompt},
			{Role: "user", Content: note + "\n" + strings.Repeat("x", 255)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("worst-case clarification payload: %d bytes serialized", len(worst))
	if len(worst) > 4400 {
		t.Fatalf("worst-case clarification payload = %d bytes, budget = 4400", len(worst))
	}
}
