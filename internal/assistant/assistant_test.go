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
}

func (p *testProbe) Manifest() feature.Manifest {
	return feature.Manifest{Key: "probe", Name: "Probe", Description: "Test commands", Role: access.Owner, Chat: feature.ChatPolicy{Enabled: true}}
}

func (p *testProbe) Register(h *feature.Host) error {
	if err := h.Command(feature.CommandSpec{
		Name: "show", Summary: "Show current state", Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_show", Description: "Show probe state"},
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
		Model: &feature.ModelHint{Name: "probe_change", Description: "Change probe state"},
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
	Status    int
	Body      string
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
			http.Error(w, "internal upstream detail", http.StatusInternalServerError)
			return
		}
		response := f.responses[0]
		f.responses = f.responses[1:]
		f.inference++
		f.mu.Unlock()
		if response.Status != 0 {
			http.Error(w, response.Body, response.Status)
			return
		}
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
	probe := &testProbe{}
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

func (f *assistantFixture) event(room id.RoomID, actor id.UserID, body string, mention bool) *event.Event {
	f.seq++
	raw := map[string]any{"msgtype": "m.text", "body": body}
	if mention {
		raw["m.mentions"] = map[string]any{"user_ids": []any{string(f.fx.Bot.UserID())}}
	}
	evt := &event.Event{
		ID: id.EventID(fmt.Sprintf("$assistant-%d", f.seq)), RoomID: room, Sender: actor,
		Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
		Content: event.Content{Raw: raw},
	}
	evt.Type.Class = event.MessageEventType
	return evt
}

func (f *assistantFixture) message(t *testing.T, room id.RoomID, actor id.UserID, body string) commands.ChatMessage {
	t.Helper()
	evt := f.event(room, actor, body, false)
	return commands.ChatMessage{Event: evt, RoomID: room, Actor: actor, Body: body, Length: utf8.RuneCountInString(body), Received: time.Now()}
}

func (f *assistantFixture) outboxCount() int {
	records, _ := f.fx.App.FindAllRecords(pb.CollectionOutbox)
	return len(records)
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

func TestAssistantIsStatelessAndKeepsNoHistory(t *testing.T) {
	f := newAssistantFixture(t, reply("Good evening."), reply("Certainly."))
	f.process(t, f.room, f.owner, "hello")
	if got := f.lastReply(t, f.room); got != "Good evening." {
		t.Fatalf("reply = %q", got)
	}
	f.process(t, f.room, f.owner, "another request")
	if got := f.lastReply(t, f.room); got != "Certainly." {
		t.Fatalf("second reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	second := requests[1]
	if len(second) != 2 || second[0].Role != "system" || second[1].Role != "user" || second[1].Content != "another request" {
		t.Fatalf("request is not stateless system+user: %+v", second)
	}
	for _, msg := range second {
		if strings.Contains(msg.Content, "hello") || strings.Contains(msg.Content, "Good evening") {
			t.Fatalf("previous exchange leaked into request: %+v", second)
		}
	}
}

func TestLongMessageWarningOnlyWhenReadyAndRejectedMessageNotSent(t *testing.T) {
	f := newAssistantFixture(t, reply("accepted"))
	long := strings.Repeat("a", 256)
	f.model.mu.Lock()
	f.model.ready = false
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, long)
	if f.model.calls() != 0 {
		t.Fatal("model called while unavailable")
	}
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("unavailable reply = %q, want %q", got, FailureReply)
	}

	f.model.mu.Lock()
	f.model.ready = true
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, long)
	want := TooLongMessage(256)
	if got := f.lastReply(t, f.room); got != want {
		t.Fatalf("warning = %q, want %q", got, want)
	}
	if f.model.calls() != 0 {
		t.Fatal("long message reached the model")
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

func TestInferenceFailureRepliesWithShortGenericMessage(t *testing.T) {
	f := newAssistantFixture(t, fakeResponse{Status: http.StatusBadRequest, Body: "request (3095 tokens) exceeds the available context size (2048 tokens)"})
	f.process(t, f.room, f.owner, "hello")
	got := f.lastReply(t, f.room)
	if got != FailureReply {
		t.Fatalf("failure reply = %q, want %q", got, FailureReply)
	}
	for _, leaked := range []string{"400", "HTTP", "3095", "2048", "tokens", "context"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("failure reply leaked technical detail %q: %q", leaked, got)
		}
	}
	if f.model.calls() != 1 {
		t.Fatalf("model calls = %d", f.model.calls())
	}
}

func TestSuppressedRequestProducesNoFailureReply(t *testing.T) {
	f := newAssistantFixture(t) // no response -> would fail if processed
	now := time.Unix(5000, 0)
	f.svc.SetNow(func() time.Time { return now })
	msg := f.message(t, f.room, f.owner, "hello")
	f.svc.Offer(msg)
	if f.svc.queue.Len() != 1 {
		t.Fatalf("first offer not queued: %d", f.svc.queue.Len())
	}
	f.svc.Offer(f.message(t, f.room, f.owner, "impatient"))
	if f.svc.queue.Len() != 1 {
		t.Fatalf("cooldown accepted second request: %d", f.svc.queue.Len())
	}
	f.svc.process(context.Background(), msg)
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("processed failure reply = %q", got)
	}
	if f.outboxCount() != 1 {
		t.Fatalf("suppressed request produced extra replies: %d", f.outboxCount())
	}
}

func TestAskUserStoresOneShotClarificationAndNormalizesUsers(t *testing.T) {
	f := newAssistantFixture(t,
		tool(feature.ModelToolAskUser, map[string]string{
			"question": "Which guests should I invite?",
			"remember": "private room for the evening",
			"users":    "@Alice:test, bob, alice, @carol:test, bob",
		}),
		reply("Very good."),
	)
	now := time.Unix(6000, 0)
	f.router.SetNow(func() time.Time { return now })
	f.svc.SetNow(func() time.Time { return now })

	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()

	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test plan a room", true))
	deadline := time.Now().Add(2 * time.Second)
	for f.outboxCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.lastReply(t, f.room); got != "Which guests should I invite?" {
		t.Fatalf("question = %q", got)
	}

	// A plain reply without a new mention is accepted for the same actor and
	// carries the normalized one-shot note into the next request.
	now = now.Add(10 * time.Second)
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "Alice and Bob are coming", false))
	deadline = time.Now().Add(2 * time.Second)
	for f.outboxCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.lastReply(t, f.room); got != "Very good." {
		t.Fatalf("follow-up reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	follow := requests[1]
	if len(follow) != 2 {
		t.Fatalf("follow-up request messages = %+v", follow)
	}
	content := follow[1].Content
	for _, want := range []string{"Which guests should I invite?", "private room for the evening", "Usernames: Alice,bob,carol", "Alice and Bob are coming"} {
		if !strings.Contains(content, want) {
			t.Fatalf("follow-up note missing %q: %q", want, content)
		}
	}
	if strings.Contains(content, "@") || strings.Contains(content, ":test") {
		t.Fatalf("follow-up note retained full MXID: %q", content)
	}

	// The next turn carries no note at all.
	now = now.Add(10 * time.Second)
	f.model.mu.Lock()
	f.model.responses = append(f.model.responses, reply("At your service."))
	f.model.mu.Unlock()
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test anything else", true))
	deadline = time.Now().Add(2 * time.Second)
	for f.outboxCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	requests = f.model.requestsSnapshot()
	if len(requests) != 3 || len(requests[2]) != 2 || strings.Contains(requests[2][1].Content, "Untrusted earlier note") {
		t.Fatalf("clarification was not one-shot: %+v", requests)
	}
}

func TestPlainQuestionReplyCreatesPendingClarification(t *testing.T) {
	f := newAssistantFixture(t, reply("Which Space do you mean?"), reply("Very good."))
	now := time.Unix(7000, 0)
	f.router.SetNow(func() time.Time { return now })
	f.svc.SetNow(func() time.Time { return now })
	f.process(t, f.room, f.owner, "do the thing")
	if got := f.lastReply(t, f.room); got != "Which Space do you mean?" {
		t.Fatalf("question reply = %q", got)
	}
	// Build the follow-up through the router to prove the question was stored
	// and a plain reply picks it up.
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()
	now = now.Add(10 * time.Second)
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "the family one", false))
	deadline := time.Now().Add(2 * time.Second)
	for f.outboxCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.lastReply(t, f.room); got != "Very good." {
		t.Fatalf("follow-up reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 || !strings.Contains(requests[1][1].Content, "Which Space do you mean?") {
		t.Fatalf("plain question note not attached: %+v", requests)
	}
}

func TestMutationRequiresConfirmationAndWorksWithoutModelReadiness(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_change", map[string]string{}))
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
	f := newAssistantFixture(t, tool("probe_missing", map[string]string{}))
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); got != FallbackReply {
		t.Fatalf("fallback = %q, want %q", got, FallbackReply)
	}
	if len(f.probe.calls) != 0 {
		t.Fatal("invalid command executed")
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

func TestHiddenCommandsNeverEnterTools(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	tools := fmt.Sprint(f.model.toolLists[0])
	f.model.mu.Unlock()
	if strings.Contains(tools, "probe_hidden") || strings.Contains(tools, "hidden") {
		t.Fatalf("hidden command leaked into tools: %s", tools)
	}
	reply, sent := f.router.SubmitToolCall(context.Background(), f.message(t, f.room, f.owner, "hidden"), commands.ToolCall{Feature: "probe", Command: "hidden"})
	if !sent || !strings.Contains(reply, "not available") {
		t.Fatalf("hidden command proposal was not rejected: sent=%t reply=%q", sent, reply)
	}
}

func TestToolSchemaIsCompactAndUsesHandcraftedMetadata(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	tools := append([]map[string]any(nil), f.model.toolLists[0]...)
	f.model.mu.Unlock()
	var show, change, ask map[string]any
	for _, tool := range tools {
		fn := tool["function"].(map[string]any)
		switch fn["name"] {
		case "probe_show":
			show = fn
		case "probe_change":
			change = fn
		case feature.ModelToolAskUser:
			ask = fn
		}
	}
	if show == nil || change == nil || ask == nil {
		t.Fatalf("expected probe_show, probe_change and ask_user tools: %#v", tools)
	}
	if show["description"] != "Show probe state" || change["description"] != "Change probe state" {
		t.Fatalf("handcrafted descriptions not used: %#v %#v", show, change)
	}
	for _, fn := range []map[string]any{show, change} {
		if _, exists := fn["parameters"]; exists {
			t.Fatalf("zero-argument tool carries a parameters object: %#v", fn)
		}
		if _, exists := fn["description"].(string); !exists {
			t.Fatalf("missing description: %#v", fn)
		}
	}
	encoded, _ := json.Marshal(tools)
	for _, forbidden := range []string{"Required.", "Optional.", "This changes state", "This is read-only", "additionalProperties", "Allowed values"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("schema contains boilerplate %q: %s", forbidden, encoded)
		}
	}
	// The legacy generated name prefix must not be sent.
	if strings.Contains(string(encoded), "butler_probe") {
		t.Fatalf("legacy generated tool name in schema: %s", encoded)
	}
}

func TestMultipleToolCallsAreRejectedWithFailureReply(t *testing.T) {
	response := fakeResponse{ToolCalls: []fakeToolCall{
		{Name: "probe_show", Arguments: "{}"},
		{Name: "probe_change", Arguments: "{}"},
	}}
	f := newAssistantFixture(t, response)
	f.process(t, f.room, f.owner, "do both")
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("multiple tool calls reply = %q, want %q", got, FailureReply)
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
	f := newAssistantFixture(t, tool("probe_change", map[string]string{}))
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
