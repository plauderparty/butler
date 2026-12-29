// SPDX-License-Identifier: GPL-3.0-or-later

// Package testsupport builds isolated Matrix bots and seeds room state for
// framework tests. It is not used by the production process.
package testsupport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pbutil"

	_ "github.com/plauderparty/butler/migrations"
)

type Fixture struct {
	Bot *matrix.Bot
	App *tests.TestApp
	Cfg *config.Config
}

func NewBot(t *testing.T) *Fixture {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("test app: %v", err)
	}
	t.Cleanup(app.Cleanup)
	dir := t.TempDir()
	regPath := filepath.Join(dir, "registration.yaml")
	if _, err := appservice.WriteRegistration(appservice.GenerateOptions{
		Path: regPath, ID: "butler", BotUserID: "@butler:test", URL: "unix://" + filepath.Join(dir, "service.sock"),
	}); err != nil {
		t.Fatalf("registration: %v", err)
	}
	cfg := config.Defaults()
	cfg.Matrix.HomeserverURL = "http://127.0.0.1:1"
	cfg.Matrix.ServerName = "test"
	cfg.Matrix.AppserviceRegistration = regPath
	cfg.Matrix.AppserviceURL = "unix://" + filepath.Join(dir, "service.sock")
	cfg.Matrix.PickleKey = make([]byte, 32)
	cfg.Matrix.ProfileSyncMode = config.ProfileSyncOff
	cfg.Matrix.E2EE = false
	cfg.Matrix.RequireE2EE = false
	mdb, err := pbutil.Open(app.DataDir())
	if err != nil {
		t.Fatalf("db: %v", err)
	}
	t.Cleanup(func() { _ = mdb.Close() })
	bot, err := matrix.New(cfg, app, mdb, zerolog.Nop())
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
	return &Fixture{Bot: bot, App: app, Cfg: cfg}
}

func State(t *testing.T, bot *matrix.Bot, roomID id.RoomID, typ event.Type, stateKey string, content map[string]any) {
	t.Helper()
	StateFrom(t, bot, roomID, typ, stateKey, id.UserID("@seed:test"), content)
}

// StateFrom seeds a state event with an explicit sender. Matrix room
// creation uses the event sender as the room creator.
func StateFrom(t *testing.T, bot *matrix.Bot, roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any) {
	t.Helper()
	if typ.Class == 0 {
		typ.Class = event.StateEventType
	}
	key := stateKey
	evt := &event.Event{
		ID:        id.EventID("$seed-" + typ.Type + "-" + stateKey + "-" + string(roomID)),
		RoomID:    roomID,
		Sender:    sender,
		StateKey:  &key,
		Type:      typ,
		Timestamp: time.Now().UnixMilli(),
		Content:   event.Content{Raw: content},
	}
	if typ == event.StateCreate || typ == event.StatePowerLevels || typ == event.StateJoinRules {
		evt.ID = id.EventID("$seed-" + typ.Type + "-" + string(roomID))
	}
	raw, _ := json.Marshal(content)
	evt.Content.VeryRaw = raw
	_ = evt.Content.ParseRaw(typ)
	bot.RecordEvent(t.Context(), evt)
}

func Room(t *testing.T, bot *matrix.Bot, roomID id.RoomID, name string, kind string, joinRule event.JoinRule, creator id.UserID, users map[id.UserID]int) {
	t.Helper()
	ct := map[string]any{"room_version": "10"}
	if kind == "space" {
		ct["type"] = "m.space"
	}
	StateFrom(t, bot, roomID, event.StateCreate, "", creator, ct)
	State(t, bot, roomID, event.StateRoomName, "", map[string]any{"name": name})
	State(t, bot, roomID, event.StateJoinRules, "", map[string]any{"join_rule": string(joinRule)})
	plUsers := map[string]any{}
	for u, level := range users {
		plUsers[string(u)] = level
	}
	State(t, bot, roomID, event.StatePowerLevels, "", map[string]any{
		"users": plUsers, "users_default": 0, "events_default": 0,
		"state_default": 50, "ban": 50, "kick": 50, "invite": 50,
	})
	State(t, bot, roomID, event.StateMember, string(bot.UserID()), map[string]any{"membership": "join"})
	for u := range users {
		State(t, bot, roomID, event.StateMember, string(u), map[string]any{"membership": "join"})
	}
}

func Member(t *testing.T, bot *matrix.Bot, roomID id.RoomID, userID id.UserID, membership string) {
	t.Helper()
	State(t, bot, roomID, event.StateMember, string(userID), map[string]any{"membership": membership})
}

func Child(t *testing.T, bot *matrix.Bot, parent, child id.RoomID, reciprocal bool) {
	t.Helper()
	State(t, bot, parent, event.StateSpaceChild, string(child), map[string]any{"via": []string{"test"}})
	if reciprocal {
		State(t, bot, child, event.StateSpaceParent, string(parent), map[string]any{"via": []string{"test"}})
	}
}

// AttachFakeClient installs a Matrix client pointed at a fake homeserver.
func AttachFakeClient(t *testing.T, bot *matrix.Bot, homeserverURL string) {
	t.Helper()
	cli, err := mautrix.NewClient(homeserverURL, "@butler:test", "token")
	if err != nil {
		t.Fatal(err)
	}
	bot.AttachClientForTest(cli)
}

