// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppserviceE2EEInitializesDeviceThroughAppserviceLogin(t *testing.T) {
	var expectedToken string
	var logins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(payload any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		}
		switch r.URL.Path {
		case "/_matrix/client/v3/register":
			writeJSON(map[string]any{"user_id": "@butler:test"})
		case "/_matrix/client/v3/login":
			if got := r.Header.Get("Authorization"); got != "Bearer "+expectedToken {
				t.Errorf("appservice login Authorization = %q, want as_token", got)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode login: %v", err)
			}
			if body["type"] != "m.login.application_service" {
				t.Errorf("login type = %v", body["type"])
			}
			if body["device_id"] != "BUTLER" {
				t.Errorf("login device = %v", body["device_id"])
			}
			logins.Add(1)
			writeJSON(map[string]any{
				"user_id":      "@butler:test",
				"device_id":    "BUTLER",
				"access_token": "device-token",
			})
		case "/_matrix/client/v3/account/whoami":
			writeJSON(map[string]any{"user_id": "@butler:test", "device_id": "BUTLER"})
		case "/_matrix/client/v3/keys/query":
			writeJSON(map[string]any{"device_keys": map[string]any{}, "failures": map[string]any{}})
		case "/_matrix/client/v3/keys/upload":
			writeJSON(map[string]any{"one_time_key_counts": map[string]int{}})
		case "/_matrix/client/v3/joined_rooms":
			writeJSON(map[string]any{"joined_rooms": []string{}})
		case "/_matrix/client/v3/user/@butler:test/filter":
			writeJSON(map[string]any{"filter_id": "1"})
		case "/_matrix/client/v3/sync":
			writeJSON(map[string]any{
				"next_batch": "s1",
				"rooms": map[string]any{
					"join": map[string]any{}, "invite": map[string]any{}, "leave": map[string]any{},
				},
				"to_device":    map[string]any{"events": []any{}},
				"device_lists": map[string]any{"changed": []any{}, "left": []any{}},
				"presence":     map[string]any{"events": []any{}},
				"account_data": map[string]any{"events": []any{}},
			})
		default:
			writeJSON(map[string]any{})
		}
	}))
	defer server.Close()

	cfg := newAppserviceTestConfig(t, server.URL, true)
	t.Setenv("MATRIX_CRYPTO_PICKLE_KEY", "")
	// The test config already contains a pickle key; resolve the registration
	// token only after writing it so the handler can assert the as_token.
	bot, _ := newMatrixAppserviceBot(t, cfg)
	expectedToken = bot.Appservice().Registration().AppToken

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if logins.Load() > 0 && bot.CryptoReady() && bot.AppserviceStatus().Connected {
			if got := bot.DeviceID(); got != "BUTLER" {
				t.Fatalf("device ID = %q", got)
			}
			inbox, _ := bot.App().FindFirstRecordByFilter("bot_crypto_status", "id = {:id}", map[string]any{"id": "cryptostatus001"})
			if inbox == nil {
				t.Fatal("crypto status record missing")
			}
			if !inbox.GetBool("e2ee_enabled") {
				t.Fatal("crypto status not marked enabled")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("appservice E2EE did not initialise: logins=%d crypto=%v status=%+v auth_error=%q",
		logins.Load(), bot.CryptoReady(), bot.AppserviceStatus(), bot.AuthError())
}
