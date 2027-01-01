// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/plaintext"
	"github.com/plauderparty/butler/internal/spaces"
)

func commandUsage(spec framework.CommandSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "!butler %s", strings.Join(spec.Path(), " "))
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
// assistant tool call as one short yes/no question. It names the target
// instead of exposing a Matrix room ID, expands explicit command arguments
// from the Confirm template and appends any remaining arguments for review.
func confirmationPreview(spec framework.CommandSpec, args framework.Arguments, targetLabel string) string {
	targetLabel = strings.TrimSpace(targetLabel)
	action := ""
	usedParameters := make(map[string]bool)
	if template := strings.TrimSpace(spec.Confirm); template != "" {
		action, usedParameters = expandConfirmationTemplate(template, spec.Parameters, args, targetLabel)
	}
	if action == "" {
		action = "confirm " + strings.TrimSpace(spec.Summary) + " for " + targetLabel
	}
	var details []string
	for _, p := range spec.Parameters {
		if usedParameters[p.Name] {
			continue
		}
		if value, ok := confirmationArgument(args, p.Name); ok {
			details = append(details, p.Name+": "+value)
		}
	}
	if len(details) > 0 {
		action += " (" + strings.Join(details, ", ") + ")"
	}
	action = strings.TrimSpace(strings.TrimRight(action, ".!? "))
	action = capitalizeFirst(action)
	if action == "" {
		action = "Confirm"
	}
	return action + "? Reply yes or no."
}

func expandConfirmationTemplate(template string, parameters []framework.Parameter, args framework.Arguments, targetLabel string) (string, map[string]bool) {
	used := make(map[string]bool)
	expanded := strings.ReplaceAll(template, "{target}", targetLabel)
	for _, p := range parameters {
		placeholder := "{" + p.Name + "}"
		if !strings.Contains(expanded, placeholder) {
			continue
		}
		value, _ := confirmationArgument(args, p.Name)
		expanded = strings.ReplaceAll(expanded, placeholder, value)
		if value != "" {
			used[p.Name] = true
		}
	}
	expanded = plaintext.Collapse(expanded)
	for _, suffix := range []string{" ,", " .", " ;", " :", " ?", " !"} {
		expanded = strings.ReplaceAll(expanded, suffix, strings.TrimPrefix(suffix, " "))
	}
	return strings.TrimSpace(expanded), used
}

func confirmationArgument(args framework.Arguments, name string) (string, bool) {
	value := plaintext.Normalize(args.String(name), framework.MaxParameterValueRunes)
	return value, value != ""
}

func capitalizeFirst(value string) string {
	if value == "" {
		return ""
	}
	r, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToUpper(r)) + value[size:]
}

func visibleCommand(spec framework.CommandSpec, isDM bool) bool {
	return !spec.DirectOnly || isDM
}

func (r *Router) helpText(isDM bool) string {
	var b strings.Builder
	b.WriteString("Butler commands\nUsage: !butler <path> [arguments] [--space <id|alias> | --room <id|alias>]\n")
	b.WriteString(r.renderGroup(nil, isDM, true))
	b.WriteString("\nCommands use the current conversation by default. Administrative commands are available only in a direct chat with Butler; a sole eligible target is used automatically.")
	b.WriteString("\nAliases must include their server (#alias:server). Matrix room and user mentions from rich-text clients are resolved through their link targets.")
	return b.String()
}

type helpNode struct {
	segment string
	path    []string
	summary string
	order   int
	command *framework.RegisteredCommand
}

