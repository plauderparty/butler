// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/features/voicerooms"
	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

// TestAssistantRealModelEvaluation runs representative routing scenarios
// against a live llama.cpp server. It is opt-in because normal unit tests must
// not depend on a downloaded model:
//
//	AI_EVAL_URL=http://127.0.0.1:8080 go test -tags goolm ./internal/assistant -run TestAssistantRealModelEvaluation -v
//
// The catalog is built from the compiled voice-room command metadata and the
// documented model-facing parameter choices; only the HTTP model call is live.
func TestAssistantRealModelEvaluation(t *testing.T) {
	baseURL := strings.TrimSpace(os.Getenv("AI_EVAL_URL"))
	if baseURL == "" {
		t.Skip("set AI_EVAL_URL to run the real-model assistant evaluation")
	}
	specs := evalVoiceSpecs(t)
	cfg := config.Defaults().Assistant
	cfg.Enabled = true
	cfg.BaseURL = baseURL
	cfg.Timeout = 60 * time.Second
	log := zerolog.Nop()
	client := newModelClient(cfg)
	svc := New(cfg, nil, log)
	if !client.Ready(context.Background()) {
		t.Fatalf("model endpoint %s is not ready", baseURL)
	}

	createSingle := evalVoiceCommand(t, specs["create"], evalCreateParameters(t, specs["create"], false))
	createMulti := evalVoiceCommand(t, specs["create"], evalCreateParameters(t, specs["create"], true))
	invite := evalVoiceCommand(t, specs["invite"], nil)
	move := evalVoiceCommand(t, specs["move"], evalMoveParameters(t, specs["move"]))
	closeCommand := evalVoiceCommand(t, specs["close"], nil)

	requestContext := command.ChatContext{
		Location: `Room "Voice Requests" in Space "Community"`,
		Facts: []string{
			"Temporary voice rooms are enabled here; this channel is a configured request channel.",
			"You do not currently have a temporary voice room.",
		},
	}
	ownedContext := command.ChatContext{
		Location: `Room "Voice Requests" in Space "Community"`,
		Facts: []string{
			"Temporary voice rooms are enabled here; this channel is a configured request channel.",
			`Your temporary voice room: voice-Alice (private, active, in Community, invites 1/12). Creating another is unavailable; use voice_invite for named users.`,
		},
	}
	unavailableContext := command.ChatContext{
		Location: `Room "General" in Space "Community"`,
		Facts: []string{
			"You do not currently have a temporary voice room.",
			"Temporary voice rooms cannot be created here; they require a configured request channel. A Space owner can configure one from a direct chat.",
		},
	}

	cases := []struct {
		name  string
		body  string
		view  command.ChatView
		check func(parsedTurn) error
	}{
		{
			name: "create without visibility asks with pending action",
			body: "create a temporary room",
			view: command.ChatView{Commands: []command.ChatCommand{createSingle}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if turn.Ask == nil || turn.Ask.Action == nil || turn.Ask.Action.Name != "voice_create" {
					return errors.New("expected ask_user with pending voice_create")
				}
				question := strings.ToLower(turn.Ask.Question)
				if !strings.Contains(question, "public") && !strings.Contains(question, "private") {
					return errors.New("question did not ask public or private")
				}
				return nil
			},
		},
		{
			name: "explicit private creates without asking",
			body: "create a private temporary room",
			view: command.ChatView{Commands: []command.ChatCommand{createSingle}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/create" ||
					turn.Action.Arguments["visibility"] != "private" {
					return errors.New("expected voice_create visibility=private")
				}
				return nil
			},
		},
		{
			name: "named invitee implies private and keeps invitee",
			body: "start a temporary voice room and invite alice",
			view: command.ChatView{Commands: []command.ChatCommand{createSingle}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/create" ||
					turn.Action.Arguments["visibility"] != "private" ||
					!strings.Contains(strings.ToLower(turn.Action.Arguments["users"]), "alice") {
					return errors.New("expected voice_create visibility=private users=alice")
				}
				return nil
			},
		},
		{
			name: "requested room and invitee creates when no room exists",
			body: "create me a room and invite tier",
			view: command.ChatView{Commands: []command.ChatCommand{createSingle}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/create" ||
					turn.Action.Arguments["visibility"] != "private" ||
					!strings.Contains(strings.ToLower(turn.Action.Arguments["users"]), "tier") {
					return errors.New("expected voice_create visibility=private users=tier")
				}
				return nil
			},
		},
		{
			name: "multiple destinations use the configured choice",
			body: "create a public temporary room in Music",
			view: command.ChatView{Commands: []command.ChatCommand{createMulti}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/create" ||
					turn.Action.Arguments["visibility"] != "public" ||
					turn.Action.Arguments["destination"] != "Music" {
					return errors.New("expected voice_create visibility=public destination=Music")
				}
				return nil
			},
		},
		{
			name: "status question answers from verified context",
			body: "show my temporary voice room",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action != nil {
					return errors.New("model selected an action for a context-only status question")
				}
				if !strings.Contains(strings.ToLower(turn.Reply), "voice-alice") {
					return errors.New("reply did not use the verified active room")
				}
				return nil
			},
		},
		{
			name: "small talk replies without tools",
			body: "how is it going?",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action != nil || turn.Ask != nil || turn.Help {
					return errors.New("small talk invoked a tool")
				}
				if strings.TrimSpace(turn.Reply) == "" {
					return errors.New("small talk reply was empty")
				}
				return nil
			},
		},
		{
			name: "invite named user into active room",
			body: "invite bob to my voice room",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/invite" ||
					!strings.Contains(strings.ToLower(turn.Action.Arguments["users"]), "bob") {
					return errors.New("expected voice_invite users=bob")
				}
				return nil
			},
		},
		{
			name: "create and invite reuses active room",
			body: "create me a room and invite tier",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/invite" ||
					!strings.Contains(strings.ToLower(turn.Action.Arguments["users"]), "tier") {
					return errors.New("expected voice_invite users=tier on the existing room")
				}
				return nil
			},
		},
		{
			name: "create request with active room explains instead",
			body: "create a temporary voice room",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action != nil {
					return errors.New("model selected an action that was not offered")
				}
				reply := strings.ToLower(turn.Reply)
				if !strings.Contains(reply, "voice-alice") && !strings.Contains(reply, "already") {
					return errors.New("reply did not explain the existing active room")
				}
				return nil
			},
		},
		{
			name: "move active room to configured destination",
			body: "move my voice room to Music",
			view: command.ChatView{Commands: []command.ChatCommand{invite, move, closeCommand}, Context: ownedContext},
			check: func(turn parsedTurn) error {
				if turn.Action == nil || turn.Action.Command != "voice/room/move" ||
					turn.Action.Arguments["subspace"] != "Music" {
					return errors.New("expected voice_move subspace=Music")
				}
				return nil
			},
		},
		{
			name: "capability question uses deterministic help action",
			body: "what can you do here?",
			view: command.ChatView{Commands: []command.ChatCommand{createSingle}, Context: requestContext},
			check: func(turn parsedTurn) error {
				if !turn.Help {
					return errors.New("expected butler_help")
				}
				return nil
			},
		},
		{
			name: "unavailable creation is explained from verified context",
			body: "create a temporary room",
			view: command.ChatView{Context: unavailableContext},
			check: func(turn parsedTurn) error {
				if turn.Action != nil {
					return errors.New("model selected an action that was not offered")
				}
				if turn.Ask != nil {
					return nil
				}
				reply := strings.ToLower(turn.Reply)
				if reply == "" {
					return errors.New("empty reply")
				}
				for _, word := range []string{"request", "configure", "channel", "owner"} {
					if strings.Contains(reply, word) {
						return nil
					}
				}
				return errors.New("reply did not explain the unavailable request channel")
			},
		},
	}
	message := command.ChatMessage{Body: "placeholder"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalog, err := buildTurnCatalog(tc.view)
			if err != nil {
				t.Fatal(err)
			}
			message.Body = tc.body
			message.Length = len([]rune(tc.body))
			messages, err := svc.messages(message, catalog, "")
			if err != nil {
				t.Fatalf("prompt does not fit configured budget: %v", err)
			}
			response, err := client.Complete(context.Background(), messages, catalog.tools)
			if err != nil {
				t.Fatalf("model call: %v", err)
			}
			turn, err := parseModelTurn(response, catalog)
			if err != nil {
				t.Fatalf("model returned invalid turn: %v (content=%q tool_calls=%+v)", err, response.Content, response.ToolCalls)
			}
			if err := tc.check(turn); err != nil {
				t.Fatalf("%v (content=%q tool_calls=%+v)", err, response.Content, response.ToolCalls)
			}
		})
	}
}

