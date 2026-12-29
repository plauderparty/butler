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

type fakeToolCall struct {
	Name      string
	Arguments string
}

type fakeResponse struct {
	Content   string
	ToolCalls []fakeToolCall
}

func reply(text string) fakeResponse { return fakeResponse{Content: text} }

func tool(name string, args map[string]string) fakeResponse {
	raw, _ := json.Marshal(args)
	return fakeResponse{ToolCalls: []fakeToolCall{{Name: name, Arguments: string(raw)}}}
}

type fakeModel struct {
	mu        sync.Mutex
	ready     bool
	responses []fakeResponse
	requests  [][]chatMessage
	toolLists [][]map[string]any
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
			Messages []chatMessage    `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.health++
		f.requests = append(f.requests, req.Messages)
		f.toolLists = append(f.toolLists, req.Tools)
		if len(f.responses) == 0 {
			f.inference++
			f.mu.Unlock()
			http.Error(w, "failed", http.StatusInternalServerError)
			return
		}
		response := f.responses[0]
		f.responses = f.responses[1:]
		f.inference++
		f.mu.Unlock()
		message := map[string]any{"content": response.Content}
		if len(response.ToolCalls) > 0 {
			message["content"] = nil
			calls := make([]any, 0, len(response.ToolCalls))
			for i, call := range response.ToolCalls {
				calls = append(calls, map[string]any{
					"id": fmt.Sprintf("call-%d", i), "type": "function",
					"function": map[string]any{"name": call.Name, "arguments": call.Arguments},
				})
			}
			message["tool_calls"] = calls
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": message}},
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

func newAssistantFixture(t *testing.T, responses ...fakeResponse) *assistantFixture {
	t.Helper()
	return newAssistantFixtureMode(t, "", responses...)
}

func newAssistantFixtureMode(t *testing.T, mode feature.ChatMode, responses ...fakeResponse) *assistantFixture {
	t.Helper()
	model := &fakeModel{ready: true, responses: append([]fakeResponse(nil), responses...)}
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
	svc := New(cfg, router, log)
	router.SetChat(svc)
	now := time.Unix(1000, 0)
	advance := func() time.Time { now = now.Add(2 * time.Second); return now }
	router.SetNow(advance)
	svc.SetNow(advance)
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
		reply("Hello there"),
		tool("butler_probe_show", map[string]string{}),
		reply("Other room"),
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
	f := newAssistantFixture(t, reply("accepted"))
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
	f := newAssistantFixture(t, tool("butler_probe_change", map[string]string{}))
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
	f := newAssistantFixture(t, tool("butler_probe_missing", map[string]string{}))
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

func TestToolArgumentDecodingIsStrict(t *testing.T) {
	if args, err := decodeToolArguments(""); err != nil || len(args) != 0 {
		t.Fatalf("empty arguments = %#v, %v", args, err)
	}
	if args, err := decodeToolArguments(`{"who":"kalle"}`); err != nil || args["who"] != "kalle" {
		t.Fatalf("valid arguments = %#v, %v", args, err)
	}
	for _, bad := range []string{
		`[]`, `{"who":1}`, `{"who":"a"} {"who":"b"}`, `null trailing`, `{"who":"a"`,
	} {
		if _, err := decodeToolArguments(bad); err == nil {
			t.Fatalf("accepted invalid arguments %q", bad)
		}
	}
}

func TestStartWorkerConsumesOfferedMessages(t *testing.T) {
	f := newAssistantFixture(t, reply("from worker"))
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
		reply("first reply"),
		reply("second reply"),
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

func TestHiddenCommandsNeverEnterTools(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	tools := fmt.Sprint(f.model.toolLists[0])
	f.model.mu.Unlock()
	if strings.Contains(tools, "probe_hidden") || strings.Contains(tools, "probe.hidden") {
		t.Fatalf("hidden command leaked into tools: %s", tools)
	}
	reply, sent := f.router.SubmitToolCall(context.Background(), f.message(t, f.room, f.owner, "hidden"), commands.ToolCall{Feature: "probe", Command: "hidden"})
	if !sent || !strings.Contains(reply, "not available") {
		t.Fatalf("hidden command proposal was not rejected: sent=%t reply=%q", sent, reply)
	}
}

func TestToolSchemaHasNoTargetAndDescribesLocationAndConfirmation(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	tools := append([]map[string]any(nil), f.model.toolLists[0]...)
	f.model.mu.Unlock()
	var show, change map[string]any
	for _, tool := range tools {
		fn := tool["function"].(map[string]any)
		switch fn["name"] {
		case "butler_probe_show":
			show = fn
		case "butler_probe_change":
			change = fn
		}
	}
	if show == nil || change == nil {
		t.Fatalf("expected show and change tools: %#v", tools)
	}
	for _, fn := range []map[string]any{show, change} {
		params := fn["parameters"].(map[string]any)
		props := params["properties"].(map[string]any)
		if _, exists := props["target"]; exists {
			t.Fatalf("model tool exposes a target argument: %#v", fn)
		}
		if !strings.Contains(fn["description"].(string), "this room") {
			t.Fatalf("tool does not describe its location: %#v", fn["description"])
		}
	}
	if !strings.Contains(change["description"].(string), "confirm") {
		t.Fatalf("mutation does not describe confirmation: %q", change["description"])
	}
}

func TestUnknownToolCallFallsBackWithoutExecuting(t *testing.T) {
	f := newAssistantFixture(t, tool("butler_probe_missing", map[string]string{}))
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); !strings.Contains(got, "Use !butler help") {
		t.Fatalf("fallback = %q", got)
	}
	if len(f.probe.calls) != 0 {
		t.Fatal("unknown tool executed a command")
	}
}

func TestMultipleToolCallsAreRejected(t *testing.T) {
	response := fakeResponse{ToolCalls: []fakeToolCall{
		{Name: "butler_probe_show", Arguments: "{}"},
		{Name: "butler_probe_change", Arguments: "{}"},
	}}
	f := newAssistantFixture(t, response)
	f.process(t, f.room, f.owner, "do both")
	records, _ := f.fx.App.FindAllRecords(pb.CollectionOutbox)
	if len(records) != 0 {
		t.Fatalf("multiple tool calls produced replies: %d", len(records))
	}
	if len(f.probe.calls) != 0 {
		t.Fatal("multiple tool calls executed commands")
	}
}

func TestAssistantRequestCooldownAndSingleFlight(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"), reply("second"))
	now := time.Unix(5000, 0)
	f.svc.SetNow(func() time.Time { return now })
	first := f.message(t, f.room, f.owner, "one")
	second := f.message(t, f.roomB, f.owner, "two")
	f.svc.Offer(first)
	if f.svc.queue.Len() != 1 {
		t.Fatalf("first offer not queued: %d", f.svc.queue.Len())
	}
	f.svc.Offer(second)
	if f.svc.queue.Len() != 1 {
		t.Fatalf("in-flight request was queued: %d", f.svc.queue.Len())
	}
	// Even after the interval, the same actor cannot queue a concurrent job.
	now = now.Add(10 * time.Second)
	f.svc.Offer(second)
	if f.svc.queue.Len() != 1 {
		t.Fatalf("concurrent request passed the single-flight gate: %d", f.svc.queue.Len())
	}
	// Completion releases single-flight, and the cooldown is measured from
	// the accepted request's start, which has now elapsed.
	f.svc.requests.Finish(string(f.owner))
	f.svc.Offer(second)
	if f.svc.queue.Len() != 2 {
		t.Fatalf("request not admitted after completion: %d", f.svc.queue.Len())
	}
}

func TestFrameworkFollowUpNeverFallsThroughToModel(t *testing.T) {
	f := newAssistantFixture(t, tool("butler_probe_change", map[string]string{}))
	f.process(t, f.room, f.owner, "change it")
	if f.model.calls() != 1 || len(f.probe.calls) != 0 {
		t.Fatalf("preview calls=%d commands=%d", f.model.calls(), len(f.probe.calls))
	}
	// An unrelated answer to a pending confirmation is consumed by the
	// framework. It must not reach the model or execute the command.
	f.process(t, f.room, f.owner, "what?")
	if f.model.calls() != 1 {
		t.Fatalf("confirmation reply reached the model: calls=%d", f.model.calls())
	}
	if got := f.lastReply(t, f.room); !strings.Contains(got, "reply yes") {
		t.Fatalf("unexpected-answer reply = %q", got)
	}
	if len(f.probe.calls) != 0 {
		t.Fatal("unexpected answer executed the command")
	}
	f.process(t, f.room, f.owner, "yes")
	if f.model.calls() != 1 || len(f.probe.calls) != 1 {
		t.Fatalf("confirmation calls=%d commands=%d", f.model.calls(), len(f.probe.calls))
	}
}
