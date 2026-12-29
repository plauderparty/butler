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

func TestModelClientSendsConstrainedResponseSchema(t *testing.T) {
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
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"say\":\"hello\"}"}}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	cfg.MaxTokens = 111
	client := newModelClient(cfg)
	schema := map[string]any{"type": "object"}
	got, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, schema)
	if err != nil || got != `{"say":"hello"}` {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if body["stream"] != false || body["max_tokens"] != float64(111) {
		t.Fatalf("request options = %#v", body)
	}
	for key, want := range map[string]float64{
		"temperature": 0.7,
		"top_p":       0.8,
		"top_k":       20,
		"min_p":       0,
	} {
		if body[key] != want {
			t.Fatalf("%s = %#v, want %v", key, body[key], want)
		}
	}
	if _, ok := body["tools"]; ok {
		t.Fatalf("legacy tools still sent: %#v", body["tools"])
	}
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("legacy tool_choice still sent: %#v", body["tool_choice"])
	}
	format, ok := body["response_format"].(map[string]any)
	if !ok || format["type"] != "json_schema" {
		t.Fatalf("response_format = %#v", body["response_format"])
	}
	jsonSchema := format["json_schema"].(map[string]any)
	if jsonSchema["name"] != "butler_turn" || jsonSchema["strict"] != true {
		t.Fatalf("json_schema = %#v", jsonSchema)
	}
	if jsonSchema["schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("schema = %#v", jsonSchema["schema"])
	}
	kwargs := body["chat_template_kwargs"].(map[string]any)
	if kwargs["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %#v", kwargs)
	}
}

func TestModelClientReportsErrorBodyAndRejectsEmptyContent(t *testing.T) {
	var body map[string]any
	status := http.StatusBadRequest
	response := `{"choices":[{"message":{"content":""}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			_ = json.NewDecoder(r.Body).Decode(&body)
			if status != http.StatusOK {
				http.Error(w, `{"error":"context exceeded"}`, status)
				return
			}
			_, _ = w.Write([]byte(response))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	client := newModelClient(cfg)
	schema := map[string]any{"type": "object"}
	_, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, schema)
	if err == nil || !strings.Contains(err.Error(), "context exceeded") || !strings.Contains(err.Error(), "400") {
		t.Fatalf("error = %v", err)
	}
	if _, ok := body["tools"]; ok {
		t.Fatalf("legacy tools sent: %#v", body["tools"])
	}
	status = http.StatusOK
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, schema); err == nil {
		t.Fatal("empty content accepted")
	}
	response = `{"choices":[{"message":{"content":"{\"say\":\"hi\"}"}},{"message":{"content":"{}"}}]}`
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, schema); err == nil {
		t.Fatal("multiple choices accepted")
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
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user"}}, map[string]any{}); err == nil {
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

func TestMessagesFitPromptBudgetAndTrimClarificationNote(t *testing.T) {
	cfg := config.Defaults().Assistant
	svc := New(cfg, nil, zerolog.Nop())
	if svc.promptBudgetByte <= 0 {
		t.Fatalf("prompt budget = %d", svc.promptBudgetByte)
	}
	message := commands.ChatMessage{Body: strings.Repeat("é", 255)}
	messages, err := svc.messages(message, strings.Repeat("s", 1000))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(messages[0].Content) + len(messages[1].Content); got > svc.promptBudgetByte {
		t.Fatalf("serialized prompt = %d bytes, budget = %d", got, svc.promptBudgetByte)
	}
	if _, err := svc.messages(message, strings.Repeat("s", svc.promptBudgetByte)); err == nil {
		t.Fatal("oversized system prompt accepted")
	}

	message.Clarification = &commands.Clarification{
		Question: strings.Repeat("q", commands.MaxClarificationQuestionChars),
		Remember: strings.Repeat("r", commands.MaxClarificationRememberChars),
		Users:    strings.Repeat("u", commands.MaxClarificationUsersChars),
	}
	messages, err = svc.messages(message, strings.Repeat("s", 1900))
	if err != nil {
		t.Fatal(err)
	}
	content := messages[1].Content
	if len(messages[0].Content)+len(content) > svc.promptBudgetByte {
		t.Fatalf("clarification prompt = %d bytes, budget = %d", len(messages[0].Content)+len(content), svc.promptBudgetByte)
	}
	if !strings.Contains(content, clarificationNotePrefix) || !strings.HasSuffix(strings.SplitN(content, "\n", 2)[0], clarificationNoteSuffix) {
		t.Fatalf("truncated clarification note lost framing: %q", content)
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
