// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"testing"

	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

func protocolCatalog(t *testing.T) turnCatalog {
	t.Helper()
	catalog, err := buildTurnCatalog(command.ChatView{Commands: []command.ChatCommand{{
		Feature: "voice-rooms", Command: "create",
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

func TestParseModelTurnAcceptsStructuredActionAskAndReply(t *testing.T) {
	catalog := protocolCatalog(t)
	turn, err := parseModelTurn(`{"do":"voice_create","args":{"visibility":"private","subspace":"Ops"}}`, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Action == nil || turn.Action.Arguments["visibility"] != "private" ||
		turn.Action.Arguments["subspace"] != "Ops" {
		t.Fatalf("action = %+v", turn.Action)
	}
	turn, err = parseModelTurn(`{"ask":"Public or private?","remember":"voice room"}`, catalog)
	if err != nil || turn.Ask == nil || turn.Ask.Question != "Public or private?" || turn.Ask.Remember != "voice room" {
		t.Fatalf("ask = %+v, %v", turn, err)
	}
	turn, err = parseModelTurn(`{"say":"At your service."}`, catalog)
	if err != nil || turn.Reply != "At your service." {
		t.Fatalf("reply = %+v, %v", turn, err)
	}
}

func TestParseModelTurnRejectsMalformedOrUnauthorizedOutput(t *testing.T) {
	catalog := protocolCatalog(t)
	for name, content := range map[string]string{
		"bare action text":         "voice_create sub-space-1",
		"bare json action":         `{"do":"voice_create","args":{"visibility":"private","subspace":"Ops"}} trailing`,
		"unknown action":           `{"do":"voice_delete_all"}`,
		"missing required":         `{"do":"voice_create","args":{"visibility":"private"}}`,
		"unknown argument":         `{"do":"voice_create","args":{"visibility":"private","subspace":"Ops","evil":"x"}}`,
		"invalid enum":             `{"do":"voice_create","args":{"visibility":"secret","subspace":"Ops"}}`,
		"wrong argument type":      `{"do":"voice_create","args":{"visibility":"private","subspace":3}}`,
		"extra action field":       `{"do":"voice_create","args":{"visibility":"private","subspace":"Ops"},"say":"hello"}`,
		"multiple modes":           `{"do":"voice_create","args":{"visibility":"private","subspace":"Ops"},"say":"hello"}`,
		"unknown top-level field":  `{"say":"hello","tool":"x"}`,
		"empty question":           `{"ask":""}`,
		"question with action key": `{"ask":"Which?","do":"voice_create"}`,
		"action disguised as say":  `{"say":"voice_create sub-space-1"}`,
		"unexpected target field":  `{"do":"voice_create","args":{"visibility":"private","subspace":"Ops"},"target":"Team"}`,
	} {
		if _, err := parseModelTurn(content, catalog); err == nil {
			t.Fatalf("%s: accepted %q", name, content)
		}
	}
}

func TestParseModelTurnAllowsReplyMentioningActionNameInProse(t *testing.T) {
	catalog := protocolCatalog(t)
	if _, err := parseModelTurn(`{"say":"The voice_create action is available."}`, catalog); err != nil {
		t.Fatalf("rejected ordinary prose: %v", err)
	}
}
