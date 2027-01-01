// SPDX-License-Identifier: GPL-3.0-or-later

// Package spacelinks manages direct rooms and sub-Spaces inside a Space. It
// changes only Matrix hierarchy links; it never creates or deletes rooms.
package spacelinks

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/spaces"
)

const Key = "space-links"

type Feature struct{}

func New() *Feature { return &Feature{} }

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Space links",
		Description: "List, add and remove direct rooms and sub-Spaces of a Space without creating or deleting them.",
		Role:        framework.Admin,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	for _, group := range []framework.CommandGroupSpec{
		{Path: []string{"space"}, Summary: "Manage a Space", Order: 10},
		{Path: []string{"space", "room"}, Summary: "Rooms linked directly in a Space", Order: 10},
		{Path: []string{"space", "subspace"}, Summary: "Sub-Spaces linked directly in a Space", Order: 20},
	} {
		if err := host.CommandGroup(group); err != nil {
			return err
		}
	}
	for _, kind := range []spaces.Kind{spaces.KindRoom, spaces.KindSpace} {
		specs := commandSpecs(host, kind)
		for _, spec := range specs {
			if err := host.Command(spec); err != nil {
				return err
			}
		}
	}
	return nil
}

func commandSpecs(host *framework.Host, kind spaces.Kind) []framework.CommandSpec {
	noun, parameter, modelPrefix := "room", "room", "space_room"
	if kind == spaces.KindSpace {
		noun, parameter, modelPrefix = "subspace", "subspace", "space_subspace"
	}
	group := []string{"space", noun}
	idParam := framework.Parameter{
		Name: parameter, Summary: "Room ID or #alias:server", Type: framework.ParameterWord, Required: true,
	}
	if kind == spaces.KindSpace {
		idParam.Summary = "Space ID or #alias:server"
	}
	listApplicable := func(_ context.Context, c *framework.CommandContext) bool {
		if c == nil || c.Target.Kind != framework.KindSpace {
			return false
		}
		for _, child := range host.Spaces().Children(c.Target.ID) {
			if child.Known && child.Info.Membership == event.MembershipJoin && spaces.KindFor(child.Info) == kind {
				return true
			}
		}
		return false
	}
	addApplicable := func(_ context.Context, c *framework.CommandContext) bool {
		if c == nil || c.Target.Kind != framework.KindSpace {
			return false
		}
		candidates := host.SpaceLinks().AddCandidates(c.Actor, c.Target.ID, kind)
		if ref := canonicalChildRef(c.Arguments.String(parameter)); strings.HasPrefix(ref, "!") {
			for _, candidate := range candidates {
				if string(candidate.ID) == ref {
					return true
				}
			}
			return false
		}
		return len(candidates) > 0
	}
	removeApplicable := func(ctx context.Context, c *framework.CommandContext) bool {
		if c == nil || c.Target.Kind != framework.KindSpace {
			return false
		}
		if ref := canonicalChildRef(c.Arguments.String(parameter)); strings.HasPrefix(ref, "!") {
			child, ok := host.Spaces().Child(c.Target.ID, id.RoomID(ref))
			if !ok || !child.Known || child.Info.Membership != event.MembershipJoin || spaces.KindFor(child.Info) != kind {
				return false
			}
			return true
		}
		return listApplicable(ctx, c)
	}
	return []framework.CommandSpec{
		{
			Group: group, Order: 10, Name: "list",
			Summary:    fmt.Sprintf("List %ss directly linked in this Space", noun),
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectReadOnly,
			Applicable: listApplicable,
			Model: &framework.ModelHint{
				Name: modelPrefix + "_list", Description: "List direct " + noun + "s linked in an administered Space (direct chat only).", Examples: []string{"list " + noun + "s in this Space"},
			},
			Handler: func(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
				return list(ctx, host, c, kind)
			},
		},
		{
			Group: group, Order: 20, Name: "add",
			Summary:    fmt.Sprintf("Link an existing %s into this Space without creating or joining it", noun),
			Confirm:    fmt.Sprintf("link %s {%s} to {target}", noun, parameter),
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Applicable:      addApplicable,
			ModelParameters: choiceParameters(host, kind, true, parameter),
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, err := host.SpaceLinks().CheckAdd(ctx, c.Actor, c.Target.ID, canonicalChildRef(c.Arguments.String(parameter)), kind)
				return err
			},
			Parameters: []framework.Parameter{idParam},
			Model: &framework.ModelHint{
				Name: modelPrefix + "_add", Description: "Link an existing " + noun + " to an administered Space without creating or joining it (direct chat only).", Examples: []string{"link a " + noun + " to this Space"},
			},
			Handler: func(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
				return add(ctx, host, c, kind, parameter)
			},
		},
		{
			Group: group, Order: 30, Name: "remove",
			Summary:    fmt.Sprintf("Remove a direct %s from this Space without deleting it", noun),
			Confirm:    fmt.Sprintf("remove %s {%s} from {target} without deleting the %s", noun, parameter, noun),
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectDestructive,
			Applicable:      removeApplicable,
			ModelParameters: choiceParameters(host, kind, false, parameter),
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, err := host.SpaceLinks().CheckRemove(ctx, c.Actor, c.Target.ID, canonicalChildRef(c.Arguments.String(parameter)), kind)
				return err
			},
			Parameters: []framework.Parameter{idParam},
			Model: &framework.ModelHint{
				Name: modelPrefix + "_remove", Description: "Unlink a direct " + noun + " from an administered Space, keeping the " + noun + " itself (direct chat only).", Examples: []string{"remove a " + noun + " from this Space"},
			},
			Handler: func(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
				return remove(ctx, host, c, kind, parameter)
			},
		},
	}
}

