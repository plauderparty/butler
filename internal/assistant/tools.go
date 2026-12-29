// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"fmt"
	"strings"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

const systemPrompt = "You are Butler, the discreet, unflappable private butler of a wealthy household. Answer in the user's language in one short, formal sentence. Use one listed tool when action is needed; never invent tools, arguments or results. Butler validates actions, chooses targets and confirms changes. Use ask_user to request missing information."

const askUserDescription = "Ask the user a short question and keep needed context for the next turn"

// toolSet is the transport projection of the framework's per-message command
// view. It never grants authority: SubmitToolCall maps the chosen tool back to
// a command and repeats every check server-side.
type toolSet struct {
	definitions []modelTool
	byName      map[string]command.ChatCommand
}

func buildTools(view command.ChatView) (toolSet, error) {
	set := toolSet{
		definitions: make([]modelTool, 0, len(view.Commands)+1),
		byName:      make(map[string]command.ChatCommand, len(view.Commands)),
	}
	names := make(map[string]bool, len(view.Commands)+1)
	names[framework.ModelToolAskUser] = true
	for _, item := range view.Commands {
		name := item.Model.Name
		if name == "" {
			return toolSet{}, fmt.Errorf("command %s.%s has no model tool name", item.Feature, item.Command)
		}
		if names[name] {
			return toolSet{}, fmt.Errorf("assistant tool name collision for %s.%s: %s", item.Feature, item.Command, name)
		}
		names[name] = true
		var parameters map[string]any
		if len(item.Parameters) > 0 {
			properties := make(map[string]any, len(item.Parameters))
			required := make([]string, 0, len(item.Parameters))
			for _, p := range item.Parameters {
				prop := map[string]any{"type": "string"}
				if p.Model != "" {
					prop["description"] = p.Model
				}
				if p.Type == framework.ParameterEnum {
					prop["enum"] = append([]string(nil), p.Values...)
				}
				properties[p.Name] = prop
				if p.Required {
					required = append(required, p.Name)
				}
			}
			parameters = map[string]any{
				"type":       "object",
				"properties": properties,
			}
			if len(required) > 0 {
				parameters["required"] = required
			}
		}
		set.definitions = append(set.definitions, modelTool{
			Name: name, Description: item.Model.Description, Parameters: parameters,
		})
		set.byName[name] = item
	}
	set.definitions = append(set.definitions, askUserTool())
	return set, nil
}

func askUserTool() modelTool {
	return modelTool{
		Name:        framework.ModelToolAskUser,
		Description: askUserDescription,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"question": map[string]any{"type": "string", "description": "short question"},
				"remember": map[string]any{"type": "string", "description": "note, max 512 chars"},
				"users":    map[string]any{"type": "string", "description": "usernames only"},
			},
			"required": []string{"question"},
		},
	}
}

func buildSystemPrompt() string {
	return systemPrompt
}

// cleanQuestion normalizes model-produced clarification fields while keeping
// sentence punctuation intact.
func cleanQuestion(text string) string {
	return cleanText(text, maxReplyChars)
}

// cleanText removes controls, collapses whitespace and bounds the result. It
// preserves punctuation unlike cleanReply's word-only use.
func cleanText(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		default:
			return r
		}
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, limit)
}
