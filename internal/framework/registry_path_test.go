// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"strings"
	"testing"
)

func testHandler(context.Context, *CommandContext) (Response, error) {
	return Response{Text: "ok"}, nil
}

func buildTestRegistry(t *testing.T, specs map[string][]CommandSpec, groups []CommandGroupSpec) (*Registry, error) {
	t.Helper()
	r := NewRegistry()
	keys := make([]string, 0, len(specs))
	for key, commands := range specs {
		keys = append(keys, key)
		r.manifests[key] = Manifest{Key: key, Name: key, Role: Admin, Chat: true}
		r.commands[key] = make(map[string]CommandSpec)
		host := &Host{key: key, commands: r.commands[key]}
		for _, spec := range commands {
			if err := host.Command(spec); err != nil {
				t.Fatal(err)
			}
		}
		r.commands[key] = host.commands
	}
	err := r.buildCommandIndex(keys, groups)
	return r, err
}

func TestCommandPathsCanShareGroupsWithoutSharingOwnership(t *testing.T) {
	r, err := buildTestRegistry(t, map[string][]CommandSpec{
		"links": {{
			Group: []string{"space", "room"}, Name: "list", Summary: "list", Effect: EffectReadOnly,
			Model: &ModelHint{Name: "links_list", Description: "list"}, Handler: testHandler,
		}},
		"voice": {{
			Group: []string{"space", "room"}, Name: "rename", Summary: "rename", Effect: EffectChange,
			Model: &ModelHint{Name: "voice_rename", Description: "rename"}, Handler: testHandler,
		}},
	}, []CommandGroupSpec{{Path: []string{"space", "room"}, Summary: "Rooms", Order: 5}})
	if err != nil {
		t.Fatal(err)
	}
	first, firstManifest, consumed, ok := r.MatchCommand([]string{"space", "room", "list"})
	if !ok || consumed != 3 || firstManifest.Key != "links" || first.ID() != "space/room/list" {
		t.Fatalf("first shared command = %+v %+v %d %v", first, firstManifest, consumed, ok)
	}
	second, secondManifest, _, ok := r.MatchCommand([]string{"space", "room", "rename"})
	if !ok || secondManifest.Key != "voice" || second.ID() != "space/room/rename" {
		t.Fatalf("second shared command = %+v %+v %v", second, secondManifest, ok)
	}
	if got, manifest, ok := r.Command(first.ID()); !ok || got.ID() != first.ID() || manifest.Key != "links" {
		t.Fatalf("canonical lookup = %+v %+v %v", got, manifest, ok)
	}
	group, ok := r.Group([]string{"space", "room"})
	if !ok || group.Summary != "Rooms" || group.Order != 5 {
		t.Fatalf("shared group = %+v %v", group, ok)
	}
	_ = second
}

func TestCommandPathConflictsAreRejected(t *testing.T) {
	_, err := buildTestRegistry(t, map[string][]CommandSpec{
		"one": {{Group: []string{"space", "room"}, Name: "list", Summary: "list", Effect: EffectReadOnly, Handler: testHandler}},
		"two": {{Group: []string{"space", "room"}, Name: "list", Summary: "list", Effect: EffectReadOnly, Handler: testHandler}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "registered by both") {
		t.Fatalf("duplicate path error = %v", err)
	}

	_, err = buildTestRegistry(t, map[string][]CommandSpec{
		"one": {
			{Group: []string{"space"}, Name: "room", Summary: "leaf", Effect: EffectReadOnly, Handler: testHandler},
			{Group: []string{"space", "room"}, Name: "list", Summary: "descendant", Effect: EffectReadOnly, Handler: testHandler},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot also contain") {
		t.Fatalf("leaf/prefix conflict error = %v", err)
	}
}
