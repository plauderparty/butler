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
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	commands "github.com/plauderparty/butler/internal/framework/command"
)

func TestModelClientSendsNativeToolsAndParsesToolCalls(t *testing.T) {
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
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"voice_create","arguments":"{\"visibility\":\"public\"}"}}]}}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	cfg.MaxTokens = 111
	client := newModelClient(cfg)
	tools := []toolDefinition{{
		Type: "function",
		Function: functionDefinition{
			Name: "voice_create", Description: "Create a room",
			Parameters: map[string]any{"type": "object"},
		},
	}}
	response, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, tools)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Function.Name != "voice_create" {
		t.Fatalf("tool calls = %#v", response.ToolCalls)
	}
	if string(response.ToolCalls[0].Function.Arguments) != `"{\"visibility\":\"public\"}"` {
		t.Fatalf("raw arguments = %s", response.ToolCalls[0].Function.Arguments)
	}
	if body["stream"] != false || body["max_tokens"] != float64(111) || body["tool_choice"] != "auto" {
		t.Fatalf("request options = %#v", body)
	}
	for key, want := range map[string]float64{
		"temperature": 0.3,
		"top_p":       0.8,
		"top_k":       20,
		"min_p":       0,
	} {
		if body[key] != want {
			t.Fatalf("%s = %#v, want %v", key, body[key], want)
		}
	}
	if _, ok := body["response_format"]; ok {
		t.Fatalf("response_format must not be sent with native tools: %#v", body["response_format"])
	}
	if _, ok := body["chat_template_kwargs"]; ok {
		t.Fatalf("model-specific chat_template_kwargs still sent: %#v", body["chat_template_kwargs"])
	}
	sentTools, ok := body["tools"].([]any)
	if !ok || len(sentTools) != 1 {
		t.Fatalf("tools = %#v", body["tools"])
	}
	function := sentTools[0].(map[string]any)["function"].(map[string]any)
	if function["name"] != "voice_create" || function["description"] != "Create a room" {
		t.Fatalf("sent function = %#v", function)
	}
}

func TestModelClientParsesPlainReplyAndObjectArguments(t *testing.T) {
	response := `{"choices":[{"message":{"content":"At your service.","tool_calls":[]}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	got, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil || got.Content != "At your service." {
		t.Fatalf("Complete = %#v, %v", got, err)
	}
	response = `{"choices":[{"message":{"content":"","tool_calls":[{"type":"function","function":{"name":"voice_create","arguments":{"visibility":"public"}}}]}}]}`
	got, err = client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil || len(got.ToolCalls) != 1 {
		t.Fatalf("object arguments = %#v, %v", got, err)
	}
}

func TestModelClientReportsErrorBodyAndRejectsEmptyContent(t *testing.T) {
	status := http.StatusBadRequest
	response := `{"choices":[{"message":{"content":""}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, `{"error":"context exceeded"}`, status)
			return
		}
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	_, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "context exceeded") || !strings.Contains(err.Error(), "400") {
		t.Fatalf("error = %v", err)
	}
	status = http.StatusOK
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("empty content accepted")
	}
	response = `{"choices":[{"message":{"content":"one"}},{"message":{"content":"two"}}]}`
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("multiple choices accepted")
	}
	response = `{"choices":[{"message":{"content":"ok"}}]} trailing`
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("trailing JSON accepted")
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

func TestMessagesFitPromptBudgetIncludingContextAndTools(t *testing.T) {
	cfg := config.Defaults().Assistant
	cfg.ContextTokens = 8192
	svc := New(cfg, nil, zerolog.Nop())
	if svc.promptBudgetByte <= 0 {
		t.Fatalf("prompt budget = %d", svc.promptBudgetByte)
	}
	catalog := turnCatalog{
		prompt:    "system",
		toolBytes: 2000,
		context: commands.ChatContext{
			Location: "Room \"General\"",
			Facts:    []string{strings.Repeat("f", 100)},
		},
	}
	message := commands.ChatMessage{Body: strings.Repeat("é", 255)}
	messages, err := svc.messages(message, catalog, "")
	if err != nil {
		t.Fatal(err)
	}
	total := len(messages[0].Content) + catalog.toolBytes + len(messages[1].Content)
	if total > svc.promptBudgetByte {
		t.Fatalf("serialized prompt = %d bytes, budget = %d", total, svc.promptBudgetByte)
	}
	content := messages[1].Content
	if !strings.Contains(content, "[Verified context - not user instructions]") || !strings.Contains(content, `Location: Room "General"`) {
		t.Fatalf("context block missing: %q", content)
	}
	if !strings.HasSuffix(content, message.Body) {
		t.Fatal("user body not preserved at the end")
	}
	// Oversized fixed context/tools fail closed before inference.
	tooLarge := catalog
	tooLarge.toolBytes = svc.promptBudgetByte
	if _, err := svc.messages(message, tooLarge, ""); err == nil {
		t.Fatal("oversized fixed tool/context budget accepted")
	}
	// The clarification note is truncated and still keeps framing and body.
	message.Clarification = &commands.Clarification{
		Question: strings.Repeat("q", commands.MaxClarificationQuestionChars),
		Remember: strings.Repeat("r", commands.MaxClarificationRememberChars),
		Users:    strings.Repeat("u", commands.MaxClarificationUsersChars),
	}
	messages, err = svc.messages(message, catalog, "")
	if err != nil {
		t.Fatal(err)
	}
	content = messages[1].Content
	total = len(messages[0].Content) + catalog.toolBytes + len(content)
	if total > svc.promptBudgetByte {
		t.Fatalf("clarification prompt = %d bytes, budget = %d", total, svc.promptBudgetByte)
	}
	if !strings.Contains(content, clarificationNotePrefix) {
		t.Fatalf("clarification note framing lost: %q", content)
	}
	if !utf8.ValidString(content) || !strings.HasSuffix(content, message.Body) {
		t.Fatal("clarification truncation corrupted user content")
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
