// SPDX-License-Identifier: GPL-3.0-or-later

package mautrixcompat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeStickyJSON(t *testing.T) {
	input := `{
		"type":"m.rtc.member",
		"event_id":"$event",
		"sender":"@alice:test",
		"origin_server_ts":1700000000000,
		"sticky":{"duration_ms":600000},
		"unsigned":{"sticky_duration_remaining_ms":300000},
		"content":{
			"sticky":{"duration_ms":1},
			"big":9007199254740993
		}
	}`
	out, changed, err := NormalizeStickyJSON([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected sticky JSON to be normalized")
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["msc4354_sticky"].(map[string]any); !ok {
		t.Fatalf("normalized sticky field missing: %s", out)
	}
	if _, exists := decoded["sticky"]; exists {
		t.Fatalf("stable sticky field was not replaced: %s", out)
	}
	unsigned := decoded["unsigned"].(map[string]any)
	if _, ok := unsigned["msc4354_sticky_duration_ttl_ms"]; !ok {
		t.Fatalf("normalized unsigned TTL missing: %s", out)
	}
	if _, exists := unsigned["sticky_duration_remaining_ms"]; exists {
		t.Fatalf("stable unsigned TTL was not replaced: %s", out)
	}
	content := decoded["content"].(map[string]any)
	if _, ok := content["sticky"]; !ok {
		t.Fatalf("event content was rewritten: %s", out)
	}
	if !strings.Contains(string(out), "9007199254740993") {
		t.Fatalf("large integer lost precision: %s", out)
	}
}

func TestNormalizeStickySyncSection(t *testing.T) {
	input := `{"rooms":{"join":{"!room:test":{"timeline":{"events":[]},"sticky":{"events":[{"type":"m.rtc.member","event_id":"$event","sender":"@alice:test","sticky":{"duration_ms":1000}}]}}}}}`
	out, changed, err := NormalizeStickyJSON([]byte(input))
	if err != nil || !changed {
		t.Fatalf("normalize: changed=%v err=%v", changed, err)
	}
	var decoded struct {
		Rooms struct {
			Join map[string]struct {
				Sticky struct {
					Events []struct {
						Sticky struct {
							DurationMS int64 `json:"duration_ms"`
						} `json:"msc4354_sticky"`
					} `json:"events"`
				} `json:"msc4354_sticky"`
			} `json:"join"`
		} `json:"rooms"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	events := decoded.Rooms.Join["!room:test"].Sticky.Events
	if len(events) != 1 || events[0].Sticky.DurationMS != 1000 {
		t.Fatalf("normalized sync sticky section = %+v (%s)", events, out)
	}
}

func TestNormalizeStickyJSONLeavesUnrelatedBodiesAlone(t *testing.T) {
	input := `{"events":[{"type":"m.room.message","event_id":"$event","content":{"sticky":{"duration_ms":1}}}]}`
	out, changed, err := NormalizeStickyJSON([]byte(input))
	if err != nil || changed || string(out) != input {
		t.Fatalf("unrelated body changed: changed=%v err=%v out=%s", changed, err, out)
	}
}

func TestNormalizeStickyJSONRejectsTrailingValues(t *testing.T) {
	if _, _, err := NormalizeStickyJSON([]byte(`{"sticky":{}} {"sticky":{}}`)); err == nil {
		t.Fatal("expected trailing JSON value to be rejected")
	}
}

func TestStickyTransportNormalizesJSONResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"sticky":{"duration_ms":1000},"type":"m.rtc.member","sender":"@alice:test","event_id":"$event","content":{}}`)
	}))
	defer server.Close()
	cli := &http.Client{Transport: &StickyTransport{}}
	resp, err := cli.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"msc4354_sticky"`) {
		t.Fatalf("transport did not normalize body: %s", body)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Fatalf("content length = %d, body = %d", resp.ContentLength, len(body))
	}
}
