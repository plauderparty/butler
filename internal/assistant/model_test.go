// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plauderparty/butler/internal/config"
)

func TestModelClientSendsToolSchemaAndParsesToolCalls(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"probe_show","arguments":"{\"who\":\"kalle\"}"}}]}}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	cfg.MaxTokens = 111
	client := newModelClient(cfg)
	tools := []modelTool{{
		Name: "probe_show", Description: "Show state",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
	got, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, tools)
	if err != nil || got.Call == nil || got.Call.Name != "probe_show" || got.Call.Arguments["who"] != "kalle" {
		t.Fatalf("Complete = %+v, %v", got, err)
	}
	if body["stream"] != false || body["temperature"] != float64(0) || body["max_tokens"] != float64(111) {
		t.Fatalf("request options = %#v", body)
	}
	if _, ok := body["response_format"]; ok {
		t.Fatalf("legacy response_format still sent: %#v", body["response_format"])
	}
	if body["tool_choice"] != "auto" {
		t.Fatalf("tool_choice = %#v", body["tool_choice"])
	}
	wireTools, ok := body["tools"].([]any)
	if !ok || len(wireTools) != 1 {
		t.Fatalf("tools = %#v", body["tools"])
	}
	function := wireTools[0].(map[string]any)["function"].(map[string]any)
	if function["name"] != "probe_show" || function["parameters"] == nil {
		t.Fatalf("tool schema = %#v", function)
	}
	kwargs := body["chat_template_kwargs"].(map[string]any)
	if kwargs["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %#v", kwargs)
	}
}

func TestModelClientOmitsParametersForZeroArgToolsAndReportsErrorBody(t *testing.T) {
	var body map[string]any
	status := http.StatusBadRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			_ = json.NewDecoder(r.Body).Decode(&body)
			http.Error(w, `{"error":"context exceeded"}`, status)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	_, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, []modelTool{{Name: "probe_mine", Description: "Show"}})
	if err == nil || !strings.Contains(err.Error(), "context exceeded") || !strings.Contains(err.Error(), "400") {
		t.Fatalf("error = %v", err)
	}
	wireTools := body["tools"].([]any)
	function := wireTools[0].(map[string]any)["function"].(map[string]any)
	if _, exists := function["parameters"]; exists {
		t.Fatalf("zero-arg tool sent parameters: %#v", function)
	}
}

func TestModelClientParsesTextReplyAndRejectsMultipleToolCalls(t *testing.T) {
	response := `{"choices":[{"message":{"content":"hello"}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	got, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil || got.Reply != "hello" || got.Call != nil {
		t.Fatalf("Complete = %+v, %v", got, err)
	}
	response = `{"choices":[{"message":{"content":null,"tool_calls":[{"type":"function","function":{"name":"a","arguments":"{}"}},{"type":"function","function":{"name":"b","arguments":"{}"}}]}}]}`
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("accepted multiple tool calls")
	}
}

func TestModelClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = redirect.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user"}}, nil); err == nil {
		t.Fatal("redirected model request succeeded")
	}
	if targetHits.Load() != 0 {
		t.Fatal("model client followed a redirect")
	}
}

func TestModelClientReadinessRequiresHTTP200(t *testing.T) {
	status := http.StatusServiceUnavailable
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	if client.Ready(context.Background()) {
		t.Fatal("503 reported ready")
	}
	status = http.StatusOK
	if !client.Ready(context.Background()) {
		t.Fatal("200 reported unavailable")
	}
}

func TestCleanReplyRemovesControlsAndBoundsLength(t *testing.T) {
	got := cleanReply("  hello\n\x00world\t" + strings.Repeat("x", 900))
	if strings.ContainsAny(got, "\n\x00\t") || !strings.HasPrefix(got, "hello world ") {
		t.Fatalf("cleanReply = %q", got[:20])
	}
	if len([]rune(got)) != maxReplyChars {
		t.Fatalf("cleanReply length = %d, want %d", len([]rune(got)), maxReplyChars)
	}
}
