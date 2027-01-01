// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

const (
	protocolDo       = "do"
	protocolArgs     = "args"
	protocolAsk      = "ask"
	protocolSay      = "say"
	protocolRemember = "remember"
	protocolUsers    = "users"
)

type parsedTurn struct {
	Action *command.ToolCall
	Ask    *command.Clarification
	Reply  string
	Help   bool
}

// parseModelTurn accepts one explicit branch from the model: a native tool
// call, one ask_user call, or a plain conversational reply. The legacy JSON
// envelope is still accepted as a constrained fallback when the server returns
// JSON content instead of tool_calls, but it is never advertised to the model.
func parseModelTurn(response modelResponse, catalog turnCatalog) (parsedTurn, error) {
	content := strings.TrimSpace(response.Content)
	if len(response.ToolCalls) > 0 {
		if content != "" {
			return parsedTurn{}, errors.New("model returned both text and a tool call")
		}
		if len(response.ToolCalls) != 1 {
			return parsedTurn{}, errors.New("model must return exactly one tool call")
		}
		call := response.ToolCalls[0]
		if call.Type != "" && call.Type != "function" {
			return parsedTurn{}, errors.New("model returned an unsupported tool call type")
		}
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			return parsedTurn{}, errors.New("model tool call is missing a name")
		}
		if name == toolNameAskUser {
			return parseNativeAsk(call.Function.Arguments, catalog)
		}
		if name == toolNameHelp {
			arguments, err := decodeArgumentsObject(call.Function.Arguments)
			if err != nil || len(arguments) != 0 {
				return parsedTurn{}, errors.New("butler_help does not accept arguments")
			}
			return parsedTurn{Help: true}, nil
		}
		entry, ok := catalog.byName[name]
		if !ok {
			return parsedTurn{}, errors.New("model selected an unknown action")
		}
		arguments, err := decodeArgumentsObject(call.Function.Arguments)
		if err != nil {
			return parsedTurn{}, err
		}
		action, err := parseActionArguments(entry, arguments, false)
		if err != nil {
			return parsedTurn{}, err
		}
		return parsedTurn{Action: action}, nil
	}
	if content == "" {
		return parsedTurn{}, errors.New("model returned empty content")
	}
	if strings.HasPrefix(content, "{") {
		return parseLegacyModelTurn(content, catalog)
	}
	if replyLooksLikeAction(content, catalog) {
		return parsedTurn{}, errors.New("model returned an action as text instead of a tool call")
	}
	return parsedTurn{Reply: content}, nil
}

func parseNativeAsk(raw json.RawMessage, catalog turnCatalog) (parsedTurn, error) {
	arguments, err := decodeArgumentsObject(raw)
	if err != nil {
		return parsedTurn{}, err
	}
	if err := rejectUnknownKeys(arguments, "question", "action", "args", "remember", "users"); err != nil {
		return parsedTurn{}, err
	}
	question, err := decodeJSONString(arguments["question"])
	if err != nil || strings.TrimSpace(question) == "" {
		return parsedTurn{}, errors.New("model question is empty")
	}
	ask := &command.Clarification{Question: question}
	if rawRemember, exists := arguments["remember"]; exists {
		value, err := decodeJSONString(rawRemember)
		if err != nil {
			return parsedTurn{}, errors.New("model clarification note must be a string")
		}
		ask.Remember = value
	}
	if rawUsers, exists := arguments["users"]; exists {
		value, err := decodeJSONString(rawUsers)
		if err != nil {
			return parsedTurn{}, errors.New("model clarification users must be a string")
		}
		ask.Users = value
	}
	if rawAction, exists := arguments["action"]; exists {
		name, err := decodeJSONString(rawAction)
		if err != nil || strings.TrimSpace(name) == "" {
			return parsedTurn{}, errors.New("model pending action must be a non-empty string")
		}
		entry, ok := catalog.byName[strings.TrimSpace(name)]
		if !ok {
			return parsedTurn{}, errors.New("model pending action is unknown")
		}
		partial := map[string]json.RawMessage{}
		if rawArgs, hasArgs := arguments["args"]; hasArgs {
			partial, err = decodeArgumentsObject(rawArgs)
			if err != nil {
				return parsedTurn{}, errors.New("model pending action arguments must be an object")
			}
		}
		action, err := parseActionArguments(entry, partial, true)
		if err != nil {
			return parsedTurn{}, err
		}
		ask.Action = &command.PendingAction{
			Name:      entry.item.Model.Name,
			Feature:   entry.item.Feature,
			Command:   entry.item.Command,
			Arguments: action.Arguments,
		}
	} else if _, hasArgs := arguments["args"]; hasArgs {
		return parsedTurn{}, errors.New("model supplied pending arguments without a pending action")
	}
	return parsedTurn{Ask: ask}, nil
}

