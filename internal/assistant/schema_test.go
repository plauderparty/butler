// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"testing"

	feature "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/spaces"
)

func TestSchemaProjectsParametersAndRequiredness(t *testing.T) {
	handler := func(_ context.Context, _ *feature.CommandContext) (feature.Response, error) {
		return feature.Response{}, nil
	}
	catalog := []commandDef{{
		id: "probe.change",
		spec: feature.CommandSpec{
			Name: "change", Summary: "Change one thing", Effect: feature.EffectChange,
			Targets: []spaces.Kind{spaces.KindSpace},
			Parameters: []feature.Parameter{
				{Name: "mode", Summary: "Mode", Type: feature.ParameterEnum, Required: true, Values: []string{"on", "off"}},
				{Name: "user", Summary: "User", Type: feature.ParameterUser},
			},
			Handler: handler,
		},
	}}
	raw, err := buildResponseSchema(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, exists := doc["oneOf"]; exists {
		t.Fatal("schema uses oneOf, which llama.cpp does not support")
	}
	alternatives, ok := doc["anyOf"].([]any)
	if !ok || len(alternatives) != 2 {
		t.Fatalf("anyOf alternatives = %#v", doc["anyOf"])
	}
	first := alternatives[0].(map[string]any)
	props := first["properties"].(map[string]any)
	args := props["arguments"].(map[string]any)
	required := args["required"].([]any)
	if len(required) != 1 || required[0] != "mode" {
		t.Fatalf("required args = %#v", required)
	}
	mode := args["properties"].(map[string]any)["mode"].(map[string]any)
	if got := mode["enum"].([]any); len(got) != 2 || got[0] != "on" {
		t.Fatalf("enum = %#v", got)
	}
	target := props["target"].(map[string]any)
	targetKinds := target["properties"].(map[string]any)["kind"].(map[string]any)["enum"].([]any)
	if len(targetKinds) != 1 || targetKinds[0] != "space" {
		t.Fatalf("target kinds = %#v", targetKinds)
	}
	prompt := buildSystemPrompt(catalog, command.ChatView{})
	if !containsText(prompt, "probe.change") || !containsText(prompt, "mode (required)") || !containsText(prompt, "user (optional)") {
		t.Fatalf("prompt lacks generated command metadata:\n%s", prompt)
	}
}

func containsText(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