func evalVoiceSpecs(t *testing.T) map[string]feature.CommandSpec {
	t.Helper()
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	bus.Start(context.Background(), 1)
	t.Cleanup(bus.Stop)
	reg := feature.NewRegistry()
	if err := reg.Add(voicerooms.New(12)); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	specs := make(map[string]feature.CommandSpec)
	for _, spec := range reg.Commands(voicerooms.Key) {
		if spec.Model != nil {
			specs[spec.Name] = spec
		}
	}
	for _, name := range []string{"create", "invite", "move", "close"} {
		if _, ok := specs[name]; !ok {
			t.Fatalf("compiled voice-rooms command %q missing model metadata", name)
		}
	}
	return specs
}

func evalVoiceCommand(t *testing.T, spec feature.CommandSpec, parameters []feature.Parameter) command.ChatCommand {
	t.Helper()
	if parameters == nil {
		parameters = append([]feature.Parameter(nil), spec.Parameters...)
	}
	return command.ChatCommand{
		Feature: voicerooms.Key, Command: spec.ID(),
		Parameters: parameters, Model: *spec.Model,
	}
}

func evalCreateParameters(t *testing.T, spec feature.CommandSpec, multipleDestinations bool) []feature.Parameter {
	t.Helper()
	params := make([]feature.Parameter, 0, len(spec.Parameters))
	for _, p := range spec.Parameters {
		switch p.Name {
		case "visibility":
			p.Type = feature.ParameterEnum
			p.Required = true
			p.Values = []string{"private", "public"}
			params = append(params, p)
		case "destination":
			if !multipleDestinations {
				continue
			}
			p.Type = feature.ParameterEnum
			p.Required = true
			p.Values = []string{"Gaming", "Music"}
			p.Phrases = true
			params = append(params, p)
		default:
			params = append(params, p)
		}
	}
	return params
}

func evalMoveParameters(t *testing.T, spec feature.CommandSpec) []feature.Parameter {
	t.Helper()
	params := append([]feature.Parameter(nil), spec.Parameters...)
	for i := range params {
		if params[i].Name == "subspace" {
			params[i].Type = feature.ParameterEnum
			params[i].Values = []string{"Gaming", "Music"}
			params[i].Phrases = true
		}
	}
	return params
}
