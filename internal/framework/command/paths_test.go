// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/id"

	feature "github.com/plauderparty/butler/internal/framework"
)

type groupedProbe struct {
	lists []*feature.CommandContext
	sets  []*feature.CommandContext
	admin []*feature.CommandContext
}

func (p *groupedProbe) Manifest() feature.Manifest {
	return feature.Manifest{Key: "grouped-probe", Name: "Grouped probe", Description: "paths", Role: feature.Admin, Chat: true}
}

func (p *groupedProbe) Register(h *feature.Host) error {
	for _, group := range []feature.CommandGroupSpec{
		{Path: []string{"space"}, Summary: "Manage a Space", Order: 1},
		{Path: []string{"space", "room"}, Summary: "Rooms", Order: 2},
		{Path: []string{"space", "note"}, Summary: "Notes", Order: 3},
		{Path: []string{"space", "admin"}, Summary: "Admin", Order: 4},
	} {
		if err := h.CommandGroup(group); err != nil {
			return err
		}
	}
	if err := h.Command(feature.CommandSpec{
		Group: []string{"space", "room"}, Order: 1, Name: "list", Summary: "list rooms",
		Targets: []feature.Kind{feature.KindSpace}, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "grouped_probe_list", Description: "list"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.lists = append(p.lists, c)
			return feature.Response{Text: "listed"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Group: []string{"space", "note"}, Name: "set", Summary: "set note",
		Targets: []feature.Kind{feature.KindSpace}, Effect: feature.EffectChange, Default: true,
		Parameters: []feature.Parameter{{Name: "text", Summary: "note", Type: feature.ParameterText, Required: true}},
		Model:      &feature.ModelHint{Name: "grouped_probe_set", Description: "set"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.sets = append(p.sets, c)
			return feature.Response{Text: "note " + c.Arguments.String("text")}, nil
		},
	}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Group: []string{"space", "admin"}, Name: "show", Summary: "admin only",
		Targets: []feature.Kind{feature.KindSpace}, DirectOnly: true, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "grouped_probe_show", Description: "show"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.admin = append(p.admin, c)
			return feature.Response{Text: "admin"}, nil
		},
	})
}

func TestNestedCommandPathsGroupsAndDefaults(t *testing.T) {
	probe := &groupedProbe{}
	h := newHarnessWith(t, probe)
	owner := id.UserID("@owner:test")
	space := id.RoomID("!grouped-space:test")
	dm := id.RoomID("!grouped-dm:test")
	addSpace(t, h, space, "Grouped Space", owner)
	addDM(t, h, dm, owner)

	h.message(t, dm, owner, "!butler space room list")
	if len(probe.lists) != 1 || h.lastReply(t, dm) != "listed" {
		t.Fatalf("nested command failed: calls=%d reply=%q", len(probe.lists), h.lastReply(t, dm))
	}
	h.message(t, dm, owner, "!butler space note hello world")
	if len(probe.sets) != 1 || h.lastReply(t, dm) != "note hello world" {
		t.Fatalf("group default failed: calls=%d reply=%q", len(probe.sets), h.lastReply(t, dm))
	}
	if got := groupSummary(t, h); !strings.Contains(got, "Manage a Space") || !strings.Contains(got, "space room") {
		t.Fatalf("group summary missing: %q", got)
	}
}

func TestNestedAdministrationIsDirectOnlyAndHiddenFromGroupHelp(t *testing.T) {
	probe := &groupedProbe{}
	h := newHarnessWith(t, probe)
	owner := id.UserID("@owner:test")
	space := id.RoomID("!grouped-space:test")
	dm := id.RoomID("!grouped-dm:test")
	addSpace(t, h, space, "Grouped Space", owner)
	addDM(t, h, dm, owner)

	h.message(t, space, owner, "!butler space admin show")
	if len(probe.admin) != 0 || !strings.Contains(h.lastReply(t, space), "direct chat") {
		t.Fatalf("group invocation was not refused: calls=%d reply=%q", len(probe.admin), h.lastReply(t, space))
	}
	h.message(t, space, owner, "!butler help")
	if strings.Contains(h.lastReply(t, space), "space admin") {
		t.Fatalf("group help exposed administration path: %q", h.lastReply(t, space))
	}
	h.message(t, dm, owner, "!butler help space admin")
	if !strings.Contains(h.lastReply(t, dm), "space admin show") {
		t.Fatalf("direct help omitted administration path: %q", h.lastReply(t, dm))
	}
	h.message(t, space, owner, "!butler help space admin")
	if strings.Contains(h.lastReply(t, space), "space admin show") {
		t.Fatalf("group group-help exposed administration path: %q", h.lastReply(t, space))
	}
}

func groupSummary(t *testing.T, h *harness) string {
	t.Helper()
	found, ok := h.reg.Group([]string{"space"})
	if !ok {
		t.Fatal("space group missing")
	}
	return found.Summary + " space room"
}
