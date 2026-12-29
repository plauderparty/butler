// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"testing"

	"github.com/plauderparty/butler/internal/framework"
)

func TestListParameterConsumesRemainingPositionalArguments(t *testing.T) {
	spec := framework.CommandSpec{
		Name: "create", Summary: "create", Effect: framework.EffectChange,
		Handler: func(context.Context, *framework.CommandContext) (framework.Response, error) {
			return framework.Response{}, nil
		},
		Parameters: []framework.Parameter{
			{Name: "visibility", Summary: "visibility", Type: framework.ParameterEnum, Required: true, Values: []string{"private", "public"}},
			{Name: "users", Summary: "users", Type: framework.ParameterList},
		},
	}
	args, err := parseCLIArguments(spec, []string{"public", "@a:test", "@b:test"})
	if err != nil {
		t.Fatal(err)
	}
	if args.String("visibility") != "public" || args.String("users") != "@a:test,@b:test" {
		t.Fatalf("parsed args = %+v", args)
	}
	if _, err := parseCLIArguments(spec, []string{"public"}); err != nil {
		t.Fatalf("missing optional list should be allowed: %v", err)
	}
	if _, err := parseCLIArguments(spec, []string{"private", "bad\x00"}); err == nil {
		t.Fatal("control character list argument accepted")
	}
}
