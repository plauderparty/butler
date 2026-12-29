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

func (c *modelClient) Complete(ctx context.Context, messages []chatMessage, schema map[string]any) (string, error) {
	payload := map[string]any{
		"model":       c.model,
		"messages":    messages,
		"temperature": modelTemperature,
		"top_p":       modelTopP,
		"top_k":       modelTopK,
		"min_p":       modelMinP,
		"max_tokens":  c.maxTokens,
		"stream":      false,
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "butler_turn",
				"strict": true,
				"schema": schema,
			},
		},
		// Qwen3 is a hybrid reasoning model. Thinking burns the generation
		// budget on a single core and is unnecessary for constrained selection.
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if detail != "" {
			return "", fmt.Errorf("model returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return "", fmt.Errorf("model returned HTTP %d", resp.StatusCode)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxModelResponseBytes))
	if err := decoder.Decode(&completion); err != nil {
		return "", fmt.Errorf("decode model response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errors.New("model response contains trailing JSON")
	}
	if len(completion.Choices) != 1 {
		return "", errors.New("model response must contain exactly one choice")
	}
	content := strings.TrimSpace(completion.Choices[0].Message.Content)
	if content == "" {
		return "", errors.New("model returned empty content")
	}
	return content, nil
}
