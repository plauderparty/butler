// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
)

const (
	protocolDo       = "do"
	protocolArgs     = "args"
	protocolTarget   = "target"
	protocolAsk      = "ask"
	protocolSay      = "say"
	protocolRemember = "remember"
	protocolUsers    = "users"
)

type parsedTurn struct {
	Action *command.ToolCall
	Ask    *command.Clarification
	Reply  string
}

// parseModelTurn accepts only one explicit protocol branch. Structured action
// calls are the sole way model output can reach SubmitToolCall; action-like
// prose in a reply is rejected rather than reinterpreted or sent to chat.
func parseModelTurn(content string, catalog turnCatalog) (parsedTurn, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return parsedTurn{}, errors.New("model returned empty content")
	}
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
		return parseModelAction(raw, catalog)
	}
	if hasAsk {
		return parseModelQuestion(raw)
	}
	return parseModelReply(raw, catalog)
}

func parseModelAction(raw map[string]json.RawMessage, catalog turnCatalog) (parsedTurn, error) {
	if err := rejectUnknownKeys(raw, protocolDo, protocolArgs, protocolTarget); err != nil {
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
	action := &command.ToolCall{
		Feature: entry.item.Feature, Command: entry.item.Command,
		Arguments: make(map[string]string),
	}
	if rawArgs, exists := raw[protocolArgs]; exists {
		if len(entry.item.Parameters) == 0 {
			return parsedTurn{}, errors.New("model supplied arguments for a zero-argument action")
		}
		given, err := decodeJSONObject(rawArgs)
		if err != nil {
			return parsedTurn{}, errors.New("model action arguments must be an object")
		}
		params := make(map[string]framework.Parameter, len(entry.item.Parameters))
		for _, p := range entry.item.Parameters {
			params[p.Name] = p
		}
		for key, rawValue := range given {
			param, exists := params[key]
			if !exists {
				return parsedTurn{}, errors.New("model supplied an unknown action argument")
			}
			value, err := decodeJSONString(rawValue)
			if err != nil || strings.TrimSpace(value) == "" {
				return parsedTurn{}, errors.New("model action argument must be a non-empty string")
			}
			if len(param.Values) > 0 && !slices.Contains(param.Values, value) {
				return parsedTurn{}, errors.New("model action argument is outside its allowed values")
			}
			action.Arguments[key] = value
		}
	}
	for _, p := range entry.item.Parameters {
		if p.Required {
			if _, exists := action.Arguments[p.Name]; !exists {
				return parsedTurn{}, errors.New("model action is missing a required argument")
			}
		}
	}
	if rawTarget, exists := raw[protocolTarget]; exists {
		target, err := decodeJSONString(rawTarget)
		if err != nil {
			return parsedTurn{}, errors.New("model target must be a string")
		}
		target = strings.TrimSpace(target)
		if utf8.RuneCountInString(target) > framework.MaxModelTargetHintRunes {
			return parsedTurn{}, errors.New("model target hint is too long")
		}
		action.TargetHint = target
	}
	return parsedTurn{Action: action}, nil
}

func parseModelQuestion(raw map[string]json.RawMessage) (parsedTurn, error) {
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

func parseModelReply(raw map[string]json.RawMessage, catalog turnCatalog) (parsedTurn, error) {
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
