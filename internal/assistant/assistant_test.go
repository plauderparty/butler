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
	mu    sync.Mutex
	calls []*feature.CommandContext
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
	return h.Command(feature.CommandSpec{
		Name: "guarded", Summary: "Guarded change", Effect: feature.EffectChange,
		Preflight: func(context.Context, *feature.CommandContext) error {
			return errors.New("guarded command rejected")
		},
		Model: &feature.ModelHint{Name: "probe_guarded", Description: "Guarded change"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.record(c)
			return feature.Response{Text: "guarded"}, nil
		},
	})
}

type fakeResponse struct {
	Content string
	Status  int
	Body    string
	Started chan struct{}
	Release <-chan struct{}
}

func reply(text string) fakeResponse {
	raw, _ := json.Marshal(map[string]any{"say": text})
	return fakeResponse{Content: string(raw)}
}

func tool(name string, args map[string]string) fakeResponse {
	payload := map[string]any{"do": name}
	if len(args) > 0 {
		payload["args"] = args
	}
	raw, _ := json.Marshal(payload)
	return fakeResponse{Content: string(raw)}
}

func ask(question, remember, users string) fakeResponse {
	payload := map[string]any{"ask": question}
	if remember != "" {
		payload["remember"] = remember
	}
	if users != "" {
		payload["users"] = users
	}
	raw, _ := json.Marshal(payload)
	return fakeResponse{Content: string(raw)}
}

type fakeModel struct {
	mu        sync.Mutex
	ready     bool
	responses []fakeResponse
	requests  [][]chatMessage
	schemas   []map[string]any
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
			Messages       []chatMessage `json:"messages"`
			ResponseFormat struct {
				Type       string `json:"type"`
				JSONSchema struct {
					Schema map[string]any `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.health++
		f.requests = append(f.requests, req.Messages)
		f.schemas = append(f.schemas, req.ResponseFormat.JSONSchema.Schema)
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
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": response.Content}}},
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
	now := time.Unix(6000, 0)
	f.router.SetNow(func() time.Time { return now })
	f.svc.SetNow(func() time.Time { return now })

	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()

	f.router.HandleMatrixEvent(ctx, f.event(f.room, f.owner, "@butler:test plan a room", true))
	f.waitForReply(t, "Which guests should I invite?")

	// A plain reply without a new mention is accepted for the same actor and
	// carries the normalized one-shot note into the next request.
	now = now.Add(10 * time.Second)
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
	now = now.Add(10 * time.Second)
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
	if !strings.Contains(preview, "Reply yes to confirm") || f.probe.count() != 0 {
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
	correction := requests[1][0].Content
	if !strings.Contains(correction, "probe.guarded") {
		t.Fatalf("correction prompt did not identify rejected action: %q", correction)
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

func TestModelCannotSelectATarget(t *testing.T) {
	f := newAssistantFixture(t, fakeResponse{Content: `{"do":"probe_show","target":"missing"}`})
	f.process(t, f.room, f.owner, "show the missing one")
	if f.probe.count() != 0 {
		t.Fatal("model-selected target executed a command")
	}
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("target-bearing action reply = %q, want %q", got, FailureReply)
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
	prompt := fmt.Sprint(f.model.requests[0][0].Content)
	schema := fmt.Sprint(f.model.schemas[0])
	f.model.mu.Unlock()
	for _, leaked := range []string{"probe_hidden", "hidden"} {
		if strings.Contains(prompt, leaked) || strings.Contains(schema, leaked) {
			t.Fatalf("hidden command %q leaked: prompt=%s schema=%s", leaked, prompt, schema)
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
	encodedSchema, _ := json.Marshal(f.model.schemas[0])
	schema := string(encodedSchema)
	f.model.mu.Unlock()
	for _, want := range []string{
		"probe_show - Show probe state",
		"probe_change - Change probe state",
		`"const":"probe_show"`,
	} {
		if !strings.Contains(prompt+"\n"+schema, want) {
			t.Fatalf("missing %q in prompt/schema", want)
		}
	}
	for _, forbidden := range []string{"Required.", "Optional.", "This changes state", "This is read-only", "long human summary", `"tools"`} {
		if strings.Contains(prompt, forbidden) || strings.Contains(schema, forbidden) {
			t.Fatalf("schema or prompt contains boilerplate %q", forbidden)
		}
	}
	if strings.Contains(prompt, `"parameters"`) {
		t.Fatalf("JSON tool schema leaked into prompt: %s", prompt)
	}
	if _, ok := f.model.schemas[0]["oneOf"]; !ok {
		t.Fatalf("schema missing constrained branches: %#v", f.model.schemas[0])
	}
}

func TestMultipleModesAreRejectedWithFailureReply(t *testing.T) {
	response := fakeResponse{Content: `{"do":"probe_show","say":"hello"}`}
	f := newAssistantFixture(t, response)
	f.process(t, f.room, f.owner, "do both")
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("multiple modes reply = %q, want %q", got, FailureReply)
	}
	if f.probe.count() != 0 {
		t.Fatal("multiple modes executed commands")
	}
}

func TestBareActionTextIsNeverPostedOrExecuted(t *testing.T) {
	f := newAssistantFixture(t, reply("probe_change now"))
	f.process(t, f.room, f.owner, "change it")
	if got := f.lastReply(t, f.room); got != FailureReply {
		t.Fatalf("bare action reply = %q, want %q", got, FailureReply)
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
