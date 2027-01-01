// SPDX-License-Identifier: GPL-3.0-or-later

// Package testsupport builds isolated Matrix bots and seeds room state for
// framework tests. It is not used by the production process.
package testsupport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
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
	bot, err := matrix.New(cfg, app, zerolog.Nop())
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
	bot.SetReadyForTest(true)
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
	bot.SeedTestEvent(roomID, typ, stateKey, sender, content)
}

func Room(t *testing.T, bot *matrix.Bot, roomID id.RoomID, name string, kind string, joinRule event.JoinRule, creator id.UserID, users map[id.UserID]int) {
	t.Helper()
	ct := map[string]any{"room_version": "10"}
	switch kind {
	case "space":
		ct["type"] = "m.space"
	case "call", "org.matrix.msc3417.call":
		ct["type"] = "org.matrix.msc3417.call"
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
	bot.MarkRoomStateCompleteForTest(roomID)
}

// JoinRule replaces a room's m.room.join_rules state, including optional
// m.room.membership allow entries.
func JoinRule(t *testing.T, bot *matrix.Bot, roomID id.RoomID, rule event.JoinRule, allowed ...id.RoomID) {
	t.Helper()
	content := map[string]any{"join_rule": string(rule)}
	if len(allowed) > 0 {
		entries := make([]map[string]any, 0, len(allowed))
		for _, room := range allowed {
			entries = append(entries, map[string]any{"type": string(event.JoinRuleAllowRoomMembership), "room_id": string(room)})
		}
		content["allow"] = entries
	}
	State(t, bot, roomID, event.StateJoinRules, "", content)
}

func Member(t *testing.T, bot *matrix.Bot, roomID id.RoomID, userID id.UserID, membership string) {
	t.Helper()
	State(t, bot, roomID, event.StateMember, string(userID), map[string]any{"membership": membership})
	bot.MarkRoomStateCompleteForTest(roomID)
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
	if hs := lookupFakeHomeserver(homeserverURL); hs != nil {
		bot.SetTestEventSeeder(func(roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any) {
			hs.seedStateEvent(roomID, typ, stateKey, sender, content)
		})
		seedFakeFromBot(bot, hs)
	}
}

func seedFakeFromBot(bot *matrix.Bot, hs *FakeHomeserver) {
	for _, roomID := range bot.RoomIDs() {
		info, ok := bot.RoomInfo(roomID)
		if !ok {
			continue
		}
		creator := info.Creator
		if creator == "" {
			creator = "@seed:test"
		}
		createContent := map[string]any{"creator": string(creator), "room_version": "10"}
		if info.IsSpace() {
			createContent["type"] = event.RoomTypeSpace
		}
		hs.seedStateEvent(roomID, event.StateCreate, "", creator, createContent)
		if info.Name != "" {
			hs.seedStateEvent(roomID, event.StateRoomName, "", creator, map[string]any{"name": info.Name})
		}
		if info.Topic != "" {
			hs.seedStateEvent(roomID, event.StateTopic, "", creator, map[string]any{"topic": info.Topic})
		}
		hs.seedStateEvent(roomID, event.StateJoinRules, "", creator, map[string]any{"join_rule": string(info.JoinRules.Rule)})
		users := make(map[string]any)
		if info.PowerLevels != nil {
			for userID, level := range info.PowerLevels.Users {
				users[string(userID)] = level
			}
			hs.seedStateEvent(roomID, event.StatePowerLevels, "", creator, map[string]any{
				"users": users, "users_default": info.PowerLevels.UsersDefault,
				"events_default": info.PowerLevels.EventsDefault, "state_default": 50,
				"ban": 50, "kick": 50, "invite": 50, "redact": 50,
			})
		}
		if info.Encrypted {
			hs.seedStateEvent(roomID, event.StateEncryption, "", creator, map[string]any{"algorithm": "m.megolm.v1.aes-sha2"})
		}
		for childID, ref := range info.SpaceChildren {
			hs.seedStateEvent(roomID, event.StateSpaceChild, string(childID), bot.UserID(), map[string]any{"via": ref.Via, "order": ref.Order})
		}
		for parentID, ref := range info.SpaceParents {
			hs.seedStateEvent(roomID, event.StateSpaceParent, string(parentID), bot.UserID(), map[string]any{"via": ref.Via, "canonical": ref.Canonical})
		}
		for userID, state := range bot.Members(roomID) {
			hs.seedStateEvent(roomID, event.StateMember, string(userID), userID, map[string]any{
				"membership": string(state.Membership), "displayname": state.DisplayName,
			})
		}
	}
}

// FakeStateEvent describes one state event served by GET /rooms/{id}/state.
type FakeStateEvent struct {
	Type     string
	StateKey string
	Sender   id.UserID
	Content  map[string]any
}

// FakeHierarchyRoom describes one child room returned by /hierarchy.
type FakeHierarchyRoom struct {
	RoomID           id.RoomID
	Name             string
	Topic            string
	CanonicalAlias   id.RoomAlias
	JoinRule         event.JoinRule
	AllowedRoomIDs   []id.RoomID
	RoomType         string
	NumJoinedMembers int
	Order            string
}

// AdminJoinCall records one forced-join admin API request.
type AdminJoinCall struct {
	RoomID     id.RoomID
	UserID     id.UserID
	ServerName []string
}

// AdminRoomAdminCall records one make_room_admin admin API request.
type AdminRoomAdminCall struct {
	RoomID id.RoomID
	UserID id.UserID
}

// StatePutCall records one client state event sent by Butler.
type StatePutCall struct {
	RoomID   id.RoomID
	Type     string
	StateKey string
	Content  map[string]any
}

type adminJoinResult struct {
	status  int
	errcode string
	message string
}

// FakeHomeserver is a minimal Matrix client-server admin/rooms stub for
// feature tests. It records joins, invitations, forced joins and leaves.
type FakeBanCall struct {
	RoomID id.RoomID
	UserID id.UserID
	Reason string
}

type FakeRedactionCall struct {
	RoomID  id.RoomID
	EventID id.EventID
	Reason  string
}

type FakeSentCall struct {
	RoomID  id.RoomID
	Type    string
	Content map[string]any
}

// FakeTimelineEvent is one message returned by /rooms/{id}/messages.
type FakeTimelineEvent struct {
	ID        id.EventID
	RoomID    id.RoomID
	Sender    id.UserID
	Type      string
	Timestamp time.Time
	Content   map[string]any
	Redacted  bool
}

var (
	fakeHomeserversMu sync.RWMutex
	fakeHomeservers   = map[string]*FakeHomeserver{}
)

func lookupFakeHomeserver(url string) *FakeHomeserver {
	fakeHomeserversMu.RLock()
	defer fakeHomeserversMu.RUnlock()
	return fakeHomeservers[url]
}

type FakeHomeserver struct {
	Server         *httptest.Server
	ForceAvailable bool

	mu                         sync.Mutex
	bans                       map[id.RoomID][]FakeBanCall
	unbans                     map[id.RoomID][]id.UserID
	redactions                 map[id.RoomID][]FakeRedactionCall
	sent                       []FakeSentCall
	messages                   map[id.RoomID][]FakeTimelineEvent
	memberReasons              map[id.RoomID]map[id.UserID]string
	joins                      map[id.RoomID]int
	leaves                     map[id.RoomID]int
	invites                    map[id.RoomID]int
	inviteResults              map[id.RoomID]adminJoinResult
	kicks                      map[id.RoomID][]id.UserID
	createdRooms               []id.RoomID
	createdCounter             int
	aliases                    map[id.RoomAlias]id.RoomID
	state                      map[id.RoomID][]FakeStateEvent
	stateStatus                map[id.RoomID]int
	hierarchy                  map[id.RoomID][]FakeHierarchyRoom
	members                    map[id.RoomID]map[id.UserID]event.Membership
	probeStatus                int
	adminJoinResults           map[id.RoomID]adminJoinResult
	adminJoinCalls             []AdminJoinCall
	adminJoinAffectsMembership bool
	joinResults                map[id.RoomID]adminJoinResult
	adminRoomResults           map[id.RoomID]adminJoinResult
	adminRoomCalls             []id.RoomID
	adminRoomAdminResults      map[id.RoomID]adminJoinResult
	adminRoomAdminCalls        []AdminRoomAdminCall
	statePuts                  []StatePutCall
	statePutResults            map[id.RoomID]adminJoinResult
}

func NewFakeHomeserver(t *testing.T) *FakeHomeserver {
	t.Helper()
	f := &FakeHomeserver{
		bans: map[id.RoomID][]FakeBanCall{}, unbans: map[id.RoomID][]id.UserID{}, redactions: map[id.RoomID][]FakeRedactionCall{},
		messages: map[id.RoomID][]FakeTimelineEvent{}, memberReasons: map[id.RoomID]map[id.UserID]string{},
		joins: map[id.RoomID]int{}, leaves: map[id.RoomID]int{}, invites: map[id.RoomID]int{},
		inviteResults: map[id.RoomID]adminJoinResult{},
		kicks:         map[id.RoomID][]id.UserID{},
		aliases:       map[id.RoomAlias]id.RoomID{}, state: map[id.RoomID][]FakeStateEvent{},
		stateStatus: map[id.RoomID]int{}, hierarchy: map[id.RoomID][]FakeHierarchyRoom{},
		members:                    map[id.RoomID]map[id.UserID]event.Membership{},
		adminJoinResults:           map[id.RoomID]adminJoinResult{},
		adminJoinAffectsMembership: true,
		joinResults:                map[id.RoomID]adminJoinResult{},
		adminRoomResults:           map[id.RoomID]adminJoinResult{},
		adminRoomAdminResults:      map[id.RoomID]adminJoinResult{},
		statePutResults:            map[id.RoomID]adminJoinResult{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/createRoom"):
			var req struct {
				Name            string           `json:"name"`
				Topic           string           `json:"topic"`
				CreationContent map[string]any   `json:"creation_content"`
				Invite          []id.UserID      `json:"invite"`
				InitialState    []map[string]any `json:"initial_state"`
				PowerOverride   map[string]any   `json:"power_level_content_override"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			// Match current Matrix room versions: the creator has implicit
			// power and must not appear in m.room.power_levels.users.
			if req.PowerOverride != nil {
				if users, _ := req.PowerOverride["users"].(map[string]any); users != nil {
					if _, exists := users["@butler:test"]; exists {
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(map[string]string{
							"errcode": "M_INVALID_PARAM",
							"error":   "creator user IDs are not allowed in the `users` field",
						})
						return
					}
				}
			}
			f.mu.Lock()
			f.createdCounter++
			room := id.RoomID(fmt.Sprintf("!created-%d:test", f.createdCounter))
			f.createdRooms = append(f.createdRooms, room)
			state := make([]FakeStateEvent, 0, 4+len(req.InitialState))
			createContent := map[string]any{"room_version": "10"}
			for k, v := range req.CreationContent {
				createContent[k] = v
			}
			state = append(state, FakeStateEvent{
				Type: event.StateCreate.Type, StateKey: "", Sender: "@butler:test", Content: createContent,
			})
			if req.Name != "" {
				state = append(state, FakeStateEvent{
					Type: event.StateRoomName.Type, StateKey: "", Sender: "@butler:test", Content: map[string]any{"name": req.Name},
				})
			}
			if req.Topic != "" {
				state = append(state, FakeStateEvent{
					Type: event.StateTopic.Type, StateKey: "", Sender: "@butler:test", Content: map[string]any{"topic": req.Topic},
				})
			}
			if req.PowerOverride != nil {
				state = append(state, FakeStateEvent{
					Type: event.StatePowerLevels.Type, StateKey: "", Sender: "@butler:test", Content: req.PowerOverride,
				})
			}
			for _, item := range req.InitialState {
				typ, _ := item["type"].(string)
				key, _ := item["state_key"].(string)
				content, _ := item["content"].(map[string]any)
				if typ == "" {
					continue
				}
				state = append(state, FakeStateEvent{Type: typ, StateKey: key, Sender: "@butler:test", Content: content})
			}
			hasJoinRules := false
			for _, evt := range state {
				if evt.Type == event.StateJoinRules.Type && evt.StateKey == "" {
					hasJoinRules = true
					break
				}
			}
			if !hasJoinRules {
				state = append(state, FakeStateEvent{
					Type: event.StateJoinRules.Type, StateKey: "", Sender: "@butler:test",
					Content: map[string]any{"join_rule": string(event.JoinRuleInvite)},
				})
			}
			f.state[room] = state
			f.putMemberLocked(room, "@butler:test", event.MembershipJoin)
			for _, userID := range req.Invite {
				if userID != "" {
					f.putMemberLocked(room, userID, event.MembershipInvite)
				}
			}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room})
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/kick"):
			room := roomBeforeLast(path)
			var body struct {
				UserID id.UserID `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.kicks[room] = append(f.kicks[room], body.UserID)
			if body.UserID != "" {
				f.putMemberLocked(room, body.UserID, event.MembershipLeave)
			}
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/ban"):
			room := roomBeforeLast(path)
			var body struct {
				UserID id.UserID `json:"user_id"`
				Reason string    `json:"reason"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			if body.UserID != "" {
				f.bans[room] = append(f.bans[room], FakeBanCall{RoomID: room, UserID: body.UserID, Reason: body.Reason})
				f.putMemberLocked(room, body.UserID, event.MembershipBan)
				if f.memberReasons[room] == nil {
					f.memberReasons[room] = make(map[id.UserID]string)
				}
				f.memberReasons[room][body.UserID] = body.Reason
			}
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/unban"):
			room := roomBeforeLast(path)
			var body struct {
				UserID id.UserID `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			if body.UserID != "" {
				f.unbans[room] = append(f.unbans[room], body.UserID)
				f.putMemberLocked(room, body.UserID, event.MembershipLeave)
			}
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPut && strings.Contains(path, "/redact/"):
			room := roomBetween(path, "/rooms/", "/redact/")
			rest := path[strings.Index(path, "/redact/")+len("/redact/"):]
			eventID, _, _ := strings.Cut(rest, "/")
			var body struct {
				Reason string `json:"reason"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.redactions[room] = append(f.redactions[room], FakeRedactionCall{RoomID: room, EventID: id.EventID(eventID), Reason: body.Reason})
			idValue := "$redaction-" + strconv.Itoa(len(f.redactions[room]))
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": idValue})
		case r.Method == http.MethodPut && strings.Contains(path, "/send/"):
			room := roomBetween(path, "/rooms/", "/send/")
			var content map[string]any
			_ = json.NewDecoder(r.Body).Decode(&content)
			f.mu.Lock()
			f.sent = append(f.sent, FakeSentCall{RoomID: room, Type: event.EventMessage.Type, Content: content})
			idValue := "$sent-" + strconv.Itoa(len(f.sent))
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": idValue})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/messages"):
			room := roomBetween(path, "/rooms/", "/messages")
			f.mu.Lock()
			stored := append([]FakeTimelineEvent(nil), f.messages[room]...)
			f.mu.Unlock()
			chunk := make([]map[string]any, 0, len(stored))
			for i := len(stored) - 1; i >= 0; i-- {
				item := stored[i]
				typ := item.Type
				if typ == "" {
					typ = event.EventMessage.Type
				}
				entry := map[string]any{
					"event_id": item.ID, "room_id": string(room), "sender": string(item.Sender), "type": typ,
					"origin_server_ts": item.Timestamp.UnixMilli(), "content": item.Content,
				}
				if item.Redacted {
					entry["unsigned"] = map[string]any{"redacted_because": map[string]any{"type": "m.room.redaction"}}
				}
				chunk = append(chunk, entry)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk": chunk, "end": ""})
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
			f.mu.Lock()
			status := f.probeStatus
			forceAvailable := f.ForceAvailable
			f.mu.Unlock()
			if status == 0 && !forceAvailable {
				status = http.StatusNotFound
			}
			if status != 0 {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": fakeAdminErrCode(status), "error": "admin probe failed"})
				return
			}
			_, _ = w.Write([]byte(`{"users":[]}`))
		case strings.HasPrefix(path, "/_synapse/admin/v1/rooms/") && strings.HasSuffix(path, "/make_room_admin"):
			room := roomFromPath(path, "/_synapse/admin/v1/rooms/")
			var body struct {
				UserID id.UserID `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.adminRoomAdminCalls = append(f.adminRoomAdminCalls, AdminRoomAdminCall{RoomID: room, UserID: body.UserID})
			result, ok := f.adminRoomAdminResults[room]
			if !ok {
				result, ok = f.adminRoomAdminResults[""]
			}
			if !ok {
				if len(f.state[room]) > 0 || len(f.members[room]) > 0 {
					result = adminJoinResult{status: http.StatusOK}
				} else {
					result = adminJoinResult{status: http.StatusNotFound, errcode: "M_NOT_FOUND", message: "Room not found"}
				}
			}
			if result.status == 0 || result.status == http.StatusOK {
				f.grantRoomAdminLocked(room, body.UserID)
			}
			f.mu.Unlock()
			if result.status != 0 && result.status != http.StatusOK {
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case strings.HasPrefix(path, "/_synapse/admin/v1/rooms/"):
			room := roomFromPath(path, "/_synapse/admin/v1/rooms/")
			f.mu.Lock()
			f.adminRoomCalls = append(f.adminRoomCalls, room)
			result, ok := f.adminRoomResults[room]
			if !ok {
				result, ok = f.adminRoomResults[""]
			}
			if !ok {
				if len(f.state[room]) > 0 || len(f.members[room]) > 0 {
					result = adminJoinResult{status: http.StatusOK}
				} else {
					result = adminJoinResult{status: http.StatusNotFound, errcode: "M_NOT_FOUND", message: "Room not found"}
				}
			}
			f.mu.Unlock()
			if result.status != 0 && result.status != http.StatusOK {
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room})
		case strings.Contains(path, "/_synapse/admin/v1/join/"):
			room := roomFromPath(path, "/_synapse/admin/v1/join/")
			var body struct {
				UserID     id.UserID `json:"user_id"`
				ServerName []string  `json:"server_name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.adminJoinCalls = append(f.adminJoinCalls, AdminJoinCall{
				RoomID: room, UserID: body.UserID, ServerName: append([]string(nil), body.ServerName...),
			})
			result := f.adminJoinResults[room]
			if result.status == 0 {
				result = f.adminJoinResults[""]
			}
			if result.status == 0 && body.UserID != "" && f.adminJoinAffectsMembership {
				f.putMemberLocked(room, body.UserID, event.MembershipJoin)
			}
			f.mu.Unlock()
			if result.status != 0 {
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case strings.Contains(path, "/join/"):
			room := roomFromPath(path, "/join/")
			f.mu.Lock()
			f.joins[room]++
			result, exists := f.joinResults[room]
			if !exists {
				result, exists = f.joinResults[""]
			}
			f.mu.Unlock()
			if exists && result.status != 0 {
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"room_id": room})
		case strings.HasSuffix(path, "/leave"):
			room := roomBeforeLast(path)
			f.mu.Lock()
			f.leaves[room]++
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(path, "/invite"):
			room := roomBeforeLast(path)
			var body struct {
				UserID id.UserID `json:"user_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			result, exists := f.inviteResults[room]
			if !exists {
				result, exists = f.inviteResults[""]
			}
			if exists && result.status != 0 {
				f.mu.Unlock()
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			f.invites[room]++
			if body.UserID != "" {
				f.putMemberLocked(room, body.UserID, event.MembershipInvite)
			}
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.Contains(path, "/state/m.room.member/"):
			room, user := memberStateFromPath(path)
			f.mu.Lock()
			membership, ok := f.members[room][user]
			reason := f.memberReasons[room][user]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"Member state not found"}`))
				return
			}
			content := map[string]any{"membership": string(membership)}
			if reason != "" && membership == event.MembershipBan {
				content["reason"] = reason
			}
			_ = json.NewEncoder(w).Encode(content)
		case r.Method == http.MethodGet && strings.Contains(path, "/state/"):
			room := roomBetween(path, "/rooms/", "/state/")
			marker := "/state/"
			rest := path[strings.Index(path, marker)+len(marker):]
			parts := strings.SplitN(rest, "/", 2)
			typ := parts[0]
			key := ""
			if len(parts) == 2 {
				key = parts[1]
			}
			f.mu.Lock()
			var found *FakeStateEvent
			for i := range f.state[room] {
				if f.state[room][i].Type == typ && f.state[room][i].StateKey == key {
					cp := f.state[room][i]
					found = &cp
					break
				}
			}
			f.mu.Unlock()
			if found == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"State event not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(found.Content)
		case strings.HasSuffix(path, "/members"):
			room := roomBetween(path, "/rooms/", "/members")
			f.mu.Lock()
			members := make(map[id.UserID]event.Membership, len(f.members[room]))
			for userID, membership := range f.members[room] {
				members[userID] = membership
			}
			f.mu.Unlock()
			users := make([]id.UserID, 0, len(members))
			for userID := range members {
				users = append(users, userID)
			}
			sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
			chunk := make([]map[string]any, 0, len(users))
			for _, userID := range users {
				chunk = append(chunk, map[string]any{
					"type":      event.StateMember.Type,
					"state_key": string(userID),
					"sender":    string(userID),
					"content":   map[string]any{"membership": string(members[userID])},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk": chunk})
		case strings.HasSuffix(path, "/hierarchy"):
			room := roomBetween(path, "/rooms/", "/hierarchy")
			f.mu.Lock()
			rooms := append([]FakeHierarchyRoom(nil), f.hierarchy[room]...)
			f.mu.Unlock()
			out := make([]map[string]any, 0, len(rooms)+1)
			childrenState := make([]map[string]any, 0)
			for _, room := range rooms {
				item := map[string]any{
					"room_id":            string(room.RoomID),
					"name":               room.Name,
					"topic":              room.Topic,
					"canonical_alias":    string(room.CanonicalAlias),
					"join_rule":          string(room.JoinRule),
					"num_joined_members": room.NumJoinedMembers,
				}
				if room.RoomType != "" {
					item["room_type"] = room.RoomType
				}
				if len(room.AllowedRoomIDs) > 0 {
					allowed := make([]string, 0, len(room.AllowedRoomIDs))
					for _, allowedRoom := range room.AllowedRoomIDs {
						allowed = append(allowed, string(allowedRoom))
					}
					item["allowed_room_ids"] = allowed
				}
				if room.Order != "" {
					childrenState = append(childrenState, map[string]any{
						"type":      event.StateSpaceChild.Type,
						"state_key": string(room.RoomID),
						"content":   map[string]any{"via": []string{"test"}, "order": room.Order},
					})
				}
				out = append(out, item)
			}
			if len(childrenState) > 0 {
				root := map[string]any{"room_id": string(room), "room_type": event.RoomTypeSpace}
				root["children_state"] = childrenState
				out = append([]map[string]any{root}, out...)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rooms": out})
		case r.Method == http.MethodPut && strings.Contains(path, "/state/"):
			room := roomBetween(path, "/rooms/", "/state/")
			marker := "/state/"
			rest := path[strings.Index(path, marker)+len(marker):]
			parts := strings.SplitN(rest, "/", 2)
			if room == "" || len(parts) != 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errcode":"M_INVALID_PARAM","error":"invalid state path"}`))
				return
			}
			var content map[string]any
			_ = json.NewDecoder(r.Body).Decode(&content)
			if content == nil {
				content = map[string]any{}
			}
			f.mu.Lock()
			result, exists := f.statePutResults[room]
			if !exists {
				result, exists = f.statePutResults[""]
			}
			if exists && result.status != 0 {
				f.mu.Unlock()
				w.WriteHeader(result.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": result.errcode, "error": result.message})
				return
			}
			f.statePuts = append(f.statePuts, StatePutCall{
				RoomID: room, Type: parts[0], StateKey: parts[1], Content: content,
			})
			events := f.state[room]
			updated := false
			for i := range events {
				if events[i].Type == parts[0] && events[i].StateKey == parts[1] {
					events[i].Content = content
					updated = true
					break
				}
			}
			if !updated {
				events = append(events, FakeStateEvent{Type: parts[0], StateKey: parts[1], Sender: "@butler:test", Content: content})
			}
			f.state[room] = events
			putID := len(f.statePuts)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "$state-put-" + strconv.Itoa(putID)})
		case strings.HasSuffix(path, "/state"):
			room := roomBetween(path, "/rooms/", "/state")
			f.mu.Lock()
			status := f.stateStatus[room]
			events := append([]FakeStateEvent(nil), f.state[room]...)
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"errcode": "M_UNKNOWN", "error": "state unavailable"})
				return
			}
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
	fakeHomeserversMu.Lock()
	fakeHomeservers[f.Server.URL] = f
	fakeHomeserversMu.Unlock()
	t.Cleanup(func() {
		fakeHomeserversMu.Lock()
		delete(fakeHomeservers, f.Server.URL)
		fakeHomeserversMu.Unlock()
		f.Server.Close()
	})
	return f
}

