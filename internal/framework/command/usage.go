// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"fmt"
	"strings"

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
	case spec.ContextOnly:
		return b.String()
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindSpace:
		b.WriteString(" [--space <id|alias>]")
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom:
		b.WriteString(" [--room <id|alias>]")
	default:
		b.WriteString(" [--space <id|alias> | --room <id|alias>]")
	}
	return b.String()
}

// confirmationPreview renders the human confirmation for a state-changing
// assistant tool call. It names the target instead of exposing a Matrix room
// ID and includes any explicit command arguments for review.
func confirmationPreview(manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, targetLabel string) string {
	var b strings.Builder
	if action := strings.TrimSpace(spec.Confirm); action != "" {
		fmt.Fprintf(&b, "This will %s.", strings.ReplaceAll(action, "{target}", targetLabel))
	} else {
		fmt.Fprintf(&b, "This will change %s:\n%s — %s.", targetLabel, manifest.Name, spec.Summary)
	}
	var details []string
	for _, p := range spec.Parameters {
		if value := strings.TrimSpace(args.String(p.Name)); value != "" {
			details = append(details, p.Name+": "+value)
		}
	}
	if len(details) > 0 {
		b.WriteString("\nDetails: " + strings.Join(details, ", "))
	}
	b.WriteString("\nReply yes to confirm or no to cancel.")
	return b.String()
}

func (r *Router) helpText(isDM bool) string {
	var b strings.Builder
	b.WriteString("Butler commands\nUsage: !butler <feature> <command> [--space <id|alias> | --room <id|alias>]\n\nFeatures:\n")
	for _, m := range r.registry.Features() {
		if !isDM {
			visible := false
			for _, spec := range r.registry.Commands(m.Key) {
				if !spec.DirectOnly {
					visible = true
					break
				}
			}
			if !visible {
				continue
			}
		}
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", m.Key, m.Description, m.Role.String())
	}
	b.WriteString("\nCommands use the current conversation by default. Administrative commands are available only in a direct chat with Butler.")
	b.WriteString("\nAliases must include their server (#alias:server). Matrix room and user mentions from rich-text clients are resolved through their link targets.")
	return b.String()
}

func (r *Router) featureHelp(key string, isDM bool) string {
	m, _ := r.registry.Manifest(key)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", m.Name, m.Description)
	for _, spec := range r.registry.Commands(key) {
		if spec.Hidden || (spec.DirectOnly && !isDM) {
			continue
		}
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", commandUsage(key, spec), spec.Summary, spec.MinimumRole(m).String())
	}
	return strings.TrimSpace(b.String())
}
