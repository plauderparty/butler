// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	commands "github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type testProbe struct {
	calls []*feature.CommandContext
	mode  feature.ChatMode
}

func (p *testProbe) Manifest() feature.Manifest {
	mode := p.mode
	if mode == "" {
		mode = feature.ChatShared
	}
	return feature.Manifest{Key: "probe", Name: "Probe", Description: "Test commands", Role: access.Owner, Chat: feature.ChatPolicy{Mode: mode}}
}

func (p *testProbe) Register(h *feature.Host) error {
	if err := h.Command(feature.CommandSpec{
		Name: "show", Summary: "Show current state", Effect: feature.EffectReadOnly,
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.calls = append(p.calls, c)
			return feature.Response{Text: "shown"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "hidden", Summary: "Hidden internal command", Effect: feature.EffectReadOnly, HiddenFromChat: true,
		Handler: func(_ context.Context, _ *feature.CommandContext) (feature.Response, error) {
			return feature.Response{Text: "hidden"}, nil
		},
	}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Name: "change", Summary: "Change state", Effect: feature.EffectChange,
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.calls = append(p.calls, c)
			return feature.Response{Text: "changed"}, nil
		},
	})
}

type fakeModel struct {
	mu        sync.Mutex
	ready     bool
	responses []string
	requests  [][]chatMessage
	health    int
	inference int
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		f.mu.Lock()
		ready := f.ready
		f.mu.Unlock()
		if !ready {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	case "/v1/chat/completions":
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []chatMessage `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.health++
		f.requests = append(f.requests, req.Messages)
		if len(f.responses) == 0 {
			f.inference++
			f.mu.Unlock()
			http.Error(w, "failed", http.StatusInternalServerError)
			return
		}
		content := f.responses[0]
		f.responses = f.responses[1:]
		f.inference++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeModel) requestsSnapshot() [][]chatMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]chatMessage, len(f.requests))
	for i := range f.requests {
		out[i] = append([]chatMessage(nil), f.requests[i]...)
	}
	return out
}

func (f *fakeModel) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inference
}

type assistantFixture struct {
	fx     *testsupport.Fixture
	probe  *testProbe
	router *commands.Router
	svc    *Service
	model  *fakeModel
	room   id.RoomID
	roomB  id.RoomID
	owner  id.UserID
	admin  id.UserID
	member id.UserID
	seq    int
}

func newAssistantFixture(t *testing.T, responses ...string) *assistantFixture {
	t.Helper()
	return newAssistantFixtureMode(t, "", responses...)
}

func newAssistantFixtureMode(t *testing.T, mode feature.ChatMode, responses ...string) *assistantFixture {
	t.Helper()
	model := &fakeModel{ready: true, responses: append([]string(nil), responses...)}
	server := httptest.NewServer(model)
	t.Cleanup(server.Close)

	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	bus.Start(context.Background(), 1)
	t.Cleanup(bus.Stop)
	reg := feature.NewRegistry()
	probe := &testProbe{mode: mode}
	if err := reg.Add(probe); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, feature.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	router := commands.New(fx.Bot, sp, reg, log)
	cfg := config.Defaults().Assistant
	cfg.Enabled = true
	cfg.BaseURL = server.URL
	cfg.Timeout = 5 * time.Second
	svc, err := New(cfg, router, log)
	if err != nil {
		t.Fatal(err)
	}
	router.SetChat(svc)
	room := id.RoomID("!room:test")
	roomB := id.RoomID("!other:test")
	owner := id.UserID("@owner:test")
	admin := id.UserID("@admin:test")
	member := id.UserID("@member:test")
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRuleInvite, owner,
		map[id.UserID]int{owner: 100, admin: 100, member: 0})
	testsupport.Room(t, fx.Bot, roomB, "Other", "room", event.JoinRuleInvite, owner,
		map[id.UserID]int{owner: 100})
	return &assistantFixture{fx: fx, probe: probe, router: router, svc: svc, model: model,
		room: room, roomB: roomB, owner: owner, admin: admin, member: member}
}

func (f *assistantFixture) message(t *testing.T, room id.RoomID, actor id.UserID, body string) commands.ChatMessage {
	t.Helper()
	f.seq++
	evt := &event.Event{
		ID: id.EventID(fmt.Sprintf("$assistant-%d", f.seq)), RoomID: room, Sender: actor,
		Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
		Content: event.Content{Raw: map[string]any{"msgtype": "m.text", "body": body}},
	}
	evt.Type.Class = event.MessageEventType
	return commands.ChatMessage{Event: evt, RoomID: room, Actor: actor, Body: body, Length: utf8.RuneCountInString(body), Received: time.Now()}
}

func (f *assistantFixture) lastReply(t *testing.T, room id.RoomID) string {
	t.Helper()
	records, err := f.fx.App.FindRecordsByFilter(pb.CollectionOutbox, "room_id = {:r}", "created", 100, 0, map[string]any{"r": string(room)})
	if err != nil || len(records) == 0 {
		t.Fatalf("no outbox reply in %s: %v", room, err)
	}
	data, _ := json.Marshal(records[len(records)-1].Get(pb.FieldContent))
	var content map[string]any
	_ = json.Unmarshal(data, &content)
	body, _ := content["body"].(string)
	return body
}

func (f *assistantFixture) process(t *testing.T, room id.RoomID, actor id.UserID, body string) {
	t.Helper()
	f.svc.process(context.Background(), f.message(t, room, actor, body))
}

func TestAssistantSharesShortRoomHistoryButIsolatesRooms(t *testing.T) {
	f := newAssistantFixture(t,
		`{"action":"reply","text":"Hello there"}`,
		`{"action":"command","command":"probe.show","arguments":{}}`,
		`{"action":"reply","text":"Other room"}`,
	)
	f.process(t, f.room, f.owner, "hi")
	if got := f.lastReply(t, f.room); got != "Hello there" {
		t.Fatalf("reply = %q", got)
	}
	// A different eligible member in the same room receives the shared history.
	f.process(t, f.room, f.admin, "show it")
	if got := f.lastReply(t, f.room); got != "shown" {
		t.Fatalf("command reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	second := requests[1]
	foundUser, foundBot := false, false
	for _, msg := range second {
		if msg.Role == "user" && msg.Content == "hi" {
			foundUser = true
		}
		if msg.Role == "assistant" && msg.Content == "Hello there" {
			foundBot = true
		}
	}
	if !foundUser || !foundBot {
		t.Fatalf("second request lacks shared room history: %+v", second)
	}

	f.process(t, f.roomB, f.owner, "hello elsewhere")
	requests = f.model.requestsSnapshot()
	third := requests[2]
	for _, msg := range third {
		if strings.Contains(msg.Content, "Hello there") || strings.Contains(msg.Content, "hi") && msg.Role == "user" {
			t.Fatalf("room history leaked into another room: %+v", third)
		}
	}
}

func TestLongMessageWarningOnlyWhenReadyAndRejectedMessageNotRemembered(t *testing.T) {
	f := newAssistantFixture(t, `{"action":"reply","text":"accepted"}`)
	long := strings.Repeat("a", 256)
	f.model.mu.Lock()
	f.model.ready = false
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, long)
	if f.model.calls() != 0 {
		t.Fatal("model called while unavailable")
	}
	records, _ := f.fx.App.FindAllRecords(pb.CollectionOutbox)
	if len(records) != 0 {
		t.Fatalf("unavailable model sent %d replies", len(records))
	}

	f.model.mu.Lock()
	f.model.ready = true
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, long)
	want := TooLongMessage(256)
	if want != "Your message is too long. The limit is 255 characters, and you wrote 256. Please shorten it and try again." {
		t.Fatalf("unexpected warning text: %q", want)
	}
	if got := f.lastReply(t, f.room); got != want {
		t.Fatalf("warning = %q, want %q", got, want)
	}
	if f.model.calls() != 0 {
		t.Fatal("long message reached the model")
	}
	if len(f.svc.history.Snapshot("room:"+string(f.room))) != 0 {
		t.Fatal("rejected long message entered follow-up context")
	}

	// Exactly the limit is accepted (including multi-byte characters counted as runes).
	accepted := strings.Repeat("é", 255)
	f.process(t, f.room, f.owner, accepted)
	if got := f.lastReply(t, f.room); got != "accepted" {
		t.Fatalf("255-character message reply = %q", got)
	}
	if f.model.calls() != 1 {
		t.Fatalf("model calls = %d", f.model.calls())
	}
}

func TestInferenceFailureIsSilent(t *testing.T) {
	f := newAssistantFixture(t) // no response configured -> HTTP 500
	f.process(t, f.room, f.owner, "hello")
	records, _ := f.fx.App.FindAllRecords(pb.CollectionOutbox)
	if len(records) != 0 {
		t.Fatalf("failed inference sent %d replies", len(records))
	}
	if f.model.calls() != 1 {
		t.Fatalf("model calls = %d", f.model.calls())
	}
}

func TestMutationRequiresConfirmationAndWorksWithoutModelReadiness(t *testing.T) {
	f := newAssistantFixture(t, `{"action":"command","command":"probe.change","arguments":{}}`)
	f.process(t, f.room, f.owner, "change it")
	preview := f.lastReply(t, f.room)
	if !strings.Contains(preview, "Reply yes to confirm") || len(f.probe.calls) != 0 {
		t.Fatalf("preview=%q calls=%d", preview, len(f.probe.calls))
	}
	// Confirmation does not require the model or its health endpoint.
	f.model.mu.Lock()
	f.model.ready = false
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, "yes")
	if got := f.lastReply(t, f.room); got != "changed" {
		t.Fatalf("confirmed reply = %q", got)
	}
	if len(f.probe.calls) != 1 {
		t.Fatalf("calls = %d", len(f.probe.calls))
	}
	if f.model.calls() != 1 {
		t.Fatalf("confirmation invoked the model: calls=%d", f.model.calls())
	}
}

func TestInvalidModelActionGetsDeterministicFallback(t *testing.T) {
	f := newAssistantFixture(t, `{"action":"command","command":"not-a-command"}`)
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); !strings.Contains(got, "Use !butler help") {
		t.Fatalf("fallback = %q", got)
	}
	if len(f.probe.calls) != 0 {
		t.Fatal("invalid command executed")
	}
}

func TestRoomHistoryIsBoundedByCountAndTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	h := newConversationHistory()
	h.now = func() time.Time { return now }
	h.Record("!r:test", "one", "reply one")
	now = now.Add(time.Minute)
	h.Record("!r:test", "two", "reply two")
	now = now.Add(time.Minute)
	h.Record("!r:test", "three", "reply three")
	snap := h.Snapshot("!r:test")
	if len(snap) != 2 || snap[0].user != "two" || snap[1].user != "three" {
		t.Fatalf("history not capped: %+v", snap)
	}
	now = now.Add(historyTTL + time.Second)
	if got := h.Snapshot("!r:test"); len(got) != 0 {
		t.Fatalf("expired history retained: %+v", got)
	}
}

func TestDecodeDecisionIsStrict(t *testing.T) {
	catalog := map[string]commandDef{"probe.show": {id: "probe.show"}}
	for _, bad := range []string{
		`{"action":"command","command":"unknown"}`,
		`{"action":"reply","text":"x","command":"probe.show"}`,
		`{"action":"reply","text":"x","extra":1}`,
		`{"action":"reply","text":"x"} {"action":"reply","text":"y"}`,
		`{"action":"command","command":"probe.show","target":{"kind":"planet","reference":"x"}}`,
	} {
		if _, err := decodeDecision(bad, catalog); err == nil {
			t.Fatalf("accepted invalid action %s", bad)
		}
	}
	dec, err := decodeDecision(`{"action":"command","command":"probe.show","target":{"kind":"room","reference":"!r:test"}}`, catalog)
	if err != nil || dec.command.Target == nil || dec.command.Target.Reference != "!r:test" {
		t.Fatalf("valid action rejected: %+v %v", dec, err)
	}
}

func TestStartWorkerConsumesOfferedMessages(t *testing.T) {
	f := newAssistantFixture(t, `{"action":"reply","text":"from worker"}`)
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	msg := f.message(t, f.room, f.owner, "hello")
	f.svc.Offer(msg)
	deadline := time.Now().Add(2 * time.Second)
	for {
		records, _ := f.fx.App.FindRecordsByFilter(pb.CollectionOutbox, "room_id = {:r}", "created", 10, 0, map[string]any{"r": string(f.room)})
		if len(records) > 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			f.svc.Wait()
			t.Fatal("worker did not process offered message")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	f.svc.Wait()
	if got := f.lastReply(t, f.room); got != "from worker" {
		t.Fatalf("reply = %q", got)
	}
}

func TestOriginatorChatModeIsolatesRequesterHistory(t *testing.T) {
	f := newAssistantFixtureMode(t, feature.ChatOriginator,
		`{"action":"reply","text":"first reply"}`,
		`{"action":"reply","text":"second reply"}`,
	)
	f.process(t, f.room, f.owner, "first")
	if got := f.lastReply(t, f.room); got != "first reply" {
		t.Fatalf("first reply = %q", got)
	}
	f.process(t, f.room, f.admin, "second")
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	for _, msg := range requests[1] {
		if strings.Contains(msg.Content, "first") || strings.Contains(msg.Content, "first reply") {
			t.Fatalf("originator history leaked to another user: %+v", requests[1])
		}
	}
	if len(f.svc.history.Snapshot("actor:"+string(f.room)+":"+string(f.owner))) != 1 {
		t.Fatal("owner originator history was not recorded")
	}
}

func TestHiddenCommandsNeverEnterPromptOrSchema(t *testing.T) {
	f := newAssistantFixture(t, `{"action":"reply","text":"ok"}`)
	f.process(t, f.room, f.owner, "hello")
	requests := f.model.requestsSnapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	for _, msg := range requests[0] {
		if strings.Contains(msg.Content, "probe.hidden") {
			t.Fatalf("hidden command leaked into prompt: %+v", requests[0])
		}
	}
	reply, sent := f.router.SubmitChatAction(context.Background(), f.message(t, f.room, f.owner, "hidden"), commands.ChatAction{Feature: "probe", Command: "hidden"})
	if !sent || !strings.Contains(reply, "not available") {
		t.Fatalf("hidden command proposal was not rejected: sent=%t reply=%q", sent, reply)
	}
}