func (f *FakeHomeserver) seedStateEvent(roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state == nil {
		f.state = make(map[id.RoomID][]FakeStateEvent)
	}
	if f.members == nil {
		f.members = make(map[id.RoomID]map[id.UserID]event.Membership)
	}
	events := f.state[roomID]
	updated := false
	for i := range events {
		if events[i].Type == typ.Type && events[i].StateKey == stateKey {
			events[i].Content = content
			if events[i].Sender == "" {
				events[i].Sender = sender
			}
			updated = true
			break
		}
	}
	if !updated {
		events = append(events, FakeStateEvent{Type: typ.Type, StateKey: stateKey, Sender: sender, Content: content})
		f.state[roomID] = events
	}
	if typ.Type == event.StateMember.Type && stateKey != "" {
		if f.members[roomID] == nil {
			f.members[roomID] = make(map[id.UserID]event.Membership)
		}
		if value, ok := content["membership"].(string); ok && value != "" {
			f.members[roomID][id.UserID(stateKey)] = event.Membership(value)
		}
	}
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
func (f *FakeHomeserver) CreatedRooms() []id.RoomID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]id.RoomID(nil), f.createdRooms...)
}
func (f *FakeHomeserver) Kicks(room id.RoomID) []id.UserID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]id.UserID(nil), f.kicks[room]...)
}
func (f *FakeHomeserver) AdminJoins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.adminJoinCalls)
}

