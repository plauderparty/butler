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

func TestTemporaryRoomMarkerRoundTripAndValidation(t *testing.T) {
	public := TemporaryRoomMarker{
		Version: TemporaryRoomMarkerVersion, Owner: "@owner:test", SpaceID: "!space:test",
		DestinationID: "!dest:test", Visibility: TemporaryRoomVisibilityPublic,
	}
	parsed, ok := ParseTemporaryRoomMarker(public.Content())
	if !ok || parsed != public || !parsed.Public() {
		t.Fatalf("public marker round trip = %+v ok=%v", parsed, ok)
	}
	private := public
	private.Visibility = TemporaryRoomVisibilityPrivate
	parsed, ok = ParseTemporaryRoomMarker(private.Content())
	if !ok || parsed.Public() {
		t.Fatalf("private marker round trip = %+v ok=%v", parsed, ok)
	}
	for _, content := range []map[string]any{
		nil,
		{},
		{"version": TemporaryRoomMarkerVersion, "owner": "@owner:test", "space_id": "!space:test", "destination_id": "!dest:test", "visibility": "secret"},
		{"version": TemporaryRoomMarkerVersion + 1, "owner": "@owner:test", "space_id": "!space:test", "destination_id": "!dest:test", "visibility": "public"},
		{"version": TemporaryRoomMarkerVersion, "owner": "", "space_id": "!space:test", "destination_id": "!dest:test", "visibility": "public"},
	} {
		if _, ok := ParseTemporaryRoomMarker(content); ok {
			t.Fatalf("accepted invalid marker content: %+v", content)
		}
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

func TestModelHintsAreBoundedAndReservedNamesRejected(t *testing.T) {
	base := CommandSpec{
		Name: "show", Summary: "show", Effect: EffectReadOnly,
		Handler: func(context.Context, *CommandContext) (Response, error) { return Response{}, nil },
	}
	for _, hint := range []*ModelHint{
		{Name: "", Description: "x"},
		{Name: ModelToolAskUser, Description: "x"},
		{Name: "bad name", Description: "x"},
		{Name: "show", Description: ""},
		{Name: "show", Description: strings.Repeat("x", MaxModelActionDescriptionLength+1)},
		{Name: "show", Description: "line\nbreak"},
	} {
		spec := base
		spec.Model = hint
		if err := validateCommandSpec(spec); err == nil {
			t.Fatalf("accepted invalid model hint %+v", hint)
		}
	}
	for _, hint := range []*ModelHint{
		{Name: ModelToolHelp, Description: "x"},
		{Name: "show", Description: "Show state", Examples: []string{"one", "two", "three"}},
		{Name: "show", Description: "Show state", Examples: []string{""}},
		{Name: "show", Description: "Show state", Examples: []string{strings.Repeat("x", MaxModelActionExampleLength+1)}},
	} {
		spec := base
		spec.Model = hint
		if err := validateCommandSpec(spec); err == nil {
			t.Fatalf("accepted invalid model hint %+v", hint)
		}
	}
	spec := base
	spec.Model = &ModelHint{Name: "show_state", Description: "Show state", Examples: []string{"show the state"}}
	spec.Parameters = []Parameter{{
		Name: "who", Summary: "user", ModelSummary: "User whose state to show", Type: ParameterUser,
	}}
	if err := validateCommandSpec(spec); err != nil {
		t.Fatalf("valid model hint rejected: %v", err)
	}
	spec.Parameters = []Parameter{{Name: "who", Summary: "user", ModelSummary: "bad\nsummary", Type: ParameterUser}}
	if err := validateCommandSpec(spec); err == nil {
		t.Fatal("control character in parameter model summary accepted")
	}
}

func TestModelCatalogRequiresHintsAndUniqueNames(t *testing.T) {
	manifest := map[string]Manifest{"probe": {Key: "probe", Name: "Probe", Chat: true}}
	commands := map[string]map[string]CommandSpec{"probe": {
		"show": {Name: "show"},
	}}
	if err := validateModelCatalog([]string{"probe"}, manifest, commands); err == nil {
		t.Fatal("chat-exposed command without model hint accepted")
	}
	commands["probe"]["show"] = CommandSpec{Name: "show", Model: &ModelHint{Name: "probe_show", Description: "Show"}}
	if err := validateModelCatalog([]string{"probe"}, manifest, commands); err != nil {
		t.Fatalf("valid catalog rejected: %v", err)
	}
	commands["probe"]["hidden"] = CommandSpec{Name: "hidden", HiddenFromChat: true}
	if err := validateModelCatalog([]string{"probe"}, manifest, commands); err != nil {
		t.Fatalf("hidden command should not need model hint: %v", err)
	}
	manifest["other"] = Manifest{Key: "other", Name: "Other", Chat: true}
	commands["other"] = map[string]CommandSpec{"dup": {Name: "dup", Model: &ModelHint{Name: "probe_show", Description: "Dup"}}}
	if err := validateModelCatalog([]string{"probe", "other"}, manifest, commands); err == nil {
		t.Fatal("duplicate model tool name accepted")
	}
}

func TestDestructiveCommandRequiresPreflight(t *testing.T) {
	spec := CommandSpec{
		Name: "wipe", Summary: "wipe", Effect: EffectDestructive,
		Handler: func(context.Context, *CommandContext) (Response, error) { return Response{}, nil },
	}
	if err := validateCommandSpec(spec); err == nil {
		t.Fatal("destructive command without preflight was accepted")
	}
	spec.Preflight = func(context.Context, *CommandContext) error { return nil }
	if err := validateCommandSpec(spec); err != nil {
		t.Fatalf("destructive command with preflight rejected: %v", err)
	}
}

func TestPhraseEnumsAndSkipConfirmationValidation(t *testing.T) {
	base := CommandSpec{
		Name: "create", Summary: "create", Effect: EffectChange,
		Handler: func(context.Context, *CommandContext) (Response, error) { return Response{}, nil },
	}
	spec := base
	spec.Parameters = []Parameter{{
		Name: "destination", Summary: "destination", Type: ParameterEnum,
		Values: []string{"Voice Channel", "Music"}, Phrases: true,
	}}
	if err := validateCommandSpec(spec); err != nil {
		t.Fatalf("valid phrase enum rejected: %v", err)
	}
	args, err := spec.ValidateArguments(map[string]string{"destination": "Voice Channel"})
	if err != nil || args.String("destination") != "Voice Channel" {
		t.Fatalf("phrase argument = %q err=%v", args.String("destination"), err)
	}
	if _, err := spec.ValidateArguments(map[string]string{"destination": "Voice\nChannel"}); err == nil {
		t.Fatal("control characters accepted in phrase enum")
	}
	spec.Parameters[0].Phrases = false
	if err := validateCommandSpec(spec); err == nil {
		t.Fatal("phrase enum with spaces accepted without Phrases")
	}
	spec.Parameters[0] = Parameter{Name: "destination", Summary: "destination", Type: ParameterEnum, Values: []string{"voice-channel"}}
	spec.SkipConfirmation = true
	if err := validateCommandSpec(spec); err != nil {
		t.Fatalf("skip-confirmation change rejected: %v", err)
	}
	spec.Effect = EffectDestructive
	spec.Preflight = func(context.Context, *CommandContext) error { return nil }
	if err := validateCommandSpec(spec); err == nil {
		t.Fatal("destructive command accepted skip-confirmation")
	}
}

func TestCommandAliasesRequireContextOnlyUniqueMemberCommands(t *testing.T) {
	read := func(name string, aliases ...string) CommandSpec {
		return CommandSpec{
			Name: name, Group: []string{"engagement"}, Aliases: aliases, ContextOnly: true,
			Effect: EffectReadOnly, Handler: func(context.Context, *CommandContext) (Response, error) {
				return Response{}, nil
			},
		}
	}
	registry := func(specs ...CommandSpec) *Registry {
		byName := map[string]CommandSpec{}
		for _, spec := range specs {
			byName[spec.Name] = spec
		}
		r := &Registry{
			commands:  map[string]map[string]CommandSpec{"engagement": byName},
			manifests: map[string]Manifest{"engagement": {Key: "engagement", Name: "Engagement"}},
		}
		return r
	}
	r := registry(read("top10", "top10"), read("top20", "top20"))
	if err := r.buildCommandIndex([]string{"engagement"}, nil); err != nil {
		t.Fatal(err)
	}
	owner, spec, _, ok := r.MatchAlias("TOP10")
	if !ok || owner != "engagement" || spec.Name != "top10" {
		t.Fatalf("alias lookup = %q %q %v", owner, spec.Name, ok)
	}
	if !r.IsCommandText("!top10 messages") || !r.IsCommandText("!butler engagement top10") || r.IsCommandText("!top100") {
		t.Fatal("command text classification is not exact")
	}

	duplicate := registry(read("top10", "top"), read("top20", "top"))
	if err := duplicate.buildCommandIndex([]string{"engagement"}, nil); err == nil {
		t.Fatal("duplicate shorthand accepted")
	}
	admin := read("enable", "enable")
	admin.ContextOnly = false
	admin.DirectOnly = true
	admin.Effect = EffectChange
	if err := registry(admin).buildCommandIndex([]string{"engagement"}, nil); err == nil {
		t.Fatal("administrative shorthand accepted")
	}
}