func parseActionArguments(entry catalogCommand, given map[string]json.RawMessage, partial bool) (*command.ToolCall, error) {
	action := &command.ToolCall{
		Feature: entry.item.Feature, Command: entry.item.Command,
		Arguments: make(map[string]string),
	}
	if len(entry.item.Parameters) == 0 && len(given) > 0 {
		return nil, errors.New("model supplied arguments for a zero-argument action")
	}
	params := make(map[string]framework.Parameter, len(entry.item.Parameters))
	for _, p := range entry.item.Parameters {
		params[p.Name] = p
	}
	for key, rawValue := range given {
		param, exists := params[key]
		if !exists {
			return nil, errors.New("model supplied an unknown action argument")
		}
		value, err := decodeJSONString(rawValue)
		if err != nil || strings.TrimSpace(value) == "" {
			return nil, errors.New("model action argument must be a non-empty string")
		}
		value = strings.TrimSpace(value)
		if len(param.Values) > 0 {
			canonical := ""
			for _, allowed := range param.Values {
				if strings.EqualFold(allowed, value) {
					canonical = allowed
					break
				}
			}
			if canonical == "" {
				return nil, errors.New("model action argument is outside its allowed values")
			}
			value = canonical
		}
		action.Arguments[key] = value
	}
	if !partial {
		for _, p := range entry.item.Parameters {
			if p.Required {
				if _, exists := action.Arguments[p.Name]; !exists {
					return nil, errors.New("model action is missing a required argument")
				}
			}
		}
	}
	return action, nil
}

// decodeArgumentsObject accepts both a JSON object and a JSON string containing
// an object, because llama.cpp chat templates differ in how they encode tool
// call arguments.
func decodeArgumentsObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return nil, errors.New("model tool arguments must be a JSON object")
		}
		if strings.TrimSpace(encoded) == "" {
			return map[string]json.RawMessage{}, nil
		}
		trimmed = []byte(encoded)
	}
	object, err := decodeJSONObject(trimmed)
	if err != nil {
		return nil, errors.New("model tool arguments must be a JSON object")
	}
	return object, nil
}

// parseLegacyModelTurn retains constrained-JSON compatibility for servers or
// tests that return the older envelope as message content. It is never part of
// the model-facing instruction or tool catalog.
func parseLegacyModelTurn(content string, catalog turnCatalog) (parsedTurn, error) {
	raw, err := decodeJSONObject([]byte(content))
	if err != nil {
		return parsedTurn{}, fmt.Errorf("decode model response: %w", err)
	}
	_, hasDo := raw[protocolDo]
	_, hasAsk := raw[protocolAsk]
	_, hasSay := raw[protocolSay]
	modes := 0
	for _, present := range []bool{hasDo, hasAsk, hasSay} {
		if present {
			modes++
		}
	}
	if modes != 1 {
		return parsedTurn{}, errors.New("model response must contain exactly one of do, ask or say")
	}
	if hasDo {
		return parseLegacyAction(raw, catalog)
	}
	if hasAsk {
		return parseLegacyQuestion(raw)
	}
	return parseLegacyReply(raw, catalog)
}