func (f *FakeHomeserver) AdminJoinCalls() []AdminJoinCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]AdminJoinCall, len(f.adminJoinCalls))
	for i, call := range f.adminJoinCalls {
		out[i] = AdminJoinCall{
			RoomID: call.RoomID, UserID: call.UserID,
			ServerName: append([]string(nil), call.ServerName...),
		}
	}
	return out
}

func (f *FakeHomeserver) SetAdminProbeStatus(status int) {
	f.mu.Lock()
	f.probeStatus = status
	f.mu.Unlock()
}

// SetAdminJoinAffectsMembership controls whether successful admin joins also
// update the fake homeserver's member state. Disable it to simulate a server
// accepting the request without the user appearing joined.
func (f *FakeHomeserver) SetAdminJoinAffectsMembership(effects bool) {
	f.mu.Lock()
	f.adminJoinAffectsMembership = effects
	f.mu.Unlock()
}

func (f *FakeHomeserver) SetJoinResponseFor(room id.RoomID, status int, errcode, message string) {
	if errcode == "" {
		errcode = fakeAdminErrCode(status)
	}
	if message == "" {
		message = "join failed"
	}
	f.mu.Lock()
	f.joinResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

// SetAdminRoomResponseFor configures the read-only admin room lookup.
func (f *FakeHomeserver) SetAdminRoomResponseFor(room id.RoomID, status int, errcode, message string) {
	if message == "" {
		message = "room lookup failed"
	}
	f.mu.Lock()
	f.adminRoomResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

// SetStatePutResponseFor makes state writes to room fail with the given status.
func (f *FakeHomeserver) SetStatePutResponseFor(room id.RoomID, status int, errcode, message string) {
	if errcode == "" {
		errcode = fakeAdminErrCode(status)
	}
	if message == "" {
		message = "state write failed"
	}
	f.mu.Lock()
	f.statePutResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

func (f *FakeHomeserver) AdminRoomCalls() []id.RoomID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]id.RoomID(nil), f.adminRoomCalls...)
}

