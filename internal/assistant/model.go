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

	// Sampling is tuned for the bundled llama.cpp frontend. top_k and min_p are
	// llama.cpp extensions; the JSON schema still enforces response shape, but
	// temperature/top_p/top_k affect action selection as well as phrasing.
	modelTemperature = 0.7
	modelTopP        = 0.8
	modelTopK        = 20
	modelMinP        = 0.0
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// modelToolCall is one OpenAI-compatible function call returned by the local
// model server. Arguments stay raw because llama.cpp may encode them as a JSON
// string or a direct object depending on the chat template.
type modelToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type modelResponse struct {
	Content   string
	ToolCalls []modelToolCall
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

func (c *modelClient) Complete(ctx context.Context, messages []chatMessage, tools []toolDefinition) (modelResponse, error) {
	payload := map[string]any{
		"model":       c.model,
		"messages":    messages,
		"temperature": modelTemperature,
		"top_p":       modelTopP,
		"top_k":       modelTopK,
		"min_p":       modelMinP,
		"max_tokens":  c.maxTokens,
		"stream":      false,
		"tools":       tools,
		"tool_choice": "auto",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return modelResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return modelResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return modelResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if detail != "" {
			return modelResponse{}, fmt.Errorf("model returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return modelResponse{}, fmt.Errorf("model returned HTTP %d", resp.StatusCode)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxModelResponseBytes))
	if err := decoder.Decode(&completion); err != nil {
		return modelResponse{}, fmt.Errorf("decode model response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return modelResponse{}, errors.New("model response contains trailing JSON")
	}
	if len(completion.Choices) != 1 {
		return modelResponse{}, errors.New("model response must contain exactly one choice")
	}
	message := completion.Choices[0].Message
	response := modelResponse{Content: strings.TrimSpace(message.Content)}
	for _, call := range message.ToolCalls {
		toolCall := modelToolCall{ID: call.ID, Type: call.Type}
		toolCall.Function.Name = call.Function.Name
		toolCall.Function.Arguments = append(json.RawMessage(nil), call.Function.Arguments...)
		response.ToolCalls = append(response.ToolCalls, toolCall)
	}
	if response.Content == "" && len(response.ToolCalls) == 0 {
		return modelResponse{}, errors.New("model returned empty content")
	}
	return response, nil
}
