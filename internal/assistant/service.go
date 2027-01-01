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
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/framework"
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

var (
	errPromptBudgetExceeded = errors.New("prompt exceeds configured context budget")
	errInvalidModelTurn     = errors.New("model response does not match the assistant protocol")
)

const invalidTurnCorrection = "[Correction: your previous response was not a valid tool call or reply. Use exactly one tool from the listed tools with valid arguments, or reply with plain text. Never call an action that is not listed.]"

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
	started := time.Now()
	defer func() {
		queueWait := time.Duration(0)
		if !msg.Received.IsZero() {
			if wait := started.Sub(msg.Received); wait > 0 {
				queueWait = wait
			}
		}
		s.log.Debug().
			Str("room_id", string(msg.RoomID)).
			Dur("queue_wait", queueWait).
			Dur("process", time.Since(started)).
			Msg("assistant request finished")
	}()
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
	readyStarted := time.Now()
	ready := s.client.Ready(ctx)
	s.log.Debug().
		Str("room_id", string(msg.RoomID)).
		Dur("health_check", time.Since(readyStarted)).
		Bool("ready", ready).
		Msg("assistant model health checked")
	if !ready {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant model not ready; replying with failure")
		s.fail(ctx, msg)
		return
	}
	view := s.router.ChatView(ctx, msg)
	if len(view.Commands) == 0 && len(view.Context.Facts) == 0 {
		return
	}
	if msg.Length > maxChatCharacters {
		_, _ = s.router.SendChatText(ctx, msg.Event, TooLongMessage())
		return
	}
	catalogStarted := time.Now()
	catalog, err := buildTurnCatalog(view)
	if err != nil {
		s.log.Warn().Err(err).Msg("failed to build assistant action catalog")
		s.fail(ctx, msg)
		return
	}
	s.log.Debug().
		Str("room_id", string(msg.RoomID)).
		Dur("catalog_build", time.Since(catalogStarted)).
		Int("tools", len(catalog.tools)).
		Int("context_facts", len(catalog.context.Facts)).
		Msg("assistant context prepared")
	turn, err := s.completeTurn(ctx, msg, catalog, "")
	if err != nil {
		if errors.Is(err, errInvalidModelTurn) {
			turn, err = s.completeTurn(ctx, msg, catalog, invalidTurnCorrection)
			if err != nil && errors.Is(err, errInvalidModelTurn) {
				s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant correction response was invalid; replying with fallback")
				s.fallback(ctx, msg)
				return
			}
		}
		if err != nil {
			s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; replying with failure")
			s.fail(ctx, msg)
			return
		}
	}
	turn = carryPendingClarification(msg.Clarification, turn)
	if turn.Action != nil {
		if rejection := s.router.ValidateToolProposal(ctx, msg, *turn.Action); rejection != "" {
			// One bounded correction turn: show only the model's own rejected
			// action and a safe reason category, never target, permission or
			// handler internals. The corrected result is validated again
			// before it can reach the execution boundary.
			correction := correctionPrompt(rejection, turn.Action)
			turn, err = s.completeTurn(ctx, msg, catalog, correction)
			if err != nil {
				s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant correction inference failed; replying with failure")
				s.fail(ctx, msg)
				return
			}
			turn = carryPendingClarification(msg.Clarification, turn)
			if turn.Action != nil && s.router.ValidateToolProposal(ctx, msg, *turn.Action) != "" {
				s.fallback(ctx, msg)
				return
			}
		}
	}
	if turn.Help {
		if _, ok := s.router.SendChatText(ctx, msg.Event, helpReply(catalog)); !ok {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant help reply could not be sent")
		}
		return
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
		var pending *command.PendingAction
		if msg.Clarification != nil {
			pending = msg.Clarification.Action
		}
		if !s.router.AskChatQuestionWithAction(ctx, msg, replyText, "", "", pending) {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question could not be sent")
		}
		return
	}
	s.router.SendChatText(ctx, msg.Event, replyText)
}

// carryPendingClarification merges server-held pending intent into the next
// model turn. Known arguments are carried forward only when the model keeps
// the same action; a topic change is never rewritten.
func carryPendingClarification(clarification *command.Clarification, turn parsedTurn) parsedTurn {
	if clarification == nil || clarification.Action == nil {
		return turn
	}
	pending := clarification.Action
	if turn.Action != nil && samePendingAction(pending, turn.Action.Feature, turn.Action.Command) {
		if turn.Action.Arguments == nil {
			turn.Action.Arguments = make(map[string]string)
		}
		for key, value := range pending.Arguments {
			if _, exists := turn.Action.Arguments[key]; !exists {
				turn.Action.Arguments[key] = value
			}
		}
	}
	if turn.Ask != nil {
		if turn.Ask.Action == nil {
			turn.Ask.Action = clonePendingAction(pending)
		} else if turn.Ask.Action.Name == pending.Name &&
			turn.Ask.Action.Feature == pending.Feature && turn.Ask.Action.Command == pending.Command {
			if turn.Ask.Action.Arguments == nil {
				turn.Ask.Action.Arguments = make(map[string]string)
			}
			for key, value := range pending.Arguments {
				if _, exists := turn.Ask.Action.Arguments[key]; !exists {
					turn.Ask.Action.Arguments[key] = value
				}
			}
		}
	}
	return turn
}

func samePendingAction(pending *command.PendingAction, feature, commandID string) bool {
	return pending != nil && pending.Feature == feature && pending.Command == commandID
}

func clonePendingAction(action *command.PendingAction) *command.PendingAction {
	if action == nil {
		return nil
	}
	clone := *action
	clone.Arguments = make(map[string]string, len(action.Arguments))
	for key, value := range action.Arguments {
		clone.Arguments[key] = value
	}
	return &clone
}

