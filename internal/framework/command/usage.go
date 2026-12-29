// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"fmt"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/spaces"
)

func commandUsage(featureKey string, spec framework.CommandSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "!butler %s %s", featureKey, spec.Name)
	for _, p := range spec.Parameters {
		value := p.Name
		if p.Type == framework.ParameterEnum {
			value = strings.Join(p.Values, "|")
		}
		if p.Type == framework.ParameterList {
			value += "..."
		}
		if p.Required {
			if p.Type == framework.ParameterEnum && len(p.Values) == 1 {
				b.WriteString(" " + p.Values[0])
			} else {
				b.WriteString(" <" + value + ">")
			}
			continue
		}
		if p.Type == framework.ParameterEnum && len(p.Values) == 1 {
			b.WriteString(" [" + p.Values[0] + "]")
		} else {
			b.WriteString(" [" + value + "]")
		}
	}
	switch {
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindSpace:
		b.WriteString(" [--space <id|alias>]")
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom:
		b.WriteString(" [--room <id|alias>]")
	default:
		b.WriteString(" [--space <id|alias> | --room <id|alias>]")
	}
	return b.String()
}

func concreteUsage(featureKey string, spec framework.CommandSpec, args framework.Arguments, kind spaces.Kind, roomID id.RoomID) string {
	var b strings.Builder
	fmt.Fprintf(&b, "!butler %s %s", featureKey, spec.Name)
	for _, p := range spec.Parameters {
		if value := args.String(p.Name); value != "" {
			b.WriteString(" " + value)
		}
	}
	if kind == spaces.KindSpace {
		b.WriteString(" --space " + string(roomID))
	} else {
		b.WriteString(" --room " + string(roomID))
	}
	return b.String()
}

func (r *Router) helpText() string {
	var b strings.Builder
	b.WriteString("Butler commands\nUsage: !butler <feature> <command> [--space <id|alias> | --room <id|alias>]\n\nFeatures:\n")
	for _, m := range r.registry.Features() {
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", m.Key, m.Description, m.Role.String())
	}
	b.WriteString("\nIn a Space chat the current Space and its whole subtree is the default target. In a channel chat only that channel is the default. In a direct chat Butler asks for the target.")
	b.WriteString("\nAliases must include their server (#alias:server). Matrix room and user mentions from rich-text clients are resolved through their link targets.")
	return b.String()
}

func (r *Router) featureHelp(key string) string {
	m, _ := r.registry.Manifest(key)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", m.Name, m.Description)
	for _, spec := range r.registry.Commands(key) {
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", commandUsage(key, spec), spec.Summary, spec.MinimumRole(m).String())
	}
	return strings.TrimSpace(b.String())
}
