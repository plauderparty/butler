// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"encoding/json"
	"testing"

	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

func protocolCatalog(t *testing.T) turnCatalog {
	t.Helper()
	catalog, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{
		Feature: "voice-rooms", Command: "voice/room/create",
		Model: feature.ModelHint{Name: "voice_create", Description: "Create a voice room in a chosen sub-Space"},
		Parameters: []feature.Parameter{
			{Name: "visibility", Type: feature.ParameterEnum, Required: true, Values: []string{"private", "public"}},
			{Name: "subspace", Type: feature.ParameterWord, Required: true},
			{Name: "users", Type: feature.ParameterList},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func nativeTool(name string, args any) modelResponse {
	raw, _ := json.Marshal(args)
	return modelResponse{ToolCalls: []modelToolCall{{
		Type:     "function",
		Function: modelFunctionCall{Name: name, Arguments: raw},
	}}}
}

func TestParseModelTurnAcceptsNativeActionAskAndReply(t *testing.T) {
	catalog := protocolCatalog(t)
	turn, err := parseModelTurn(nativeTool("voice_create", map[string]string{"visibility": "private", "subspace": "Ops"}), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Action == nil || turn.Action.Feature != "voice-rooms" || turn.Action.Command != "voice/room/create" ||
		turn.Action.Arguments["visibility"] != "private" || turn.Action.Arguments["subspace"] != "Ops" {
		t.Fatalf("action = %+v", turn.Action)
	}
	// Enum values are canonicalized case-insensitively.
	turn, err = parseModelTurn(nativeTool("voice_create", map[string]string{"visibility": "PUBLIC", "subspace": "Ops"}), catalog)
	if err != nil || turn.Action == nil || turn.Action.Arguments["visibility"] != "public" {
		t.Fatalf("canonical action = %+v, %v", turn, err)
	}
	turn, err = parseModelTurn(nativeTool(feature.ModelToolAskUser, map[string]any{
		"question": "Public or private?",
		"action":   "voice_create",
		"args":     map[string]string{"users": "alice"},
		"remember": "voice room",
	}), catalog)
	if err != nil || turn.Ask == nil || turn.Ask.Question != "Public or private?" || turn.Ask.Remember != "voice room" {
		t.Fatalf("ask = %+v, %v", turn, err)
	}
	if turn.Ask.Action == nil || turn.Ask.Action.Name != "voice_create" || turn.Ask.Action.Feature != "voice-rooms" ||
		turn.Ask.Action.Command != "voice/room/create" || turn.Ask.Action.Arguments["users"] != "alice" {
		t.Fatalf("pending action = %+v", turn.Ask.Action)
	}
	turn, err = parseModelTurn(modelResponse{Content: "At your service."}, catalog)
	if err != nil || turn.Reply != "At your service." {
		t.Fatalf("reply = %+v, %v", turn, err)
	}
}

func TestParseModelTurnRejectsMalformedOrUnauthorizedOutput(t *testing.T) {
	catalog := protocolCatalog(t)
	cases := map[string]modelResponse{
		"multiple tool calls": {ToolCalls: []modelToolCall{
			nativeTool("voice_create", map[string]string{"visibility": "private", "subspace": "Ops"}).ToolCalls[0],
			nativeTool("voice_create", map[string]string{"visibility": "public", "subspace": "Ops"}).ToolCalls[0],
		}},
		"text and tool call": {Content: "Sure", ToolCalls: nativeTool("voice_create", map[string]string{"visibility": "private", "subspace": "Ops"}).ToolCalls},
		"unknown action":     nativeTool("voice_delete_all", map[string]string{}),
		"missing required":   nativeTool("voice_create", map[string]string{"visibility": "private"}),
		"unknown argument":   nativeTool("voice_create", map[string]string{"visibility": "private", "subspace": "Ops", "evil": "x"}),
		"invalid enum":       nativeTool("voice_create", map[string]string{"visibility": "secret", "subspace": "Ops"}),
		"wrong argument type": nativeTool("voice_create", map[string]any{
			"visibility": "private", "subspace": 3,
		}),
		"empty question":           nativeTool(feature.ModelToolAskUser, map[string]any{"question": ""}),
		"unknown ask field":        nativeTool(feature.ModelToolAskUser, map[string]any{"question": "Which?", "target": "Team"}),
		"ask pending unknown":      nativeTool(feature.ModelToolAskUser, map[string]any{"question": "Which?", "action": "missing"}),
		"ask args without action":  nativeTool(feature.ModelToolAskUser, map[string]any{"question": "Which?", "args": map[string]string{"users": "a"}}),
		"ask invalid pending args": nativeTool(feature.ModelToolAskUser, map[string]any{"question": "Which?", "action": "voice_create", "args": map[string]string{"evil": "x"}}),
		"bare action text":         {Content: "voice_create sub-space-1"},
		"structured json content":  {Content: `{"say":"hello"}`},
		"unknown tool type":        {ToolCalls: []modelToolCall{{Type: "custom", Function: nativeTool("voice_create", map[string]string{"visibility": "private", "subspace": "Ops"}).ToolCalls[0].Function}}},
		"empty response":           {},
	}
	for name, response := range cases {
		if _, err := parseModelTurn(response, catalog); err == nil {
			t.Fatalf("%s: accepted %#v", name, response)
		}
	}
}

func TestParseModelTurnAllowsReplyMentioningActionNameInProse(t *testing.T) {
	catalog := protocolCatalog(t)
	if _, err := parseModelTurn(modelResponse{Content: "The voice_create action is available."}, catalog); err != nil {
		t.Fatalf("rejected ordinary prose: %v", err)
	}
}
