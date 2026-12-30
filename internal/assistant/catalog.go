// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"fmt"
	"sort"
	"strings"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

// systemPrompt is intentionally terse. The constrained response grammar
// enforces JSON shape, allowed actions, arguments and enums; the prompt only
// carries behavioral rules the grammar cannot express.
const systemPrompt = `Butler: reply briefly in the user's language. Use "` + protocolSay + `" for ordinary questions and chat; use "` + protocolDo + `" only for an explicit matching request and never invent data or names. Never disable, remove or delete unless explicitly requested; never configure unless requested. Targets come from context: omit them from actions. @user:server is one user. Choose the most specific matching action. Use "` + protocolAsk + `" only for one missing detail. JSON: {"` + protocolDo + `":a,"` + protocolArgs + `":{}} | {"` + protocolAsk + `":q} | {"` + protocolSay + `":s}`

// turnCatalog is the transport projection of the framework's per-message
// command view. The prompt catalog and constrained response schema are
// generated from the same ordered entries, so the model can neither see nor
// emit an action outside the actor's authorized view.
type turnCatalog struct {
	prompt   string
	schema   map[string]any
	commands []catalogCommand
	byName   map[string]catalogCommand
}

type catalogCommand struct {
	item command.ChatCommand
	line string
}

func buildTurnCatalog(view command.ChatView) (turnCatalog, error) {
	items := append([]command.ChatCommand(nil), view.Commands...)
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Model.Priority < items[j].Model.Priority
	})

	catalog := turnCatalog{
		byName: make(map[string]catalogCommand, len(items)),
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		name := item.Model.Name
		if err := framework.ValidateModelActionName(name); err != nil {
			return turnCatalog{}, fmt.Errorf("command %s.%s model action name: %w", item.Feature, item.Command, err)
		}
		if _, exists := catalog.byName[name]; exists {
			return turnCatalog{}, fmt.Errorf("assistant action name collision for %s.%s: %s", item.Feature, item.Command, name)
		}
		description := strings.TrimSpace(item.Model.Description)
		if description == "" {
			return turnCatalog{}, fmt.Errorf("command %s.%s has no model action description", item.Feature, item.Command)
		}
		entry := catalogCommand{item: item, line: catalogLine(name, description, item.Parameters)}
		catalog.commands = append(catalog.commands, entry)
		catalog.byName[name] = entry
		lines = append(lines, entry.line)
	}

	catalog.prompt = systemPrompt
	if len(lines) > 0 {
		catalog.prompt += "\nActions:\n" + strings.Join(lines, "\n")
	}
	catalog.schema = responseSchema(catalog.commands)
	return catalog, nil
}

// catalogLine renders one action in the compact prompt form. Required
// parameters are plain, optional parameters are bracketed, and enum values
// are shown inline. Human CLI summaries and parameter prose are never sent.
func catalogLine(name, description string, parameters []framework.Parameter) string {
	var b strings.Builder
	b.WriteString(name)
	for _, p := range parameters {
		var value strings.Builder
		value.WriteString(p.Name)
		if p.Type == framework.ParameterEnum && len(p.Values) > 0 {
			value.WriteByte('=')
			value.WriteString(strings.Join(p.Values, "|"))
		}
		if p.Required {
			b.WriteByte(' ')
			b.WriteString(value.String())
		} else {
			b.WriteString(" [")
			b.WriteString(value.String())
			b.WriteByte(']')
		}
	}
	b.WriteString(" - ")
	b.WriteString(description)
	return b.String()
}

func responseSchema(commands []catalogCommand) map[string]any {
	branches := []any{
		objectBranch(
			map[string]any{protocolSay: map[string]any{"type": "string"}},
			[]string{protocolSay},
			[]string{protocolSay},
		),
		objectBranch(
			map[string]any{
				protocolAsk:      map[string]any{"type": "string"},
				protocolRemember: map[string]any{"type": "string"},
				protocolUsers:    map[string]any{"type": "string"},
			},
			[]string{protocolAsk},
			[]string{protocolAsk, protocolRemember, protocolUsers},
		),
	}
	for _, entry := range commands {
		properties := map[string]any{
			protocolDo: map[string]any{"const": entry.item.Model.Name},
		}
		required := []string{protocolDo}
		order := []string{protocolDo}
		if len(entry.item.Parameters) > 0 {
			argsProperties := make(map[string]any, len(entry.item.Parameters))
			argsRequired := make([]string, 0, len(entry.item.Parameters))
			argsOrder := make([]string, 0, len(entry.item.Parameters))
			for _, p := range entry.item.Parameters {
				prop := map[string]any{"type": "string"}
				if p.Type == framework.ParameterEnum {
					prop["enum"] = append([]string(nil), p.Values...)
				}
				if p.Type == framework.ParameterText {
					prop["maxLength"] = framework.MaxTextParameterRunes
				}
				argsProperties[p.Name] = prop
				argsOrder = append(argsOrder, p.Name)
				if p.Required {
					argsRequired = append(argsRequired, p.Name)
				}
			}
			argsSchema := map[string]any{
				"type":                 "object",
				"properties":           argsProperties,
				"propertyOrdering":     argsOrder,
				"additionalProperties": false,
			}
			if len(argsRequired) > 0 {
				argsSchema["required"] = argsRequired
				required = append(required, protocolArgs)
			}
			properties[protocolArgs] = argsSchema
			order = append(order, protocolArgs)
		}
		branches = append(branches, objectBranch(properties, required, order))
	}
	return map[string]any{
		"type":  "object",
		"oneOf": branches,
	}
}

func objectBranch(properties map[string]any, required, order []string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"propertyOrdering":     order,
		"additionalProperties": false,
	}
}
