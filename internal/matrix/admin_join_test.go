// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"maunium.net/go/mautrix/id"
)

func TestTuwunelAdminJoinerUsesNarrowEndpoints(t *testing.T) {
	var checked, joined bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, `{"errcode":"M_UNKNOWN_TOKEN"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_synapse/admin/v2/users":
			checked = true
			_, _ = w.Write([]byte(`{"users":[],"total":0}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/_synapse/admin/v1/join/"):
			var body struct {
				UserID string `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.UserID != "@alice:example.org" {
				t.Errorf("user_id = %q", body.UserID)
			}
			joined = true
			_, _ = w.Write([]byte(`{"room_id":"!room:example.org"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	joiner := newTuwunelAdminJoiner(b)
	if err := joiner.Check(context.Background()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if err := joiner.JoinLocalUser(context.Background(), id.RoomID("!room:example.org"), id.UserID("@alice:example.org")); err != nil {
		t.Fatalf("join: %v", err)
	}
	if !checked || !joined {
		t.Fatalf("checked=%t joined=%t", checked, joined)
	}
}

func TestTuwunelAdminJoinerReportsMissingPrivilege(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN"}`))
	}))
	defer server.Close()

	b, _ := newMatrixTestBot(t, server.URL)
	err := newTuwunelAdminJoiner(b).Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not a homeserver administrator") {
		t.Fatalf("check error = %v, want not_server_admin", err)
	}
}
