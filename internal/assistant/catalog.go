// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/plaintext"
)

// systemPrompt is intentionally concise. The native tool schemas carry action
// names, descriptions, examples, argument meanings and enums; the fixed prompt
// carries the behavioral rules the tool definitions cannot express.
const systemPrompt = `You are Butler, the Matrix community assistant. Reply briefly in the user's language. Use the provided action tools for explicit requests. Use ask_user only when a required choice or detail is missing; when answering an earlier question with a pending action, continue that action. For ordinary conversation or questions needing no action, reply with plain text. Verified context contains trusted facts; use it only when relevant and never invent room names, Space names, users or state. Never claim you changed something or checked private state without an action or verified context. Never disable, remove or delete anything unless explicitly asked. Choose the most specific matching action. Targets are chosen by Butler from the conversation: never invent a room or Space target.`

const (
	toolNameAskUser = "ask_user"
	toolNameHelp    = "butler_help"

	// toolEnvelopeOverheadBytes reserves space for the chat template wrapper
	// around tool JSON (Granite adds instructions, newlines and XML-like
	// markers totalling roughly 650 bytes; keep a safety margin).
	toolEnvelopeOverheadBytes = 768
)

// turnCatalog is the transport projection of the framework's per-message
// command view. Native tool definitions, names and argument schemas are
// generated from the same ordered entries, so the model can neither see nor
// call an action outside the actor's authorized view.
type turnCatalog struct {
	prompt    string
	tools     []toolDefinition
	toolBytes int
	context   command.ChatContext
	commands  []catalogCommand
	byName    map[string]catalogCommand
}

type catalogCommand struct {
	item command.ChatCommand
}

type toolDefinition struct {
	Type     string             `json:"type"`
	Function functionDefinition `json:"function"`
}

type functionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

func buildTurnCatalog(view command.ChatView) (turnCatalog, error) {
	items := append([]command.ChatCommand(nil), view.Commands...)
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Model.Priority < items[j].Model.Priority
	})

	catalog := turnCatalog{
		prompt:  systemPrompt,
		context: view.Context,
		byName:  make(map[string]catalogCommand, len(items)),
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		name := item.Model.Name
		if err := framework.ValidateModelActionName(name); err != nil {
			return turnCatalog{}, fmt.Errorf("command %s.%s model action name: %w", item.Feature, item.Command, err)
		}
		if _, exists := catalog.byName[name]; exists {
			return turnCatalog{}, fmt.Errorf("assistant action name collision for %s.%s: %s", item.Feature, item.Command, name)
		}
		description := commandModelDescription(item.Model)
		if description == "" {
			return turnCatalog{}, fmt.Errorf("command %s.%s has no model action description", item.Feature, item.Command)
		}
		entry := catalogCommand{item: item}
		catalog.commands = append(catalog.commands, entry)
		catalog.byName[name] = entry
		names = append(names, name)
		catalog.tools = append(catalog.tools, toolDefinition{
			Type: "function",
			Function: functionDefinition{
				Name:        name,
				Description: description,
				Parameters:  commandParameterSchema(item.Parameters),
			},
		})
	}
	catalog.tools = append(catalog.tools, toolDefinition{
		Type:     "function",
		Function: helpFunction(),
	})
	catalog.tools = append(catalog.tools, toolDefinition{
		Type:     "function",
		Function: askUserFunction(names),
	})
	encoded, err := json.Marshal(catalog.tools)
	if err != nil {
		return turnCatalog{}, fmt.Errorf("encode assistant tools: %w", err)
	}
	catalog.toolBytes = len(encoded) + toolEnvelopeOverheadBytes
	return catalog, nil
}

func commandModelDescription(hint framework.ModelHint) string {
	description := plaintext.Normalize(hint.Description, framework.MaxModelActionDescriptionLength)
	if description == "" {
		return ""
	}
	examples := make([]string, 0, len(hint.Examples))
	for _, raw := range hint.Examples {
		example := plaintext.Normalize(raw, framework.MaxModelActionExampleLength)
		if example != "" {
			examples = append(examples, fmt.Sprintf("%q", example))
		}
	}
	if len(examples) > 0 {
		description += " Examples: " + strings.Join(examples, ", ")
	}
	return description
}

func commandParameterSchema(parameters []framework.Parameter) map[string]any {
	properties := make(map[string]any, len(parameters))
	required := make([]string, 0, len(parameters))
	order := make([]string, 0, len(parameters))
	for _, p := range parameters {
		property := map[string]any{"type": "string"}
		description := p.ModelSummary
		if strings.TrimSpace(description) == "" {
			description = p.Summary
		}
		if description = plaintext.Normalize(description, framework.MaxModelParameterDescriptionLength); description != "" {
			property["description"] = description
		}
		switch p.Type {
		case framework.ParameterEnum:
			property["enum"] = append([]string(nil), p.Values...)
		case framework.ParameterText:
			property["maxLength"] = framework.MaxTextParameterRunes
		}
		properties[p.Name] = property
		order = append(order, p.Name)
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"propertyOrdering":     order,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func helpFunction() functionDefinition {
	return functionDefinition{
		Name:        toolNameHelp,
		Description: "List what Butler can currently do in this conversation and any relevant availability notes. Use only when the user asks what Butler can do or for help.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"propertyOrdering":     []string{},
			"additionalProperties": false,
		},
	}
}

func askUserFunction(actionNames []string) functionDefinition {
	properties := map[string]any{
		"question": map[string]any{
			"type":        "string",
			"description": "One short, specific question for the user.",
		},
		"args": map[string]any{
			"type":                 "object",
			"description":          "Optional arguments already known for the pending action; keys must be that action's parameter names.",
			"additionalProperties": map[string]any{"type": "string"},
		},
		"remember": map[string]any{
			"type":        "string",
			"description": "Optional short note with the user's original request so it is not lost.",
		},
		"users": map[string]any{
			"type":        "string",
			"description": "Optional compact comma-separated usernames mentioned by the user.",
		},
	}
	order := []string{"question"}
	if len(actionNames) > 0 {
		properties["action"] = map[string]any{
			"type":        "string",
			"enum":        append([]string(nil), actionNames...),
			"description": "Optional name of the action that is waiting for this answer.",
		}
		order = append(order, "action")
	}
	order = append(order, "args", "remember", "users")
	return functionDefinition{
		Name:        toolNameAskUser,
		Description: "Ask the user one short question when a required choice or detail is missing. If completing an action is blocked on the answer, set action to that action's name and put already known arguments in args.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             []string{"question"},
			"propertyOrdering":     order,
			"additionalProperties": false,
		},
	}
}
