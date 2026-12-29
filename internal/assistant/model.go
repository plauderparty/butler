// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/plauderparty/butler/internal/config"
)

const (
	maxModelResponseBytes = 256 << 10
	healthTimeout         = 1500 * time.Millisecond
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type modelTool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type modelCall struct {
	Name      string
	Arguments map[string]string
}

type modelCompletion struct {
	Reply string
	Call  *modelCall
}

// modelClient speaks the llama.cpp OpenAI-compatible chat completions API. It
// deliberately bypasses environment proxies and redirects so room content
// cannot be forwarded outside the configured local endpoint.
type modelClient struct {
	baseURL   string
	model     string
	maxTokens int
	http      *http.Client
}

func newModelClient(cfg config.Assistant) *modelClient {
	transport := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          1,
		MaxIdleConnsPerHost:   1,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: cfg.Timeout,
	}
	return &modelClient{
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		model:     "butler",
		maxTokens: cfg.MaxTokens,
		http: &http.Client{
			Timeout:   cfg.Timeout,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Ready reports llama.cpp /health readiness. A 200 means the model finished
// loading; a loading process responds 503. This is checked before every new
// model request so an unavailable model falls back to explicit commands.
func (c *modelClient) Ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

func (c *modelClient) Complete(ctx context.Context, messages []chatMessage, tools []modelTool) (modelCompletion, error) {
	wireTools := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function := map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
		}
		if tool.Parameters != nil {
			function["parameters"] = tool.Parameters
		}
		wireTools = append(wireTools, map[string]any{
			"type":     "function",
			"function": function,
		})
	}
	payload := map[string]any{
		"model":       c.model,
		"messages":    messages,
		"tools":       wireTools,
		"tool_choice": "auto",
		"temperature": 0,
		"max_tokens":  c.maxTokens,
		"stream":      false,
		// Qwen3.5 thinks by default. Thinking burns the generation budget on a
		// single core and is unnecessary for a constrained tool selection.
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return modelCompletion{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return modelCompletion{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return modelCompletion{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if detail != "" {
			return modelCompletion{}, fmt.Errorf("model returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return modelCompletion{}, fmt.Errorf("model returned HTTP %d", resp.StatusCode)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxModelResponseBytes))
	if err := decoder.Decode(&completion); err != nil {
		return modelCompletion{}, fmt.Errorf("decode model response: %w", err)
	}
	if len(completion.Choices) != 1 {
		return modelCompletion{}, errors.New("model response must contain exactly one choice")
	}
	message := completion.Choices[0].Message
	switch len(message.ToolCalls) {
	case 0:
		content := strings.TrimSpace(message.Content)
		if content == "" {
			return modelCompletion{}, errors.New("model returned neither text nor a tool call")
		}
		return modelCompletion{Reply: content}, nil
	case 1:
		call := message.ToolCalls[0]
		if call.Type != "" && call.Type != "function" {
			return modelCompletion{}, errors.New("model returned an unsupported tool call type")
		}
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			return modelCompletion{}, errors.New("model returned a tool call without a name")
		}
		args, err := decodeToolArguments(call.Function.Arguments)
		if err != nil {
			return modelCompletion{}, fmt.Errorf("decode tool arguments: %w", err)
		}
		return modelCompletion{Call: &modelCall{Name: name, Arguments: args}}, nil
	default:
		return modelCompletion{}, errors.New("model returned more than one tool call")
	}
}

func decodeToolArguments(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var args map[string]string
	if err := decoder.Decode(&args); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("arguments contain trailing JSON")
	}
	if args == nil {
		args = map[string]string{}
	}
	return args, nil
}
