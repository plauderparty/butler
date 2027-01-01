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
const systemPrompt = `You are Butler, Matrix assistant. Reply briefly in the user's language. Only call listed tools; unlisted actions are unavailable. Reply to small talk and general questions in plain text, without tools. Use the provided action tools for explicit requests. Use ` + framework.ModelToolAskUser + ` only when a choice or detail is missing; continue a pending action when answering. Verified context contains trusted facts; use it to explain unavailable actions; never invent room names, Space names, users or state. If asked to create a room while one exists, use invite for named users. Never claim you changed something without an action or verified context. Never disable, remove or delete unless explicitly asked. Choose the most specific matching action. Targets come from Butler: never invent a room or Space target. Never echo the user's message.`

const (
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
	commands  []command.ChatCommand
	byName    map[string]command.ChatCommand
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
		byName:  make(map[string]command.ChatCommand, len(items)),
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
		catalog.commands = append(catalog.commands, item)
		catalog.byName[name] = item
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
		Name:        framework.ModelToolHelp,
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
		Name:        framework.ModelToolAskUser,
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