func list(ctx context.Context, host *framework.Host, c *framework.CommandContext, kind spaces.Kind) (framework.Response, error) {
	result, err := host.SpaceLinks().List(ctx, c.Target.ID, kind)
	if err != nil {
		return framework.Response{}, err
	}
	sort.Slice(result.Children, func(i, j int) bool {
		left := strings.ToLower(result.Children[i].Name)
		right := strings.ToLower(result.Children[j].Name)
		if left == right {
			return result.Children[i].ID < result.Children[j].ID
		}
		return left < right
	})
	noun := "Rooms"
	if kind == spaces.KindSpace {
		noun = "Sub-Spaces"
	}
	var b strings.Builder
	if len(result.Children) == 0 {
		fmt.Fprintf(&b, "No %s are directly linked in %s.", strings.ToLower(noun), host.TargetLabel(c.Target))
	} else {
		fmt.Fprintf(&b, "%s directly linked in %s:\n", noun, host.TargetLabel(c.Target))
		for _, child := range result.Children {
			name := child.Name
			if name == "" {
				name = string(child.ID)
			}
			fmt.Fprintf(&b, "- %s — %s\n", name, child.ID)
		}
	}
	if result.Omitted > 0 {
		fmt.Fprintf(&b, "\n%d unverifiable or protected reference(s) were omitted.", result.Omitted)
	}
	return framework.Response{Text: strings.TrimSpace(b.String())}, nil
}

func kindLabel(kind spaces.Kind) string {
	if kind == spaces.KindSpace {
		return "Space"
	}
	return "room"
}

func childLabel(ctx context.Context, host *framework.Host, id id.RoomID, kind spaces.Kind) string {
	if info, ok := host.Rooms().Info(id); ok {
		if info.Name != "" {
			return info.Name
		}
		if alias := info.CanonicalAlias(); alias != "" {
			return string(alias)
		}
	}
	if kind == spaces.KindSpace {
		return "The Space"
	}
	return "The room"
}

func choiceParameters(host *framework.Host, kind spaces.Kind, adding bool, name string) framework.ModelParameterResolver {
	return func(_ context.Context, query framework.TargetQuery) ([]framework.Parameter, error) {
		choices := host.SpaceLinks().RemoveChoices(query.Actor, kind)
		if adding {
			choices = host.SpaceLinks().AddChoices(query.Actor, kind)
		}
		sort.Slice(choices, func(i, j int) bool {
			left, right := strings.ToLower(linkChoiceLabel(choices[i])), strings.ToLower(linkChoiceLabel(choices[j]))
			if left == right {
				return choices[i].ID < choices[j].ID
			}
			return left < right
		})
		values := make([]string, 0, len(choices))
		for _, child := range choices {
			values = append(values, linkChoiceLabel(child))
		}
		if len(values) == 0 {
			return nil, errors.New("no currently available choices")
		}
		return []framework.Parameter{{
			Name: name, Summary: "Trusted eligible choice", Type: framework.ParameterEnum,
			Required: true, Values: values, Phrases: true,
		}}, nil
	}
}

func linkChoiceLabel(child framework.SpaceLinkChild) string {
	if strings.TrimSpace(child.Name) == "" {
		return string(child.ID)
	}
	return fmt.Sprintf("%s (%s)", child.Name, child.ID)
}

func canonicalChildRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "!") || strings.HasPrefix(raw, "#") {
		return raw
	}
	if strings.HasSuffix(raw, ")") {
		if at := strings.LastIndex(raw, " ("); at >= 0 {
			candidate := strings.TrimSpace(raw[at+2 : len(raw)-1])
			if strings.HasPrefix(candidate, "!") {
				return candidate
			}
		}
	}
	return raw
}

func add(ctx context.Context, host *framework.Host, c *framework.CommandContext, kind spaces.Kind, parameter string) (framework.Response, error) {
	childID, err := host.SpaceLinks().Add(ctx, c.Actor, c.Target.ID, canonicalChildRef(c.Arguments.String(parameter)), kind)
	if err != nil {
		if errors.Is(err, framework.ErrSpaceLinkExists) {
			return framework.Response{Text: fmt.Sprintf("That %s is already directly linked in %s.", kindLabel(kind), host.TargetLabel(c.Target))}, nil
		}
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Linked %s (%s) in %s. It was not created, joined or changed beyond its Space links.",
		childLabel(ctx, host, childID, kind), childID, host.TargetLabel(c.Target))}, nil
}

func remove(ctx context.Context, host *framework.Host, c *framework.CommandContext, kind spaces.Kind, parameter string) (framework.Response, error) {
	ref := canonicalChildRef(c.Arguments.String(parameter))
	childID, err := host.Rooms().ResolveRoom(ctx, ref)
	if err != nil {
		return framework.Response{}, err
	}
	label := childLabel(ctx, host, childID, kind)
	warning, err := host.SpaceLinks().Remove(ctx, c.Actor, c.Target.ID, ref, kind)
	if err != nil {
		return framework.Response{}, err
	}
	text := fmt.Sprintf("Removed %s (%s) from %s. The %s itself was not deleted.", label, childID, host.TargetLabel(c.Target), kindLabel(kind))
	if warning != "" {
		text += "\nWarning: " + warning + "."
	}
	return framework.Response{Text: text}, nil
}
