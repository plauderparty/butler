// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrixauth"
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

// fakeSyncServer models the subset of the client-server API used by the sync
// path. The first response carries full state plus an old message that must be
// ignored; the second carries a new message.
func fakeSyncServer(t *testing.T) *httptest.Server {
	t.Helper()
	user := "@butler:test"
	room := "!room:test"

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
			writeJSON(map[string]any{"user_id": user, "device_id": "BUTLER"})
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
			writeJSON(map[string]any{
				"next_batch": next,
				"rooms": map[string]any{
					"join": map[string]any{room: map[string]any{
						"state":     map[string]any{"events": state},
						"timeline":  map[string]any{"events": timeline, "limited": false, "prev_batch": ""},
						"ephemeral": map[string]any{"events": []any{}},
					}},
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

func TestSyncMirrorsStateAndSkipsInitialHistory(t *testing.T) {
	server := fakeSyncServer(t)
	defer server.Close()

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

	cfg := config.Defaults()
	cfg.Matrix.HomeserverURL = server.URL
	cfg.Matrix.UserID = "@butler:test"
	cfg.Matrix.PickleKey = make([]byte, 32)
	cfg.Matrix.ProfileSyncMode = config.ProfileSyncOff
	cfg.Matrix.E2EE = false
	cfg.Matrix.RequireE2EE = false
	cfg.Matrix.SpaceMaxDepth = 4
	cfg.Matrix.JoinRatePerSecond = 10
	cfg.Matrix.SyncTimeout = 5 * time.Second
	store, err := matrixauth.NewPocketBaseStore(app, cfg.Matrix.PickleKey)
	if err != nil {
		t.Fatalf("auth store: %v", err)
	}
	if _, err := store.SaveLogin(context.Background(), matrixauth.Credential{
		Homeserver:  cfg.Matrix.HomeserverURL,
		UserID:      cfg.Matrix.UserID,
		DeviceID:    cfg.Matrix.DeviceID,
		Method:      matrixauth.MethodPassword,
		AccessToken: "token",
	}); err != nil {
		t.Fatalf("seed login: %v", err)
	}
	bot, err := New(cfg, app, mdb, zerolog.Nop())
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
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

	rec, err := app.FindFirstRecordByFilter(pb.CollectionRooms, "room_id = {:id}", map[string]any{"id": "!room:test"})
	if err != nil {
		t.Fatalf("room mirror: %v", err)
	}
	if rec.GetString(pb.FieldMembership) != string(event.MembershipJoin) {
		t.Errorf("mirrored membership = %q", rec.GetString(pb.FieldMembership))
	}
}

func TestBotStartsSignedOutAndAdoptsNewLogin(t *testing.T) {
	server := fakeSyncServer(t)
	defer server.Close()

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

	cfg := config.Defaults()
	cfg.Matrix.HomeserverURL = server.URL
	cfg.Matrix.UserID = "@butler:test"
	cfg.Matrix.PickleKey = make([]byte, 32)
	cfg.Matrix.ProfileSyncMode = config.ProfileSyncOff
	cfg.Matrix.E2EE = false
	cfg.Matrix.RequireE2EE = false
	cfg.Matrix.SyncTimeout = 5 * time.Second

	bot, err := New(cfg, app, mdb, zerolog.Nop())
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
	sink := &recordingSink{ch: make(chan *event.Event, 4)}
	bot.SetSink(sink)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()

	if bot.Client() != nil {
		t.Fatal("signed-out bot should not have a Matrix client")
	}
	store, err := matrixauth.NewPocketBaseStore(app, cfg.Matrix.PickleKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveLogin(ctx, matrixauth.Credential{
		Homeserver:  cfg.Matrix.HomeserverURL,
		UserID:      cfg.Matrix.UserID,
		DeviceID:    cfg.Matrix.DeviceID,
		Method:      matrixauth.MethodPassword,
		AccessToken: "token",
	}); err != nil {
		t.Fatalf("save login: %v", err)
	}

	select {
	case evt := <-sink.ch:
		if evt.ID != "$new" {
			t.Fatalf("delivered %s, want $new", evt.ID)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("bot did not adopt login and sync")
	}
}

func TestSyncRefreshRetriesRejectedToken(t *testing.T) {
	var refreshCount int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(payload any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		}
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/_matrix/client/v3/account/whoami":
			writeJSON(map[string]any{"user_id": "@butler:test", "device_id": "BUTLER"})
		case "/_matrix/client/v3/refresh":
			mu.Lock()
			refreshCount++
			mu.Unlock()
			writeJSON(map[string]any{
				"access_token": "access-new", "refresh_token": "refresh-2", "expires_in_ms": 3600000,
			})
		case "/_matrix/client/v3/sync":
			if auth == "Bearer access-old" {
				w.WriteHeader(http.StatusUnauthorized)
				writeJSON(map[string]any{"errcode": "M_UNKNOWN_TOKEN", "error": "expired"})
				return
			}
			if auth != "Bearer access-new" {
				w.WriteHeader(http.StatusUnauthorized)
				writeJSON(map[string]any{"errcode": "M_UNKNOWN_TOKEN", "error": "wrong token"})
				return
			}
			writeJSON(map[string]any{
				"next_batch": "s1", "rooms": map[string]any{"join": map[string]any{}},
				"to_device": map[string]any{"events": []any{}}, "device_lists": map[string]any{"changed": []any{}, "left": []any{}},
				"presence": map[string]any{"events": []any{}}, "account_data": map[string]any{"events": []any{}},
			})
		default:
			writeJSON(map[string]any{})
		}
	}))
	defer server.Close()

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	mdb, err := pbutil.Open(app.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mdb.Close() })
	cfg := config.Defaults()
	cfg.Matrix.HomeserverURL = server.URL
	cfg.Matrix.UserID = "@butler:test"
	cfg.Matrix.PickleKey = make([]byte, 32)
	cfg.Matrix.ProfileSyncMode = config.ProfileSyncOff
	cfg.Matrix.E2EE = false
	cfg.Matrix.RequireE2EE = false
	cfg.Matrix.SyncTimeout = 5 * time.Second
	store, err := matrixauth.NewPocketBaseStore(app, cfg.Matrix.PickleKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveLogin(context.Background(), matrixauth.Credential{
		Homeserver: cfg.Matrix.HomeserverURL, UserID: cfg.Matrix.UserID, DeviceID: cfg.Matrix.DeviceID,
		Method: matrixauth.MethodPassword, AccessToken: "access-old", RefreshToken: "refresh-1",
		RefreshKind: matrixauth.RefreshMatrix, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	bot, err := New(cfg, app, mdb, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	bot.SetSink(&recordingSink{ch: make(chan *event.Event, 1)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bot.Stop()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := store.Load(context.Background())
		mu.Lock()
		n := refreshCount
		mu.Unlock()
		if rec.Credential.RefreshToken == "refresh-2" && n > 0 && !bot.LastSync().IsZero() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("sync did not refresh and retry the rejected token")
}
