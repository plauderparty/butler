// SPDX-License-Identifier: GPL-3.0-or-later

// Package assistant is the optional local-model bridge for natural-language
// chat. It consumes only the framework-filtered capability view, turns
// untrusted model output into one typed command proposal, a short reply or a
// clarification question, and delegates validation, authorization, pending
// state and delivery to the command router.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/framework/work"
	"github.com/plauderparty/butler/internal/plaintext"
)

const (
	maxChatCharacters = 255
	maxReplyChars     = 512
	queueCapacity     = 16
	queuePerScope     = 2
	followUpCapacity  = 16
	jobTTL            = 2 * time.Minute

	maxRejectedActionChars = 200
)

var errPromptBudgetExceeded = errors.New("prompt exceeds configured context budget")

// User-facing assistant replies are deliberately short, formal and free of
// technical detail. Failures are only sent for requests admitted through the
// normal rate limits, so an actor cannot amplify errors into chat spam.
const (
	FailureReply  = "I'm afraid I couldn't complete that request."
	FallbackReply = "I'm afraid I can't help with that. Try !butler help."
)

type modelRequest struct {
	msg    command.ChatMessage
	status *requestStatus
}

type Service struct {
	router           *command.Router
	client           *modelClient
	queue            *work.FairQueue[*modelRequest]
	followUps        *work.FairQueue[command.ChatMessage]
	positions        sync.Mutex
	statusInterval   time.Duration
	promptBudgetByte int
	log              zerolog.Logger
	wg               sync.WaitGroup
	now              func() time.Time
}

// promptByteBudget converts the model context window into a conservative
// input byte budget. Byte-level BPE tokenizers cannot emit more tokens than
// input bytes, so bounding the serialized system and user content by bytes
// guarantees the request plus maxTokens fits the configured context.
func promptByteBudget(contextTokens, maxTokens int) int {
	budget := contextTokens - maxTokens - config.AssistantPromptReserveTokens
	if budget < 1 {
		return 0
	}
	return budget
}

func New(cfg config.Assistant, router *command.Router, log zerolog.Logger) *Service {
	return &Service{
		router: router, client: newModelClient(cfg),
		queue:            work.NewFairQueue[*modelRequest](queueCapacity, queuePerScope),
		followUps:        work.NewFairQueue[command.ChatMessage](followUpCapacity, queuePerScope),
		statusInterval:   statusUpdateInterval,
		promptBudgetByte: promptByteBudget(cfg.ContextTokens, cfg.MaxTokens),
		log:              log.With().Str("component", "assistant").Logger(), now: time.Now,
	}
}

// SetNow controls request expiry in tests.
func (s *Service) SetNow(fn func() time.Time) { s.now = fn }