// FakeStateEvent describes one state event served by GET /rooms/{id}/state.
type FakeStateEvent struct {
	Type     string
	StateKey string
	Sender   id.UserID
	Content  map[string]any
}

// FakeHomeserver is a minimal Matrix client-server admin/rooms stub for
// feature tests. It records joins, invitations, forced joins and leaves.
type FakeHomeserver struct {
	Server          *httptest.Server
	ForceAvailable  bool
	AdminJoinStatus int

	mu              sync.Mutex
	joins           map[id.RoomID]int
	leaves          map[id.RoomID]int
	invites         map[id.RoomID]int
	aliases         map[id.RoomAlias]id.RoomID
	state           map[id.RoomID][]FakeStateEvent
	adminJoinStatus map[id.RoomID]int
	adminJoins      int
}

func NewFakeHomeserver(t *testing.T) *FakeHomeserver {
	t.Helper()
	f := &FakeHomeserver{
		joins: map[id.RoomID]int{}, leaves: map[id.RoomID]int{}, invites: map[id.RoomID]int{},
		aliases: map[id.RoomAlias]id.RoomID{}, state: map[id.RoomID][]FakeStateEvent{},
		adminJoinStatus: map[id.RoomID]int{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/_matrix/client/v3/directory/room/"):
			alias := id.RoomAlias(strings.TrimPrefix(path, "/_matrix/client/v3/directory/room/"))
			f.mu.Lock()
			room, ok := f.aliases[alias]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"Room alias not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room, "servers": []string{"test"}})
		case strings.Contains(path, "/_synapse/admin/v2/users"):
			if !f.ForceAvailable {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errcode":"M_UNRECOGNIZED","error":"not supported"}`))
				return
			}
			_, _ = w.Write([]byte(`{"users":[]}`))
		case strings.Contains(path, "/_synapse/admin/v1/join/"):
			room := roomFromPath(path, "/_synapse/admin/v1/join/")
			f.mu.Lock()
			f.adminJoins++
			status := f.adminJoinStatus[room]
			if status == 0 {
				status = f.AdminJoinStatus
			}
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"errcode":"M_UNRECOGNIZED","error":"forced join unavailable"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case strings.Contains(path, "/join/"):
			room := roomFromPath(path, "/join/")
			f.mu.Lock()
			f.joins[room]++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room})
		case strings.HasSuffix(path, "/leave"):
			room := roomBeforeLast(path)
			f.mu.Lock()
			f.leaves[room]++
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(path, "/invite"):
			room := roomBeforeLast(path)
			f.mu.Lock()
			f.invites[room]++
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(path, "/state"):
			room := roomBetween(path, "/rooms/", "/state")
			f.mu.Lock()
			events := append([]FakeStateEvent(nil), f.state[room]...)
			f.mu.Unlock()
			out := make([]map[string]any, 0, len(events))
			for i, evt := range events {
				sender := evt.Sender
				if sender == "" {
					sender = "@seed:test"
				}
				out = append(out, map[string]any{
					"event_id":         "$fake-" + string(room) + "-" + strconv.Itoa(i),
					"type":             evt.Type,
					"state_key":        evt.StateKey,
					"sender":           sender,
					"origin_server_ts": time.Now().UnixMilli(),
					"content":          evt.Content,
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func (f *FakeHomeserver) Joins(room id.RoomID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joins[room]
}
func (f *FakeHomeserver) Leaves(room id.RoomID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leaves[room]
}
func (f *FakeHomeserver) Invites(room id.RoomID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.invites[room]
}
func (f *FakeHomeserver) AdminJoins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.adminJoins
}

func (f *FakeHomeserver) SetAdminJoinStatus(status int) {
	f.mu.Lock()
	f.AdminJoinStatus = status
	f.mu.Unlock()
}

func (f *FakeHomeserver) SetAdminJoinStatusFor(room id.RoomID, status int) {
	f.mu.Lock()
	f.adminJoinStatus[room] = status
	f.mu.Unlock()
}

func (f *FakeHomeserver) SetAlias(alias id.RoomAlias, room id.RoomID) {
	f.mu.Lock()
	f.aliases[alias] = room
	f.mu.Unlock()
}

// SetRoomState configures the state returned after joining a room.
func (f *FakeHomeserver) SetRoomState(room id.RoomID, events ...FakeStateEvent) {
	f.mu.Lock()
	f.state[room] = append([]FakeStateEvent(nil), events...)
	f.mu.Unlock()
}

func roomBetween(path, prefix, suffix string) id.RoomID {
	start := strings.Index(path, prefix)
	if start < 0 {
		return ""
	}
	rest := path[start+len(prefix):]
	end := strings.LastIndex(rest, suffix)
	if end < 0 {
		return ""
	}
	return id.RoomID(rest[:end])
}

func roomFromPath(path, marker string) id.RoomID {
	idx := strings.Index(path, marker)
	if idx < 0 {
		return ""
	}
	rest := path[idx+len(marker):]
	if slash := strings.Index(rest, "/"); slash >= 0 {
		rest = rest[:slash]
	}
	return id.RoomID(rest)
}

func roomBeforeLast(path string) id.RoomID {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	// /rooms/{room}/leave or /rooms/{room}/invite.
	return id.RoomID(parts[len(parts)-2])
}