// SetAdminRoomAdminResponseFor configures the make_room_admin endpoint.
func (f *FakeHomeserver) SetAdminRoomAdminResponseFor(room id.RoomID, status int, errcode, message string) {
	if errcode == "" {
		errcode = fakeAdminErrCode(status)
	}
	if message == "" {
		message = "room admin grant failed"
	}
	f.mu.Lock()
	f.adminRoomAdminResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

func (f *FakeHomeserver) AdminRoomAdminCalls() []AdminRoomAdminCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]AdminRoomAdminCall(nil), f.adminRoomAdminCalls...)
}

func (f *FakeHomeserver) grantRoomAdminLocked(room id.RoomID, userID id.UserID) {
	if userID == "" {
		return
	}
	events := append([]FakeStateEvent(nil), f.state[room]...)
	found := false
	for i := range events {
		if events[i].Type != event.StatePowerLevels.Type || events[i].StateKey != "" {
			continue
		}
		content := make(map[string]any, len(events[i].Content)+1)
		for key, value := range events[i].Content {
			content[key] = value
		}
		users := map[string]any{}
		switch current := content["users"].(type) {
		case map[string]any:
			for key, value := range current {
				users[key] = value
			}
		case map[string]int:
			for key, value := range current {
				users[key] = value
			}
		}
		users[string(userID)] = 100
		content["users"] = users
		events[i].Content = content
		found = true
	}
	if !found {
		events = append(events, FakeStateEvent{
			Type: event.StatePowerLevels.Type, StateKey: "",
			Sender:  userID,
			Content: map[string]any{"users": map[string]any{string(userID): 100}},
		})
	}
	f.state[room] = events
}