// Start runs one serialized inference worker and one lightweight worker for
// framework confirmations. Confirmation replies never invoke the model; they
// bypass the AI queue so a long generation cannot block them. Offer never
// blocks Matrix processing.
func (s *Service) Start(ctx context.Context) {
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		for {
			ticket, ok := s.queue.TakeTicket(ctx)
			if !ok {
				for _, waiting := range s.queue.Drain() {
					if req := waiting.Item(); req != nil && req.status != nil {
						<-req.status.Ready()
						req.status.Close()
					}
				}
				return
			}
			req := ticket.Item()
			s.refreshPositions()
			status := req.status
			<-status.Ready()
			if s.now().Sub(req.msg.Received) > jobTTL {
				if req.msg.Clarification != nil {
					s.router.RestoreChatClarification(req.msg)
				}
				status.Close()
				s.log.Debug().Str("room_id", string(req.msg.RoomID)).Msg("assistant request expired in queue")
				continue
			}
			status.SetRunning()
			<-status.Ready()
			runCtx := status.Bind(ctx)
			s.process(runCtx, req.msg)
			status.Close()
		}
	}()
	go func() {
		defer s.wg.Done()
		for {
			msg, ok := s.followUps.Take(ctx)
			if !ok {
				return
			}
			s.process(ctx, msg)
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

// Offer queues a model-bound message without blocking Matrix processing.
// Every accepted request waits for the single inference worker, including an
// answer to an assistant question. Framework target/confirmation replies take
// the separate immediate lane and never show an AI waiting message.
func (s *Service) Offer(msg command.ChatMessage) bool {
	key := string(msg.RoomID) + "\x00" + string(msg.Actor)
	if msg.FollowUp {
		return s.followUps.Offer(key, msg)
	}
	status := newRequestStatus(s.router, msg, waitingText(), s.statusInterval)
	req := &modelRequest{msg: msg, status: status}
	ticket, ok := s.queue.OfferTicket(key, req)
	if !ok {
		s.log.Warn().Str("room_id", string(msg.RoomID)).Msg("assistant queue full; dropping chat message")
		return false
	}
	status.SetAhead(s.queue.Ahead(ticket))
	status.Start()
	s.refreshPositions()
	return true
}

// refreshPositions publishes exact scheduler positions after a queue change.
// The lock keeps snapshots in order even when offers and starts race.
func (s *Service) refreshPositions() {
	s.positions.Lock()
	defer s.positions.Unlock()
	for ahead, ticket := range s.queue.Snapshot() {
		req := ticket.Item()
		if req != nil && req.status != nil {
			req.status.SetAhead(ahead)
		}
	}
}

func (s *Service) process(ctx context.Context, msg command.ChatMessage) {
	// Pending target and confirmation replies are settled by the framework
	// before any model readiness, length or capability checks. They never
	// spend inference and remain available even when the model is offline.
	// Clarification replies already carry their one-shot note and invoke the
	// model through the normal queue.
	if msg.Clarification == nil && s.router.HandleChatFollowUp(ctx, msg) {
		return
	}
	if !s.router.ChatActorAllowed(ctx, msg.RoomID, msg.Actor, msg.IsDM) {
		return
	}
	if !s.client.Ready(ctx) {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant model not ready; replying with failure")
		s.fail(ctx, msg)
		return
	}
	view := s.router.ChatView(ctx, msg)
	if len(view.Commands) == 0 {
		return
	}
	if msg.Length > maxChatCharacters {
		_, _ = s.router.SendChatText(ctx, msg.Event, TooLongMessage())
		return
	}
	catalog, err := buildTurnCatalog(view)
	if err != nil {
		s.log.Warn().Err(err).Msg("failed to build assistant action catalog")
		s.fail(ctx, msg)
		return
	}
	turn, err := s.completeTurn(ctx, msg, catalog, catalog.prompt)
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; replying with failure")
		s.fail(ctx, msg)
		return
	}
	if turn.Action != nil && !s.router.ValidateToolProposal(ctx, msg, *turn.Action) {
		// One bounded correction turn: show only the model's own rejected
		// action, never target or permission internals. The correction result
		// is validated again before it can reach the execution boundary.
		correction := catalog.prompt + "\nCorrection: your previous proposed action was not valid in this conversation and was rejected."
		if summary := rejectedActionSummary(turn.Action); summary != "" {
			correction += " You proposed: " + summary + "."
		}
		correction += " Choose another available action or reply using the same JSON protocol."
		turn, err = s.completeTurn(ctx, msg, catalog, correction)
		if err != nil {
			s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant correction inference failed; replying with failure")
			s.fail(ctx, msg)
			return
		}
		if turn.Action != nil && !s.router.ValidateToolProposal(ctx, msg, *turn.Action) {
			s.fallback(ctx, msg)
			return
		}
	}
	if turn.Action != nil {
		s.router.SubmitToolCall(ctx, msg, *turn.Action)
		return
	}
	if turn.Ask != nil {
		s.askUser(ctx, msg, turn.Ask)
		return
	}
	replyText := cleanReply(turn.Reply)
	if replyText == "" {
		s.fallback(ctx, msg)
		return
	}
	if endsWithQuestion(replyText) {
		if !s.router.AskChatQuestion(ctx, msg, replyText, "", "") {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question could not be sent")
		}
		return
	}
	s.router.SendChatText(ctx, msg.Event, replyText)
}

func (s *Service) completeTurn(ctx context.Context, msg command.ChatMessage, catalog turnCatalog, prompt string) (parsedTurn, error) {
	messages, err := s.messages(msg, prompt)
	if err != nil {
		return parsedTurn{}, err
	}
	content, err := s.client.Complete(ctx, messages, catalog.schema)
	if err != nil {
		return parsedTurn{}, err
	}
	return parseModelTurn(content, catalog)
}

func rejectedActionSummary(call *command.ToolCall) string {
	if call == nil {
		return ""
	}
	raw, err := json.Marshal(struct {
		Action    string            `json:"action"`
		Arguments map[string]string `json:"args,omitempty"`
	}{Action: strings.ReplaceAll(call.Command, "/", "."), Arguments: call.Arguments})
	if err != nil {
		return ""
	}
	return plaintext.Normalize(string(raw), maxRejectedActionChars)
}

func (s *Service) askUser(ctx context.Context, msg command.ChatMessage, ask *command.Clarification) {
	question := plaintext.Normalize(ask.Question, command.MaxClarificationQuestionChars)
	if question == "" {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question was empty")
		s.fail(ctx, msg)
		return
	}
	if !s.router.AskChatQuestion(ctx, msg, question, ask.Remember, ask.Users) {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question could not be sent")
	}
}

// TooLongMessage is the single user-facing response for an over-limit chat
// message.
func TooLongMessage() string {
	return fmt.Sprintf("I'm afraid that message is too long (limit %d characters).", maxChatCharacters)
}

func (s *Service) fail(ctx context.Context, msg command.ChatMessage) {
	_, _ = s.router.SendChatText(ctx, msg.Event, FailureReply)
}

func (s *Service) fallback(ctx context.Context, msg command.ChatMessage) {
	_, _ = s.router.SendChatText(ctx, msg.Event, FallbackReply)
}

// messages builds a stateless, two-message request. The only optional context
// is the one-shot note attached to a reply to the assistant's own question.
// The serialized messages are bounded against the configured context budget;
// an oversized clarification note is truncated instead of failing the report,
// while an oversized system/user prompt fails closed before inference.
func (s *Service) messages(msg command.ChatMessage, system string) ([]chatMessage, error) {
	budget := s.promptBudgetByte
	if budget <= 0 || len(system) > budget {
		return nil, errPromptBudgetExceeded
	}
	remaining := budget - len(system)
	if len(msg.Body) > remaining {
		return nil, errPromptBudgetExceeded
	}
	content := msg.Body
	if msg.Clarification != nil {
		noteLimit := remaining - len(content) - 1
		if note := clarificationNoteWithin(msg.Clarification, noteLimit); note != "" {
			content = note + "\n" + content
		}
	}
	return []chatMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: content},
	}, nil
}

