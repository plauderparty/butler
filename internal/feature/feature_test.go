// SPDX-License-Identifier: GPL-3.0-or-later

package feature

import (
	"context"
	"testing"

	"github.com/plauderparty/butler/internal/spaces"
)

func TestValidateArgumentsNormalisesEnumsAndEnforcesDeclarations(t *testing.T) {
	handler := func(context.Context, *CommandContext) (Response, error) { return Response{}, nil }
	spec := CommandSpec{
		Name: "sample", Summary: "sample", Effect: EffectReadOnly, Handler: handler,
		Parameters: []Parameter{
			{Name: "mode", Summary: "mode", Type: ParameterEnum, Required: true, Values: []string{"confirm", "cancel"}},
			{Name: "user", Summary: "user", Type: ParameterUser},
		},
	}
	if err := validateCommandSpec(spec); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	args, err := spec.ValidateArguments(map[string]string{"mode": "CONFIRM", "user": "@alice:test"})
	if err != nil || args.String("mode") != "confirm" || args.String("user") != "@alice:test" {
		t.Fatalf("args=%v err=%v", args, err)
	}
	if _, err := spec.ValidateArguments(map[string]string{}); err == nil {
		t.Fatal("missing required parameter accepted")
	}
	if _, err := spec.ValidateArguments(map[string]string{"mode": "confirm", "extra": "x"}); err == nil {
		t.Fatal("unknown parameter accepted")
	}
	if _, err := spec.ValidateArguments(map[string]string{"mode": "confirm", "user": "two words"}); err == nil {
		t.Fatal("multi-token parameter accepted")
	}
	if _, err := spec.ValidateArguments(map[string]string{"mode": "other"}); err == nil {
		t.Fatal("invalid enum accepted")
	}
}

func TestCommandRegistrationRequiresExplicitEffectAndTargets(t *testing.T) {
	handler := func(context.Context, *CommandContext) (Response, error) { return Response{}, nil }
	for name, spec := range map[string]CommandSpec{
		"no effect":    {Name: "x", Summary: "x", Handler: handler},
		"no summary":   {Name: "x", Effect: EffectReadOnly, Handler: handler},
		"bad target":   {Name: "x", Summary: "x", Effect: EffectReadOnly, Targets: []spaces.Kind{"planet"}, Handler: handler},
		"bad enum":     {Name: "x", Summary: "x", Effect: EffectReadOnly, Parameters: []Parameter{{Name: "mode", Summary: "m", Type: ParameterEnum}}, Handler: handler},
		"duplicate":    {Name: "x", Summary: "x", Effect: EffectReadOnly, Parameters: []Parameter{{Name: "a", Summary: "a", Type: ParameterWord}, {Name: "a", Summary: "b", Type: ParameterWord}}, Handler: handler},
		"nil handler":  {Name: "x", Summary: "x", Effect: EffectReadOnly},
		"missing name": {Summary: "x", Effect: EffectReadOnly, Handler: handler},
	} {
		if err := validateCommandSpec(spec); err == nil {
			t.Fatalf("%s: invalid command spec accepted", name)
		}
	}
}

func TestHostChatTriggerValidationAndDuplicate(t *testing.T) {
	host := &Host{key: "probe", commands: make(map[string]CommandSpec)}
	match := func(text string) (string, bool) { return text, true }
	if err := host.ChatTrigger(ChatTrigger{Name: "Bad Name", Match: match}); err == nil {
		t.Fatal("invalid trigger name accepted")
	}
	if err := host.ChatTrigger(ChatTrigger{Name: "keyword"}); err == nil {
		t.Fatal("trigger without matcher accepted")
	}
	if err := host.ChatTrigger(ChatTrigger{Name: "keyword", Match: match}); err != nil {
		t.Fatalf("valid trigger rejected: %v", err)
	}
	if err := host.ChatTrigger(ChatTrigger{Name: "keyword", Match: match}); err == nil {
		t.Fatal("duplicate trigger accepted")
	}
}