func (r *Router) helpChildren(parent []string, isDM bool) []helpNode {
	nodes := make(map[string]helpNode)
	for _, item := range r.registry.AllCommands() {
		spec := item.Spec
		if !visibleCommand(spec, isDM) {
			continue
		}
		path := spec.Path()
		if len(path) <= len(parent) {
			continue
		}
		matches := true
		for i := range parent {
			if !strings.EqualFold(path[i], parent[i]) {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		segment := path[len(parent)]
		if len(path) == len(parent)+1 {
			node := helpNode{segment: segment, path: path, summary: spec.Summary, order: spec.Order, command: &item}
			nodes[segment] = node
			continue
		}
		if _, exists := nodes[segment]; exists {
			// A command and group cannot share a path, so an existing node is
			// the same group contributed by another feature.
			continue
		}
		childPath := append(append([]string(nil), parent...), segment)
		summary, order := "", 0
		if group, ok := r.registry.Group(childPath); ok {
			summary, order = group.Summary, group.Order
		}
		nodes[segment] = helpNode{segment: segment, path: childPath, summary: summary, order: order}
	}
	out := make([]helpNode, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node)
	}
	orderOf := func(n helpNode) int {
		if n.order == 0 {
			return 100
		}
		return n.order
	}
	sort.Slice(out, func(i, j int) bool {
		oi, oj := orderOf(out[i]), orderOf(out[j])
		if oi != oj {
			return oi < oj
		}
		return out[i].segment < out[j].segment
	})
	return out
}

func (r *Router) renderGroup(parent []string, isDM bool, root bool) string {
	children := r.helpChildren(parent, isDM)
	if len(children) == 0 {
		if root {
			return ""
		}
		return "No commands are available here."
	}
	var b strings.Builder
	if !root {
		title := strings.Join(parent, " ")
		if group, ok := r.registry.Group(parent); ok && group.Summary != "" {
			fmt.Fprintf(&b, "%s — %s\n", title, group.Summary)
		} else {
			fmt.Fprintf(&b, "%s\n", title)
		}
		fmt.Fprintf(&b, "Usage: !butler %s <command> [arguments]\n", title)
	}
	var groups, commands []helpNode
	for _, child := range children {
		if child.command != nil {
			commands = append(commands, child)
		} else {
			groups = append(groups, child)
		}
	}
	if len(groups) > 0 {
		b.WriteString("\nGroups:\n")
		for _, group := range groups {
			fmt.Fprintf(&b, "- %s", strings.Join(group.path, " "))
			if group.summary != "" {
				fmt.Fprintf(&b, " — %s", group.summary)
			}
			b.WriteString("\n")
		}
	}
	if len(commands) > 0 {
		b.WriteString("\nCommands:\n")
		for _, node := range commands {
			item := node.command
			fmt.Fprintf(&b, "- %s: %s (requires %s)\n", commandUsage(item.Spec), item.Spec.Summary, item.Spec.MinimumRole(item.Manifest).String())
		}
	}
	return b.String()
}

func (r *Router) pathHelp(input []string, isDM bool) string {
	path := make([]string, len(input))
	for i, word := range input {
		path[i] = strings.ToLower(word)
	}
	if _, ok := r.registry.Group(path); ok {
		return strings.TrimSpace(r.renderGroup(path, isDM, false))
	}
	// A command path or its unique prefix can also be inspected.
	for _, item := range r.registry.AllCommands() {
		if len(item.Spec.Path()) == len(path) && sameWords(item.Spec.Path(), path) {
			if !visibleCommand(item.Spec, isDM) {
				return "No commands are available here."
			}
			return fmt.Sprintf("%s\n%s (requires %s)", commandUsage(item.Spec), item.Spec.Summary, item.Spec.MinimumRole(item.Manifest).String())
		}
	}
	if _, ok := r.registry.Manifest(path[0]); ok && len(path) == 1 {
		return r.featureHelp(path[0], isDM)
	}
	return fmt.Sprintf("Unknown command group %q. Use !butler help.", strings.Join(path, " "))
}

func sameWords(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func (r *Router) featureHelp(key string, isDM bool) string {
	m, _ := r.registry.Manifest(key)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", m.Name, m.Description)
	for _, spec := range r.registry.Commands(key) {
		if !visibleCommand(spec, isDM) {
			continue
		}
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", commandUsage(spec), spec.Summary, spec.MinimumRole(m).String())
	}
	return strings.TrimSpace(b.String())
}
