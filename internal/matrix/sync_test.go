// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/pbutil"

	_ "github.com/plauderparty/butler/migrations"
)

type recordingSink struct {
	mu     sync.Mutex
	events []*event.Event
	ch     chan *event.Event
}

func (s *recordingSink) HandleMatrixEvent(_ context.Context, evt *event.Event) {
	s.mu.Lock()
	s.events = append(s.events, evt)
	s.mu.Unlock()
	select {
	case s.ch <- evt:
	default:
	}
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

// fakeSyncServer models the subset of the client-server API used by the
// appservice bot sync path. The first response carries full state plus an old
// message that must be ignored; the second carries a new message.
func fakeSyncServer(t *testing.T) *httptest.Server {
	t.Helper()
	user := "@butler:test"
	room := "!room:test"
	stickyTS := time.Now().UnixMilli()

	state := []map[string]any{
		{"type": "m.room.create", "state_key": "", "sender": "@alice:test", "event_id": "$create", "origin_server_ts": 1,
			"content": map[string]any{"creator": "@alice:test"}},
		{"type": "m.room.member", "state_key": user, "sender": user, "event_id": "$botjoin", "origin_server_ts": 2,
			"content": map[string]any{"membership": "join"}},
		{"type": "m.room.member", "state_key": "@alice:test", "sender": "@alice:test", "event_id": "$alicejoin", "origin_server_ts": 3,
			"content": map[string]any{"membership": "join", "displayname": "Alice"}},
		{"type": "m.room.power_levels", "state_key": "", "sender": "@alice:test", "event_id": "$pl", "origin_server_ts": 4,
			"content": map[string]any{"users": map[string]any{user: 100, "@alice:test": 0}, "users_default": 0}},
		{"type": "m.room.name", "state_key": "", "sender": "@alice:test", "event_id": "$name", "origin_server_ts": 5,
			"content": map[string]any{"name": "Test Room"}},
		{"type": "m.rtc.slot", "state_key": "m.call#room", "sender": "@alice:test", "event_id": "$callslot", "origin_server_ts": 6,
			"content": map[string]any{"status": "open", "application": map[string]any{"type": "m.call"}}},
	}

	message := func(id, body string, ts int64) map[string]any {
		return map[string]any{
			"type": "m.room.message", "sender": "@alice:test", "event_id": id, "origin_server_ts": ts,
			"content": map[string]any{"msgtype": "m.text", "body": body},
		}
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(payload any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		}
		path := r.URL.Path
		switch path {
		case "/_matrix/client/v3/account/whoami":
			writeJSON(map[string]any{"user_id": user, "device_id": string(testBotDeviceID)})
		case "/_matrix/client/v3/joined_rooms":
			writeJSON(map[string]any{"joined_rooms": []string{room}})
		case "/_matrix/client/v3/user/" + user + "/filter":
			writeJSON(map[string]any{"filter_id": "1"})
		case "/_matrix/client/v3/sync":
			since := r.URL.Query().Get("since")
			timeline := []map[string]any{}
			next := "s1"
			switch since {
			case "":
				timeline = []map[string]any{message("$old", "!ping", 6)}
			case "s1":
				timeline = []map[string]any{message("$new", "!ping", 7)}
				next = "s2"
			default:
				next = since
			}
			time.Sleep(20 * time.Millisecond)
			joined := map[string]any{
				"state":     map[string]any{"events": state},
				"timeline":  map[string]any{"events": timeline, "limited": false, "prev_batch": ""},
				"ephemeral": map[string]any{"events": []any{}},
			}
			if since == "" {
				joined["sticky"] = map[string]any{"events": []map[string]any{{
					"type": "m.rtc.member", "sender": "@alice:test", "event_id": "$rtc", "origin_server_ts": stickyTS,
					"sticky": map[string]any{"duration_ms": 600000},
					"content": map[string]any{
						"slot_id": "m.call#room", "sticky_key": "alice-1",
						"application": map[string]any{"type": "m.call"},
						"member":      map[string]any{"id": "alice-1", "membership": "join"},
					},
				}}}
			}
			writeJSON(map[string]any{
				"next_batch": next,
				"rooms": map[string]any{
					"join":   map[string]any{room: joined},
					"invite": map[string]any{},
					"leave":  map[string]any{},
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
}

func newAppserviceTestConfig(t *testing.T, homeserverURL string, e2ee bool) *config.Config {
	t.Helper()
	return newAppserviceTestConfigMode(t, homeserverURL, e2ee, config.EventModeSync)
}

func newAppserviceTestConfigMode(t *testing.T, homeserverURL string, e2ee bool, eventMode string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "appservice.sock")
	listen := "unix://" + sock
	regPath := filepath.Join(dir, "registration.yaml")
	if _, err := appservice.WriteRegistration(appservice.GenerateOptions{
		Path:         regPath,
		ID:           "butler",
		BotUserID:    "@butler:test",
		URL:          listen,
		Transactions: eventMode == config.EventModeTransactions,
	}); err != nil {
		t.Fatalf("write registration: %v", err)
	}
	cfg := config.Defaults()
	cfg.Matrix.HomeserverURL = homeserverURL
	cfg.Matrix.ServerName = "test"
	cfg.Matrix.BotLocalpart = "butler"
	cfg.Matrix.AppserviceID = "butler"
	cfg.Matrix.AppserviceRegistration = regPath
	cfg.Matrix.AppserviceURL = listen
	cfg.Matrix.AppserviceSocketMode = 0o600
	cfg.Matrix.AppserviceEventMode = eventMode
	cfg.Matrix.PickleKey = make([]byte, 32)
	cfg.Matrix.ProfileSyncMode = config.ProfileSyncOff
	cfg.Matrix.E2EE = e2ee
	cfg.Matrix.RequireE2EE = e2ee
	cfg.Matrix.SpaceMaxDepth = 4
	cfg.Matrix.JoinRatePerSecond = 10
	cfg.Matrix.SyncTimeout = 5 * time.Second
	return cfg
}

func newMatrixAppserviceBot(t *testing.T, cfg *config.Config) (*Bot, *tests.TestApp) {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("test app: %v", err)
	}
	t.Cleanup(app.Cleanup)
	mdb, err := pbutil.Open(app.DataDir())
	if err != nil {
		t.Fatalf("mautrix db: %v", err)
	}
	t.Cleanup(func() { _ = mdb.Close() })
	bot, err := New(cfg, app, mdb, zerolog.Nop())
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
	return bot, app
}

func TestSyncMirrorsStateAndSkipsInitialHistory(t *testing.T) {
	server := fakeSyncServer(t)
	defer server.Close()

	cfg := newAppserviceTestConfig(t, server.URL, false)
	bot, app := newMatrixAppserviceBot(t, cfg)
	sink := &recordingSink{ch: make(chan *event.Event, 4)}
	bot.SetSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()

	select {
	case evt := <-sink.ch:
		if evt.ID != "$new" {
			t.Fatalf("delivered %s, want $new (initial history must be skipped)", evt.ID)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("no event delivered, got %d", sink.count())
	}

	info, ok := bot.RoomInfo("!room:test")
	if !ok {
		t.Fatal("room missing from cache")
	}
	if info.Membership != event.MembershipJoin {
		t.Errorf("membership = %q", info.Membership)
	}
	if info.Name != "Test Room" {
		t.Errorf("name = %q", info.Name)
	}
	if got := info.ActorPowerLevel(id.UserID("@butler:test")); got != 100 {
		t.Errorf("bot power level = %d", got)
	}
	if active := bot.ActiveCallMembers("!room:test", time.Now()); len(active) != 1 {
		t.Fatalf("stable sync sticky participants = %+v", active)
	}

	rec, err := app.FindFirstRecordByFilter(pb.CollectionRooms, "room_id = {:id}", map[string]any{"id": "!room:test"})
	if err != nil {
		t.Fatalf("room mirror: %v", err)
	}
	if rec.GetString(pb.FieldMembership) != string(event.MembershipJoin) {
		t.Errorf("mirrored membership = %q", rec.GetString(pb.FieldMembership))
	}
	if st := bot.AppserviceStatus(); !st.RegistrationLoaded || !st.ListenerReady || !st.Connected {
		t.Errorf("appservice status = %+v", st)
	}
}

func TestAppserviceTransactionEndpointAuthenticatesAndAcks(t *testing.T) {
	server := fakeSyncServer(t)
	defer server.Close()
	cfg := newAppserviceTestConfig(t, server.URL, false)
	bot, _ := newMatrixAppserviceBot(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()

	reg, err := appservice.LoadRegistration(cfg.Matrix.AppserviceRegistration, "test")
	if err != nil {
		t.Fatal(err)
	}
	socketPath := strings.TrimPrefix(cfg.Matrix.AppserviceURL, "unix://")
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}
	do := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, "http://appservice"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}

	if code, _ := do(http.MethodPut, "/_matrix/app/v1/transactions/txn1", "wrong", `{"events":[]}`); code != http.StatusUnauthorized {
		t.Fatalf("wrong hs_token status = %d, want 401", code)
	}
	if code, body := do(http.MethodPut, "/_matrix/app/v1/transactions/txn1", reg.ServerToken, `{"events":[]}`); code != http.StatusOK {
		t.Fatalf("transaction status = %d body=%s, want 200", code, body)
	}
	if code, _ := do(http.MethodPut, "/_matrix/app/v1/transactions/txn1", reg.ServerToken, `{"events":[]}`); code != http.StatusOK {
		t.Fatalf("duplicate transaction status = %d, want 200", code)
	}
	if code, _ := do(http.MethodGet, "/_matrix/app/v1/users/"+urlPathEscape("@butler:test"), reg.ServerToken, ""); code != http.StatusOK {
		t.Fatalf("bot user query status = %d, want 200", code)
	}
	if code, _ := do(http.MethodGet, "/_matrix/app/v1/users/"+urlPathEscape("@alice:test"), reg.ServerToken, ""); code != http.StatusNotFound {
		t.Fatalf("other user query status = %d, want 404", code)
	}
	if code, _ := do(http.MethodPost, "/_matrix/app/v1/ping", reg.ServerToken, `{"txn_id":"ping1"}`); code != http.StatusOK {
		t.Fatalf("ping status = %d, want 200", code)
	}
}

func urlPathEscape(value string) string {
	return strings.ReplaceAll(value, ":", "%3A")
}