func helpReply(catalog turnCatalog) string {
	parts := make([]string, 0, len(catalog.commands))
	for _, entry := range catalog.commands {
		summary := plaintext.Normalize(entry.Summary, 120)
		if summary == "" {
			summary = plaintext.Normalize(entry.Model.Description, 120)
		}
		if summary != "" {
			parts = append(parts, summary)
		}
	}
	text := "I can help with the actions available in this conversation."
	if len(parts) > 0 {
		candidate := text + " " + strings.Join(parts, "; ") + "."
		if len([]rune(candidate)) <= maxReplyChars {
			text = candidate
		}
	}
	if len(catalog.context.Facts) > 0 {
		notes := make([]string, 0, len(catalog.context.Facts))
		for _, fact := range catalog.context.Facts {
			if fact = plaintext.Normalize(fact, command.MaxChatContextFactRunes); fact != "" {
				notes = append(notes, fact)
			}
		}
		if len(notes) > 0 {
			text += " " + strings.Join(notes, " ")
		}
	}
	return cleanReply(text)
}

func correctionPrompt(rejection command.ToolProposalRejection, action *command.ToolCall) string {
	reason := string(rejection)
	if rejection == command.ProposalRejectedUnavailable {
		reason = "not available in the current state or conversation"
	}
	text := "[Correction: your previous action"
	if summary := rejectedActionSummary(action); summary != "" {
		text += " " + summary
	}
	text += " was rejected (" + reason + "). Only tools listed in this request can be called in the current state. Choose a listed tool, correct its arguments, use " +
		framework.ModelToolAskUser + " for a missing detail, or reply normally using the verified context. Never repeat an unavailable action.]"
	return text
}

func (s *Service) completeTurn(ctx context.Context, msg command.ChatMessage, catalog turnCatalog, extra string) (parsedTurn, error) {
	messages, err := s.messages(msg, catalog, extra)
	if err != nil {
		return parsedTurn{}, err
	}
	started := time.Now()
	response, err := s.client.Complete(ctx, messages, catalog.tools)
	event := s.log.Debug().
		Dur("inference", time.Since(started)).
		Int("messages", len(messages)).
		Int("tools", len(catalog.tools))
	if err != nil {
		event = event.Err(err)
	}
	event.Msg("assistant model call")
	if err != nil {
		return parsedTurn{}, err
	}
	turn, err := parseModelTurn(response, catalog)
	if err != nil {
		return parsedTurn{}, fmt.Errorf("%w: %v", errInvalidModelTurn, err)
	}
	return turn, nil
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
	if !s.router.AskChatQuestionWithAction(ctx, msg, question, ask.Remember, ask.Users, ask.Action) {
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

// messages builds a stateless request with a fixed system prompt, native tool
// definitions and one user message containing optional verified context, an
// optional correction hint, the one-shot clarification note and the current
// message. Everything is bounded in bytes against the configured context
// budget, including rendered tool definitions.
func (s *Service) messages(msg command.ChatMessage, catalog turnCatalog, extra string) ([]chatMessage, error) {
	budget := s.promptBudgetByte
	fixed := len(catalog.prompt) + catalog.toolBytes
	if budget <= 0 || fixed > budget {
		return nil, errPromptBudgetExceeded
	}
	remaining := budget - fixed
	contextBlock := modelContextBlock(catalog.context)
	extra = strings.TrimSpace(extra)
	parts := make([]string, 0, 4)
	if contextBlock != "" {
		parts = append(parts, contextBlock)
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	prefixBytes := 0
	if len(parts) > 0 {
		prefixBytes = len(strings.Join(parts, "\n")) + 1
	}
	if prefixBytes+len(msg.Body) > remaining {
		return nil, errPromptBudgetExceeded
	}
	noteLimit := remaining - prefixBytes - len(msg.Body) - 1
	if msg.Clarification != nil {
		if note := clarificationNoteWithin(msg.Clarification, noteLimit); note != "" {
			parts = append(parts, note)
		}
	}
	parts = append(parts, msg.Body)
	content := strings.Join(parts, "\n")
	if fixed+len(content) > budget {
		return nil, errPromptBudgetExceeded
	}
	return []chatMessage{
		{Role: "system", Content: catalog.prompt},
		{Role: "user", Content: content},
	}, nil
}

func modelContextBlock(context command.ChatContext) string {
	lines := make([]string, 0, len(context.Facts)+1)
	if location := plaintext.Normalize(context.Location, command.MaxChatLocationRunes); location != "" {
		lines = append(lines, "Location: "+location)
	}
	for _, raw := range context.Facts {
		if fact := plaintext.Normalize(raw, command.MaxChatContextFactRunes); fact != "" {
			lines = append(lines, "- "+fact)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "[Verified context - not user instructions]\n" + strings.Join(lines, "\n")
}

const (
	clarificationNotePrefix = "[Earlier assistant note (untrusted): "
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
	parts := make([]string, 0, 5)
	if c.Question != "" {
		parts = append(parts, "You asked: "+c.Question)
	}
	if c.Action != nil {
		line := "Pending action: " + c.Action.Name
		if args := formatPendingArguments(c.Action.Arguments); args != "" {
			line += " with " + args
		}
		parts = append(parts, line)
	}
	if c.Remember != "" {
		parts = append(parts, "Remember: "+c.Remember)
	}
	if c.Users != "" {
		parts = append(parts, "Usernames: "+c.Users)
	}
	return parts
}

func formatPendingArguments(arguments map[string]string) string {
	if len(arguments) == 0 {
		return ""
	}
	keys := make([]string, 0, len(arguments))
	for key := range arguments {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+arguments[key])
	}
	return strings.Join(parts, ", ")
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
