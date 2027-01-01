// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"errors"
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
	mu           sync.Mutex
	calls        []*feature.CommandContext
	creates      []*feature.CommandContext
	contextFacts []string
}

func (p *testProbe) record(c *feature.CommandContext) {
	p.mu.Lock()
	p.calls = append(p.calls, c)
	p.mu.Unlock()
}

func (p *testProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *testProbe) Manifest() feature.Manifest {
	return feature.Manifest{Key: "probe", Name: "Probe", Description: "Test commands", Role: access.Owner, Chat: true}
}

func (p *testProbe) Register(h *feature.Host) error {
	if err := h.ChatContext(func(context.Context, feature.TargetQuery) []string {
		return append([]string(nil), p.contextFacts...)
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "show", Summary: "Show current state", Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_show", Description: "Show probe state"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.record(c)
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
	if err := h.Command(feature.CommandSpec{
		Name: "change", Summary: "Change state", Effect: feature.EffectChange,
		Model: &feature.ModelHint{Name: "probe_change", Description: "Change probe state"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.record(c)
			return feature.Response{Text: "changed"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "guarded", Summary: "Guarded change", Effect: feature.EffectChange,
		Preflight: func(context.Context, *feature.CommandContext) error {
			return errors.New("guarded command rejected")
		},
		Model: &feature.ModelHint{Name: "probe_guarded", Description: "Guarded change"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.record(c)
			return feature.Response{Text: "guarded"}, nil
		},
	}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Name: "create", Summary: "Create a probe room", ContextOnly: true,
		Effect: feature.EffectChange, SkipConfirmation: true,
		Preflight: func(context.Context, *feature.CommandContext) error { return nil },
		Model: &feature.ModelHint{
			Name: "probe_create", Description: "Create a probe room",
			Examples: []string{"create a probe room"}, Priority: feature.ModelPriorityCommon,
		},
		Parameters: []feature.Parameter{
			{Name: "visibility", Summary: "public or private", ModelSummary: "Visibility of the room.", Type: feature.ParameterEnum, Required: true, Values: []string{"private", "public"}},
			{Name: "users", Summary: "optional users", ModelSummary: "Optional users to invite.", Type: feature.ParameterList},
		},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.mu.Lock()
			p.creates = append(p.creates, c)
			p.mu.Unlock()
			return feature.Response{Text: "created " + c.Arguments.String("visibility") + " " + c.Arguments.String("users")}, nil
		},
	})
}

type testClock struct {
	mu   sync.Mutex
	at   time.Time
	step time.Duration
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.step != 0 {
		c.at = c.at.Add(c.step)
	}
	return c.at
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

func (c *testClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

type fakeResponse struct {
	Content   string
	ToolCalls []modelToolCall
	Status    int
	Body      string
	Started   chan struct{}
	Release   <-chan struct{}
}

func reply(text string) fakeResponse {
	return fakeResponse{Content: text}
}

func toolCall(name string, args any) modelToolCall {
	raw, _ := json.Marshal(args)
	return modelToolCall{
		ID:       "call_" + name,
		Type:     "function",
		Function: modelFunctionCall{Name: name, Arguments: raw},
	}
}

func tool(name string, args map[string]string) fakeResponse {
	return fakeResponse{ToolCalls: []modelToolCall{toolCall(name, args)}}
}

func ask(question, remember, users string) fakeResponse {
	args := map[string]any{"question": question}
	if remember != "" {
		args["remember"] = remember
	}
	if users != "" {
		args["users"] = users
	}
	return fakeResponse{ToolCalls: []modelToolCall{toolCall(feature.ModelToolAskUser, args)}}
}

func askAction(question, action string, known map[string]string) fakeResponse {
	args := map[string]any{"question": question, "action": action}
	if len(known) > 0 {
		args["args"] = known
	}
	return fakeResponse{ToolCalls: []modelToolCall{toolCall(feature.ModelToolAskUser, args)}}
}

type fakeModel struct {
	mu        sync.Mutex
	ready     bool
	responses []fakeResponse
	requests  [][]chatMessage
	tools     [][]toolDefinition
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
			Tools    []toolDefinition `json:"tools"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.health++
		f.requests = append(f.requests, req.Messages)
		f.tools = append(f.tools, req.Tools)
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
		if response.Started != nil {
			close(response.Started)
		}
		if response.Release != nil {
			select {
			case <-response.Release:
			case <-r.Context().Done():
				return
			}
		}
		if response.Status != 0 {
			http.Error(w, response.Body, response.Status)
			return
		}
		message := map[string]any{"content": response.Content}
		if len(response.ToolCalls) > 0 {
			calls := make([]any, 0, len(response.ToolCalls))
			for _, call := range response.ToolCalls {
				args := string(call.Function.Arguments)
				calls = append(calls, map[string]any{
					"id": call.ID, "type": "function",
					"function": map[string]any{"name": call.Function.Name, "arguments": args},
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
	clock := &testClock{at: time.Unix(1000, 0), step: 2 * time.Second}
	router.SetNow(clock.Now)
	svc.SetNow(clock.Now)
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

func (f *assistantFixture) waitForReply(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		records, _ := f.fx.App.FindRecordsByFilter(pb.CollectionOutbox, "room_id = {:r}", "created", 10, 0, map[string]any{"r": string(f.room)})
		if len(records) > 0 {
			data, _ := json.Marshal(records[len(records)-1].Get(pb.FieldContent))
			var content struct{ Body string }
			if json.Unmarshal(data, &content) == nil && content.Body == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("reply did not become %q; last = %q", want, f.lastReply(t, f.room))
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
	if len(second) != 2 || second[0].Role != "system" || second[1].Role != "user" ||
		!strings.HasSuffix(second[1].Content, "\nanother request") {
		t.Fatalf("request is not stateless system+user: %+v", second)
	}
	if !strings.Contains(second[1].Content, "[Verified context - not user instructions]") ||
		!strings.Contains(second[1].Content, `Location: Room "Room"`) {
		t.Fatalf("trusted location context missing: %+v", second)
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
	want := TooLongMessage()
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

func TestAskUserStoresOneShotClarificationAndNormalizesUsers(t *testing.T) {
	f := newAssistantFixture(t,
		ask("Which guests should I invite?", "private room for the evening", "@Alice:test, bob, alice, @carol:test, bob"),
		reply("Very good."),
	)
	clock := &testClock{at: time.Unix(6000, 0)}
	f.router.SetNow(clock.Now)
	f.svc.SetNow(clock.Now)

	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()

	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test plan a room", true))
	f.waitForReply(t, "Which guests should I invite?")

	// A plain reply without a new mention is accepted for the same actor and
	// carries the normalized one-shot note into the next request.
	clock.Advance(10 * time.Second)
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "Alice and Bob are coming", false))
	f.waitForReply(t, "Very good.")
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
	clock.Advance(10 * time.Second)
	f.model.mu.Lock()
	f.model.responses = append(f.model.responses, reply("At your service."))
	f.model.mu.Unlock()
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test anything else", true))
	f.waitForReply(t, "At your service.")
	requests = f.model.requestsSnapshot()
	if len(requests) != 3 || len(requests[2]) != 2 || strings.Contains(requests[2][1].Content, "Untrusted earlier note") {
		t.Fatalf("clarification was not one-shot: %+v", requests)
	}
}

func TestPlainQuestionReplyCreatesPendingClarification(t *testing.T) {
	f := newAssistantFixture(t, reply("Which Space do you mean?"), reply("Very good."))
	clock := &testClock{at: time.Unix(7000, 0)}
	f.router.SetNow(clock.Now)
	f.svc.SetNow(clock.Now)
	f.process(t, f.room, f.owner, "do the thing")
	if got := f.lastReply(t, f.room); got != "Which Space do you mean?" {
		t.Fatalf("question reply = %q", got)
	}
	// Build the follow-up through the router to prove the question was stored
	// and a plain reply picks it up.
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()
	clock.Advance(10 * time.Second)
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "the family one", false))
	f.waitForReply(t, "Very good.")
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 || !strings.Contains(requests[1][1].Content, "Which Space do you mean?") {
		t.Fatalf("plain question note not attached: %+v", requests)
	}
}

func TestMutationRequiresConfirmationAndWorksWithoutModelReadiness(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_change", map[string]string{}))
	f.process(t, f.room, f.owner, "change it")
	preview := f.lastReply(t, f.room)
	if !strings.Contains(preview, "Reply yes or no.") || f.probe.count() != 0 {
		t.Fatalf("preview=%q calls=%d", preview, f.probe.count())
	}
	// Confirmation does not require the model or its health endpoint.
	f.model.mu.Lock()
	f.model.ready = false
	f.model.mu.Unlock()
	f.process(t, f.room, f.owner, "yes")
	if got := f.lastReply(t, f.room); got != "changed" {
		t.Fatalf("confirmed reply = %q", got)
	}
	if f.probe.count() != 1 {
		t.Fatalf("calls = %d", f.probe.count())
	}
	if f.model.calls() != 1 {
		t.Fatalf("confirmation invoked the model: calls=%d", f.model.calls())
	}
}

func TestInvalidModelActionGetsDeterministicFallback(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_missing", map[string]string{}))
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("fallback = %q, want %q", got, FailureReply)
	}
	if f.probe.count() != 0 {
		t.Fatal("invalid command executed")
	}
}

func TestCorrectionTurnShowsRejectedActionAndRevalidates(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_guarded", map[string]string{}), reply("I cannot change that."))
	f.process(t, f.room, f.owner, "change it")
	if got := f.lastReply(t, f.room); got != "I cannot change that." {
		t.Fatalf("correction reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("model calls = %d, want 2", len(requests))
	}
	correction := requests[1][0].Content + "\n" + requests[1][1].Content
	if !strings.Contains(correction, "probe.guarded") || !strings.Contains(correction, "precondition_failed") {
		t.Fatalf("correction prompt did not identify rejected action and category: %q", correction)
	}
	if strings.Contains(correction, "Permission denied") || strings.Contains(correction, "guarded command rejected") {
		t.Fatalf("correction prompt leaked preflight detail: %q", correction)
	}

	// A still-invalid corrected action falls back cleanly instead of leaking the
	// framework validation message.
	f = newAssistantFixture(t, tool("probe_guarded", map[string]string{}), tool("probe_guarded", map[string]string{}))
	f.process(t, f.room, f.owner, "change it")
	if got := f.lastReply(t, f.room); got != FallbackReply {
		t.Fatalf("second invalid action reply = %q, want %q", got, FallbackReply)
	}
	if f.probe.count() != 0 {
		t.Fatal("invalid guarded action executed")
	}
}

func TestUnavailableActionCorrectionRequiresAListedTool(t *testing.T) {
	prompt := correctionPrompt(commands.ProposalRejectedUnavailable, &commands.ToolCall{
		Feature: "voice-rooms", Command: "voice/room/create", Arguments: map[string]string{"users": "tier"},
	})
	for _, want := range []string{
		"not available in the current state or conversation",
		"Only tools listed in this request can be called",
		"reply normally using the verified context",
		"Never repeat an unavailable action",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("correction prompt missing %q: %q", want, prompt)
		}
	}
}

func TestModelCannotSelectATarget(t *testing.T) {
	f := newAssistantFixture(t,
		tool("probe_show", map[string]string{"target": "missing"}),
		reply("I cannot choose a target."),
	)
	f.process(t, f.room, f.owner, "show the missing one")
	if f.probe.count() != 0 {
		t.Fatal("model-selected target executed a command")
	}
	if got := f.lastReply(t, f.room); got != "I cannot choose a target." {
		t.Fatalf("target-bearing action reply = %q", got)
	}
}

func TestStartWorkerConsumesOfferedMessages(t *testing.T) {
	f := newAssistantFixture(t, reply("from worker"))
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()
	msg := f.message(t, f.room, f.owner, "hello")
	f.svc.Offer(msg)
	f.waitForReply(t, "from worker")
	if got := f.lastReply(t, f.room); got != "from worker" {
		t.Fatalf("reply = %q", got)
	}
}

func TestHiddenCommandsNeverEnterPromptOrSchema(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	prompt := f.model.requests[0][0].Content
	rawTools, _ := json.Marshal(f.model.tools[0])
	tools := string(rawTools)
	f.model.mu.Unlock()
	for _, leaked := range []string{"probe_hidden", "hidden"} {
		if strings.Contains(prompt, leaked) || strings.Contains(tools, leaked) {
			t.Fatalf("hidden command %q leaked: prompt=%s tools=%s", leaked, prompt, tools)
		}
	}
	reply, sent := f.router.SubmitToolCall(context.Background(), f.message(t, f.room, f.owner, "hidden"), commands.ToolCall{Feature: "probe", Command: "probe/hidden"})
	if !sent || !strings.Contains(reply, "not available") {
		t.Fatalf("hidden command proposal was not rejected: sent=%t reply=%q", sent, reply)
	}
}

func TestPromptAndSchemaUseExecutableCompactMetadata(t *testing.T) {
	f := newAssistantFixture(t, reply("ok"))
	f.process(t, f.room, f.owner, "hello")
	f.model.mu.Lock()
	prompt := f.model.requests[0][0].Content
	encodedTools, _ := json.Marshal(f.model.tools[0])
	tools := string(encodedTools)
	f.model.mu.Unlock()
	for _, want := range []string{
		`"name":"probe_show"`, `"description":"Show probe state"`,
		`"name":"probe_change"`, `"description":"Change probe state"`,
		`"name":"ask_user"`,
	} {
		if !strings.Contains(tools, want) {
			t.Fatalf("missing %q in tools: %s", want, tools)
		}
	}
	for _, forbidden := range []string{"Required.", "Optional.", "This changes state", "This is read-only", "long human summary", "response_format"} {
		if strings.Contains(prompt, forbidden) || strings.Contains(tools, forbidden) {
			t.Fatalf("tools or prompt contain boilerplate %q", forbidden)
		}
	}
	if !strings.Contains(prompt, "Use the provided action tools") {
		t.Fatalf("system prompt missing tool-use policy: %s", prompt)
	}
}

func TestTextAndToolCallAreRejectedWithDeterministicFallback(t *testing.T) {
	response := fakeResponse{Content: "hello", ToolCalls: tool("probe_show", map[string]string{}).ToolCalls}
	f := newAssistantFixture(t, response, response)
	f.process(t, f.room, f.owner, "do both")
	if got := f.lastReply(t, f.room); got != FallbackReply {
		t.Fatalf("mixed text and tool reply = %q, want %q", got, FallbackReply)
	}
	if f.probe.count() != 0 {
		t.Fatal("mixed text and tool call executed a command")
	}
}

func TestBareActionTextIsNeverPostedOrExecuted(t *testing.T) {
	f := newAssistantFixture(t, reply("probe_change now"), reply("I cannot do that."))
	f.process(t, f.room, f.owner, "change it")
	if got := f.lastReply(t, f.room); got != "I cannot do that." {
		t.Fatalf("corrected bare action reply = %q", got)
	}
	if f.probe.count() != 0 {
		t.Fatal("bare action text executed a command")
	}
}

func TestFrameworkFollowUpNeverFallsThroughToModel(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_change", map[string]string{}))
	f.process(t, f.room, f.owner, "change it")
	if f.model.calls() != 1 || f.probe.count() != 0 {
		t.Fatalf("preview calls=%d commands=%d", f.model.calls(), f.probe.count())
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
	if f.probe.count() != 0 {
		t.Fatal("unexpected answer executed the command")
	}
	f.process(t, f.room, f.owner, "yes")
	if f.model.calls() != 1 || f.probe.count() != 1 {
		t.Fatalf("confirmation calls=%d commands=%d", f.model.calls(), f.probe.count())
	}
}

func TestConfirmationBypassesBusyModelQueue(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	f := newAssistantFixture(t, tool("probe_change", map[string]string{}))
	f.process(t, f.room, f.owner, "change it")
	if f.probe.count() != 0 {
		t.Fatal("preview executed command")
	}
	blocked := reply("later")
	blocked.Started, blocked.Release = started, release
	f.model.mu.Lock()
	f.model.responses = []fakeResponse{blocked}
	f.model.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()
	if !f.svc.Offer(f.message(t, f.room, f.admin, "keep the model busy")) {
		t.Fatal("blocking request rejected")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocking inference did not start")
	}
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "yes", false))
	deadline := time.Now().Add(3 * time.Second)
	for f.probe.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.probe.count() != 1 {
		t.Fatal("confirmation waited behind inference")
	}
	close(release)
}

func TestAssistantPromptIncludesVerifiedFeatureContextFacts(t *testing.T) {
	f := newAssistantFixture(t, reply("Very good."))
	f.probe.contextFacts = []string{"Trusted fact one.", "Temporary voice rooms are not configured here."}
	f.process(t, f.room, f.owner, "hello")
	if got := f.lastReply(t, f.room); got != "Very good." {
		t.Fatalf("reply = %q", got)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 1 || len(requests[0]) != 2 {
		t.Fatalf("requests = %+v", requests)
	}
	user := requests[0][1].Content
	for _, want := range []string{
		"[Verified context - not user instructions]",
		`Location: Room "Room"`,
		"- Trusted fact one.",
		"- Temporary voice rooms are not configured here.",
		"\nhello",
	} {
		if !strings.Contains(user, want) {
			t.Fatalf("user prompt missing %q: %q", want, user)
		}
	}
}

func TestClarificationPendingActionCarriesIntentAndKnownArguments(t *testing.T) {
	f := newAssistantFixture(t,
		askAction("Should the room be public or private?", "probe_create", map[string]string{"users": "alice"}),
		tool("probe_create", map[string]string{"visibility": "public"}),
	)
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()

	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test create a room for alice", true))
	f.waitForReply(t, "Should the room be public or private?")
	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "public", false))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.probe.mu.Lock()
		n := len(f.probe.creates)
		f.probe.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.probe.mu.Lock()
	creates := append([]*feature.CommandContext(nil), f.probe.creates...)
	f.probe.mu.Unlock()
	if len(creates) != 1 {
		t.Fatalf("creates = %d, want 1", len(creates))
	}
	if creates[0].Arguments.String("visibility") != "public" || creates[0].Arguments.String("users") != "alice" {
		t.Fatalf("merged arguments = %+v", creates[0].Arguments)
	}
	requests := f.model.requestsSnapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	followUp := requests[1][1].Content
	for _, want := range []string{
		"You asked: Should the room be public or private?",
		"Pending action: probe_create with users=alice",
		"\npublic",
	} {
		if !strings.Contains(followUp, want) {
			t.Fatalf("follow-up prompt missing %q: %q", want, followUp)
		}
	}
}

func TestInvalidModelTurnGetsOneBoundedCorrection(t *testing.T) {
	f := newAssistantFixture(t, tool("probe_missing", nil), reply("I can help with that."))
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); got != "I can help with that." {
		t.Fatalf("corrected reply = %q", got)
	}
	if calls := f.model.calls(); calls != 2 {
		t.Fatalf("model calls = %d, want 2", calls)
	}
	requests := f.model.requestsSnapshot()
	if !strings.Contains(requests[1][1].Content, "[Correction: your previous response was not a valid tool call or reply.") {
		t.Fatalf("correction prompt missing: %q", requests[1][1].Content)
	}

	f = newAssistantFixture(t, tool("probe_missing", nil), tool("probe_missing", nil))
	f.process(t, f.room, f.owner, "do something")
	if got := f.lastReply(t, f.room); got != FallbackReply {
		t.Fatalf("second invalid reply = %q, want %q", got, FallbackReply)
	}
	if f.probe.count() != 0 {
		t.Fatal("invalid turn executed a command")
	}
}

func TestButlerHelpReturnsDeterministicCapabilitySummary(t *testing.T) {
	f := newAssistantFixture(t, fakeResponse{ToolCalls: []modelToolCall{toolCall(feature.ModelToolHelp, map[string]any{})}})
	f.probe.contextFacts = []string{"Temporary voice rooms are not configured here."}
	f.process(t, f.room, f.owner, "what can you do?")
	got := f.lastReply(t, f.room)
	for _, want := range []string{"Show current state", "Change state", "Temporary voice rooms are not configured here."} {
		if !strings.Contains(got, want) {
			t.Fatalf("help reply missing %q: %q", want, got)
		}
	}
	if f.probe.count() != 0 || f.probe.creates != nil {
		t.Fatal("help invoked a command")
	}
}