const (
	clarificationNotePrefix = "[Untrusted earlier note: "
	clarificationNoteSuffix = "]"
)

func clarificationNoteWithin(c *command.Clarification, limit int) string {
	body := strings.Join(clarificationParts(c), " | ")
	if body == "" || limit <= 0 {
		return ""
	}
	note := clarificationNotePrefix + body + clarificationNoteSuffix
	if len(note) <= limit {
		return note
	}
	bodyLimit := limit - len(clarificationNotePrefix) - len(clarificationNoteSuffix)
	if bodyLimit <= 0 {
		return ""
	}
	body = strings.TrimSpace(truncateUTF8Bytes(body, bodyLimit))
	if body == "" {
		return ""
	}
	return clarificationNotePrefix + body + clarificationNoteSuffix
}

func truncateUTF8Bytes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func clarificationParts(c *command.Clarification) []string {
	if c == nil {
		return nil
	}
	parts := make([]string, 0, 3)
	if c.Question != "" {
		parts = append(parts, "You asked: "+c.Question)
	}
	if c.Remember != "" {
		parts = append(parts, "Remember: "+c.Remember)
	}
	if c.Users != "" {
		parts = append(parts, "Usernames: "+c.Users)
	}
	return parts
}

func clarificationNote(c *command.Clarification) string {
	parts := clarificationParts(c)
	if len(parts) == 0 {
		return ""
	}
	return clarificationNotePrefix + strings.Join(parts, " | ") + clarificationNoteSuffix
}

func endsWithQuestion(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasSuffix(text, "?") || strings.HasSuffix(text, "？")
}

func cleanReply(text string) string {
	return plaintext.Normalize(text, maxReplyChars)
}