func parseLegacyAction(raw map[string]json.RawMessage, catalog turnCatalog) (parsedTurn, error) {
	if err := rejectUnknownKeys(raw, protocolDo, protocolArgs); err != nil {
		return parsedTurn{}, err
	}
	name, err := decodeJSONString(raw[protocolDo])
	if err != nil || name == "" {
		return parsedTurn{}, errors.New("model action is missing a name")
	}
	entry, ok := catalog.byName[name]
	if !ok {
		return parsedTurn{}, errors.New("model selected an unknown action")
	}
	arguments := map[string]json.RawMessage{}
	if rawArgs, exists := raw[protocolArgs]; exists {
		arguments, err = decodeJSONObject(rawArgs)
		if err != nil {
			return parsedTurn{}, errors.New("model action arguments must be an object")
		}
	}
	action, err := parseActionArguments(entry, arguments, false)
	if err != nil {
		return parsedTurn{}, err
	}
	return parsedTurn{Action: action}, nil
}

func parseLegacyQuestion(raw map[string]json.RawMessage) (parsedTurn, error) {
	if err := rejectUnknownKeys(raw, protocolAsk, protocolRemember, protocolUsers); err != nil {
		return parsedTurn{}, err
	}
	question, err := decodeJSONString(raw[protocolAsk])
	if err != nil || strings.TrimSpace(question) == "" {
		return parsedTurn{}, errors.New("model question is empty")
	}
	ask := &command.Clarification{Question: question}
	if rawRemember, exists := raw[protocolRemember]; exists {
		value, err := decodeJSONString(rawRemember)
		if err != nil {
			return parsedTurn{}, errors.New("model clarification note must be a string")
		}
		ask.Remember = value
	}
	if rawUsers, exists := raw[protocolUsers]; exists {
		value, err := decodeJSONString(rawUsers)
		if err != nil {
			return parsedTurn{}, errors.New("model clarification users must be a string")
		}
		ask.Users = value
	}
	return parsedTurn{Ask: ask}, nil
}

func parseLegacyReply(raw map[string]json.RawMessage, catalog turnCatalog) (parsedTurn, error) {
	if err := rejectUnknownKeys(raw, protocolSay); err != nil {
		return parsedTurn{}, err
	}
	reply, err := decodeJSONString(raw[protocolSay])
	if err != nil || strings.TrimSpace(reply) == "" {
		return parsedTurn{}, errors.New("model reply is empty")
	}
	if replyLooksLikeAction(reply, catalog) {
		return parsedTurn{}, errors.New("model returned an action as text instead of an action call")
	}
	return parsedTurn{Reply: reply}, nil
}

func replyLooksLikeAction(reply string, catalog turnCatalog) bool {
	reply = strings.ToLower(strings.TrimSpace(reply))
	for name := range catalog.byName {
		name = strings.ToLower(name)
		if !strings.HasPrefix(reply, name) {
			continue
		}
		if len(reply) == len(name) {
			return true
		}
		next, _ := utf8.DecodeRuneInString(reply[len(name):])
		if unicode.IsSpace(next) || next == '(' || next == ':' {
			return true
		}
	}
	return false
}

func rejectUnknownKeys(raw map[string]json.RawMessage, allowed ...string) error {
	allowedSet := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = true
	}
	for key := range raw {
		if !allowedSet[key] {
			return fmt.Errorf("model response contains unexpected field %q", key)
		}
	}
	return nil
}

func decodeJSONObject(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var object map[string]json.RawMessage
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("expected a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("response contains trailing JSON")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected a JSON object")
	}
	return object, nil
}

func decodeJSONString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", errors.New("expected a JSON string")
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", err
	}
	return value, nil
}
