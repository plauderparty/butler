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

func TestModelClientSendsConstrainedNonStreamingRequest(t *testing.T) {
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
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"action\":\"reply\",\"text\":\"ok\"}"}}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Assistant
	cfg.BaseURL = server.URL
	cfg.Timeout = 2 * time.Second
	cfg.MaxTokens = 111
	client := newModelClient(cfg)
	got, err := client.Complete(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, json.RawMessage(`{"anyOf":[]}`))
	if err != nil || got != `{"action":"reply","text":"ok"}` {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if body["stream"] != false || body["temperature"] != float64(0) || body["max_tokens"] != float64(111) {
		t.Fatalf("request options = %#v", body)
	}
	format := body["response_format"].(map[string]any)
	if format["type"] != "json_schema" || format["json_schema"].(map[string]any)["name"] != "butler_action" {
		t.Fatalf("response_format = %#v", format)
	}
	kwargs := body["chat_template_kwargs"].(map[string]any)
	if kwargs["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %#v", kwargs)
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
	if _, err := client.Complete(context.Background(), []chatMessage{{Role: "user"}}, json.RawMessage(`{}`)); err == nil {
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
	got := cleanReply("  hello\n\x00world\t" + strings.Repeat("x", 500))
	if strings.ContainsAny(got, "\n\x00\t") || !strings.HasPrefix(got, "hello world ") {
		t.Fatalf("cleanReply = %q", got[:20])
	}
	if len([]rune(got)) != maxReplyChars {
		t.Fatalf("cleanReply length = %d, want %d", len([]rune(got)), maxReplyChars)
	}
}