func (f *FakeHomeserver) StatePuts() []StatePutCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]StatePutCall, len(f.statePuts))
	for i, call := range f.statePuts {
		out[i] = call
		if call.Content != nil {
			content := make(map[string]any, len(call.Content))
			for k, v := range call.Content {
				content[k] = v
			}
			out[i].Content = content
		}
	}
	return out
}

func (f *FakeHomeserver) RoomState(room id.RoomID) []FakeStateEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeStateEvent(nil), f.state[room]...)
}

func (f *FakeHomeserver) SetAdminJoinStatus(status int) {
	f.SetAdminJoinResponseFor("", status, "", "forced join unavailable")
}

func (f *FakeHomeserver) SetAdminJoinResponseFor(room id.RoomID, status int, errcode, message string) {
	if errcode == "" {
		errcode = fakeAdminErrCode(status)
	}
	if message == "" {
		message = "forced join unavailable"
	}
	f.mu.Lock()
	f.adminJoinResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

// SetInviteResponseFor makes room invitations to the room fail with the given
// status. An empty room ID sets the default for all rooms.
func (f *FakeHomeserver) SetInviteResponseFor(room id.RoomID, status int, errcode, message string) {
	if errcode == "" {
		errcode = fakeAdminErrCode(status)
	}
	if message == "" {
		message = "invite failed"
	}
	f.mu.Lock()
	f.inviteResults[room] = adminJoinResult{status: status, errcode: errcode, message: message}
	f.mu.Unlock()
}

func fakeAdminErrCode(status int) string {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "M_FORBIDDEN"
	}
	return "M_UNRECOGNIZED"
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

// SetStateStatus makes /rooms/{room}/state fail with the given HTTP status.
func (f *FakeHomeserver) SetStateStatus(room id.RoomID, status int) {
	f.mu.Lock()
	f.stateStatus[room] = status
	f.mu.Unlock()
}

// SetHierarchy configures the direct children returned by /rooms/{room}/hierarchy.
func (f *FakeHomeserver) SetHierarchy(room id.RoomID, children ...FakeHierarchyRoom) {
	f.mu.Lock()
	f.hierarchy[room] = append([]FakeHierarchyRoom(nil), children...)
	f.mu.Unlock()
}

// SetMemberState configures the current membership returned by member state
// and member list queries for one room/user pair.
func (f *FakeHomeserver) SetMemberState(room id.RoomID, userID id.UserID, membership event.Membership) {
	f.mu.Lock()
	f.putMemberLocked(room, userID, membership)
	f.mu.Unlock()
}

// ClearMemberState removes a user's member state so queries behave as if the
// user was never a member of the room.
// SetMessages configures the timeline returned by the /messages history API.
func (f *FakeHomeserver) SetMessages(room id.RoomID, messages ...FakeTimelineEvent) {
	f.mu.Lock()
	f.messages[room] = append([]FakeTimelineEvent(nil), messages...)
	f.mu.Unlock()
}

// SetBanReason marks a user as banned with an explicit reason, letting tests
// model a human moderator replacing one of Butler's room bans.
func (f *FakeHomeserver) SetBanReason(room id.RoomID, userID id.UserID, reason string) {
	f.mu.Lock()
	f.putMemberLocked(room, userID, event.MembershipBan)
	if f.memberReasons[room] == nil {
		f.memberReasons[room] = make(map[id.UserID]string)
	}
	f.memberReasons[room][userID] = reason
	f.mu.Unlock()
}

func (f *FakeHomeserver) Bans(room id.RoomID) []FakeBanCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeBanCall(nil), f.bans[room]...)
}

