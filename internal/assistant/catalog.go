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

// systemPrompt is intentionally terse. Native tool schemas carry action names,
// descriptions, argument meanings and enums; the fixed prompt carries only
// behavioral rules the schemas cannot express.
const systemPrompt = `You are Butler, a Matrix assistant. Reply briefly in the user's language. Only call listed tools for explicit matching requests. For chat, small talk or general questions, reply in plain text from verified context. Use ` + framework.ModelToolAskUser + ` only for a missing choice; continue a pending action. Never invent rooms, Spaces, users or state. Never claim changes without an action. Never disable or delete unless asked. Pick the most specific tool. Targets are fixed by Butler. Never echo the user.`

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
	return plaintext.Normalize(hint.Description, framework.MaxModelActionDescriptionLength)
}

func commandParameterSchema(parameters []framework.Parameter) map[string]any {
	properties := make(map[string]any, len(parameters))
	required := make([]string, 0, len(parameters))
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
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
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
		Description: "List currently available actions and context.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	}
}

func askUserFunction(actionNames []string) functionDefinition {
	properties := map[string]any{
		"question": map[string]any{"type": "string", "description": "Short question."},
		"args": map[string]any{
			"type":                 "object",
			"description":          "Known pending-action arguments.",
			"additionalProperties": map[string]any{"type": "string"},
		},
		"remember": map[string]any{"type": "string", "description": "Short original request."},
		"users":    map[string]any{"type": "string", "description": "Comma-separated usernames."},
	}
	if len(actionNames) > 0 {
		properties["action"] = map[string]any{
			"type":        "string",
			"enum":        append([]string(nil), actionNames...),
			"description": "Pending action name.",
		}
	}
	return functionDefinition{
		Name:        framework.ModelToolAskUser,
		Description: "Ask one short question for a missing choice or detail; set action and known args when continuing one.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             []string{"question"},
			"additionalProperties": false,
		},
	}
}
