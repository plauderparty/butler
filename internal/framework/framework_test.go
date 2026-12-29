// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"strings"
	"testing"
)

func TestListParameterCanonicalisationAndBounds(t *testing.T) {
	spec := CommandSpec{
		Name: "invite", Summary: "invite users", Effect: EffectChange,
		Handler: func(context.Context, *CommandContext) (Response, error) { return Response{}, nil },
		Parameters: []Parameter{{
			Name: "users", Summary: "users", Type: ParameterList, Required: true,
		}},
	}
	args, err := spec.ValidateArguments(map[string]string{"users": "@a:test, @b:test   @c:test"})
	if err != nil {
		t.Fatal(err)
	}
	if args.String("users") != "@a:test,@b:test,@c:test" {
		t.Fatalf("canonical users = %q", args.String("users"))
	}
	if _, err := spec.ValidateArguments(map[string]string{"users": "bad\x00user"}); err == nil {
		t.Fatal("control characters accepted in list parameter")
	}
	tooMany := strings.TrimSuffix(strings.Repeat("u,", MaxListParameterItems+1), ",")
	if _, err := spec.ValidateArguments(map[string]string{"users": tooMany}); err == nil {
		t.Fatal("oversized list parameter accepted")
	}
}

func TestListParameterMustBeLast(t *testing.T) {
	spec := CommandSpec{
		Name: "bad", Summary: "bad", Effect: EffectChange,
		Handler: func(context.Context, *CommandContext) (Response, error) { return Response{}, nil },
		Parameters: []Parameter{
			{Name: "users", Summary: "users", Type: ParameterList, Required: true},
			{Name: "mode", Summary: "mode", Type: ParameterEnum, Values: []string{"a"}},
		},
	}
	if err := validateCommandSpec(spec); err == nil {
		t.Fatal("list parameter that is not last was accepted")
	}
}