func (f *FakeHomeserver) Unbans(room id.RoomID) []id.UserID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]id.UserID(nil), f.unbans[room]...)
}

func (f *FakeHomeserver) Redactions(room id.RoomID) []FakeRedactionCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeRedactionCall(nil), f.redactions[room]...)
}

func (f *FakeHomeserver) Sent() []FakeSentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeSentCall(nil), f.sent...)
}

func (f *FakeHomeserver) ClearMemberState(room id.RoomID, userID id.UserID) {
	f.mu.Lock()
	if members := f.members[room]; members != nil {
		delete(members, userID)
	}
	f.mu.Unlock()
}

func (f *FakeHomeserver) putMemberLocked(room id.RoomID, userID id.UserID, membership event.Membership) {
	if f.members[room] == nil {
		f.members[room] = make(map[id.UserID]event.Membership)
	}
	f.members[room][userID] = membership
	if membership != event.MembershipBan && f.memberReasons[room] != nil {
		delete(f.memberReasons[room], userID)
	}
}

func memberStateFromPath(path string) (id.RoomID, id.UserID) {
	const marker = "/state/m.room.member/"
	idx := strings.Index(path, marker)
	if idx < 0 {
		return "", ""
	}
	prefix := path[:idx]
	roomStart := strings.LastIndex(prefix, "/")
	if roomStart < 0 {
		return "", ""
	}
	user := path[idx+len(marker):]
	if slash := strings.Index(user, "/"); slash >= 0 {
		user = user[:slash]
	}
	return id.RoomID(prefix[roomStart+1:]), id.UserID(user)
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
