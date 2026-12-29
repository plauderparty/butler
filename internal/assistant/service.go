// SPDX-License-Identifier: GPL-3.0-or-later

// Package assistant is the optional local-model bridge for natural-language
// chat. It consumes only the framework-filtered capability view, turns
// untrusted model output into one typed command proposal, a short reply or a
// clarification question, and delegates validation, authorization, pending
// state and delivery to the command router.
package assistant

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/framework/work"
)

const (
	maxChatCharacters = 255
	maxReplyChars     = 512
	queueCapacity     = 64
	queuePerScope     = 2
	jobTTL            = 30 * time.Second
	requestCooldown   = 5 * time.Second
)

// User-facing assistant replies are deliberately short, formal and free of
// technical detail. Failures are only sent for requests admitted through the
// normal rate limits, so an actor cannot amplify errors into chat spam.
const (
	FailureReply  = "I'm afraid I couldn't complete that request."
	FallbackReply = "I'm afraid I can't help with that. Try !butler help."
)

type Service struct {
	router   *command.Router
	client   *modelClient
	queue    *work.FairQueue[command.ChatMessage]
	requests *work.CooldownGate
	log      zerolog.Logger
	wg       sync.WaitGroup
	now      func() time.Time
}

func New(cfg config.Assistant, router *command.Router, log zerolog.Logger) *Service {
	return &Service{
		router: router, client: newModelClient(cfg),
		queue:    work.NewFairQueue[command.ChatMessage](queueCapacity, queuePerScope),
		requests: work.NewCooldownGate(requestCooldown, 2048),
		log:      log.With().Str("component", "assistant").Logger(), now: time.Now,
	}
}

// SetNow controls expiry and per-actor request admission in tests.
func (s *Service) SetNow(fn func() time.Time) {
	s.now = fn
	s.requests.SetNow(fn)
}

// Start runs the single worker matching llama.cpp's single inference slot.
// Offer never blocks Matrix processing.
func (s *Service) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			msg, ok := s.queue.Take(ctx)
			if !ok {
				return
			}
			if s.now().Sub(msg.Received) > jobTTL {
				if !msg.FollowUp {
					s.requests.Finish(string(msg.Actor))
				}
				s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant request expired in queue")
				continue
			}
			func() {
				if !msg.FollowUp {
					defer s.requests.Finish(string(msg.Actor))
				}
				s.process(ctx, msg)
			}()
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

// Offer queues an eligible message without blocking Matrix processing. A
// normal model request is admitted only when the actor has no request running
// and their cooldown has elapsed. Framework follow-ups (target choice or
// confirmation) never call the model and bypass the AI-request cooldown.
// Clarification replies call the model and remain subject to it.
func (s *Service) Offer(msg command.ChatMessage) bool {
	key := string(msg.RoomID) + "\x00" + string(msg.Actor)
	if !msg.FollowUp {
		if !s.requests.TryStart(string(msg.Actor)) {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Str("actor", string(msg.Actor)).Msg("assistant request suppressed by per-user cooldown")
			return false
		}
	}
	if !s.queue.Offer(key, msg) {
		if !msg.FollowUp {
			s.requests.Finish(string(msg.Actor))
		}
		s.log.Warn().Str("room_id", string(msg.RoomID)).Msg("assistant queue full; dropping chat message")
		return false
	}
	return true
}

func (s *Service) process(ctx context.Context, msg command.ChatMessage) {
	// Pending target and confirmation replies are settled by the framework
	// before any model readiness, length or capability checks. They never
	// spend inference and remain available even when the model is offline.
	// Clarification replies already carry their one-shot note and invoke the
	// model through the normal admission gate.
	if msg.Clarification == nil && s.router.HandleChatFollowUp(ctx, msg) {
		return
	}
	if !s.router.ChatActorAllowed(msg.RoomID, msg.Actor, msg.IsDM) {
		return
	}
	if !s.client.Ready(ctx) {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant model not ready; replying with failure")
		s.fail(ctx, msg)
		return
	}
	view := s.router.ChatView(msg)
	if len(view.Commands) == 0 {
		return
	}
	count := msg.Length
	if count > maxChatCharacters {
		_, _ = s.router.SendChatText(ctx, msg.Event, TooLongMessage(count))
		return
	}
	tools, err := buildTools(view)
	if err != nil {
		s.log.Warn().Err(err).Msg("failed to build assistant tools")
		s.fail(ctx, msg)
		return
	}
	completion, err := s.client.Complete(ctx, s.messages(msg), tools.definitions)
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; replying with failure")
		s.fail(ctx, msg)
		return
	}
	if completion.Call != nil {
		if completion.Call.Name == framework.ModelToolAskUser {
			s.askUser(ctx, msg, completion.Call.Arguments)
			return
		}
		selected, ok := tools.byName[completion.Call.Name]
		if !ok {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant selected an unknown tool")
			s.fallback(ctx, msg)
			return
		}
		s.router.SubmitToolCall(ctx, msg, command.ToolCall{
			Feature: selected.Feature, Command: selected.Command,
			Arguments: completion.Call.Arguments,
		})
		return
	}
	replyText := cleanReply(completion.Reply)
	if replyText == "" {
		s.fallback(ctx, msg)
		return
	}
	if endsWithQuestion(replyText) {
		if _, sent := s.router.AskChatQuestion(ctx, msg, replyText, "", ""); !sent {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question could not be sent")
		}
		return
	}
	s.router.SendChatText(ctx, msg.Event, replyText)
}

func (s *Service) askUser(ctx context.Context, msg command.ChatMessage, args map[string]string) {
	for key := range args {
		if key != "question" && key != "remember" && key != "users" {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question used an unknown argument")
			s.fail(ctx, msg)
			return
		}
	}
	question := cleanQuestion(args["question"])
	if question == "" {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question was empty")
		s.fail(ctx, msg)
		return
	}
	if _, sent := s.router.AskChatQuestion(ctx, msg, question, args["remember"], args["users"]); !sent {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant question could not be sent")
	}
}

// TooLongMessage is the single user-facing response for an over-limit chat
// message. It is only sent while the assistant is enabled and ready.
func TooLongMessage(count int) string {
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
func (s *Service) messages(msg command.ChatMessage) []chatMessage {
	content := msg.Body
	if note := clarificationNote(msg.Clarification); note != "" {
		content = note + "\n" + content
	}
	return []chatMessage{
		{Role: "system", Content: buildSystemPrompt()},
		{Role: "user", Content: content},
	}
}

func clarificationNote(c *command.Clarification) string {
	if c == nil {
		return ""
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
	if len(parts) == 0 {
		return ""
	}
	return "[Untrusted earlier note: " + strings.Join(parts, " | ") + "]"
}

func endsWithQuestion(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasSuffix(text, "?") || strings.HasSuffix(text, "？")
}

func cleanReply(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, maxReplyChars)
}

func truncateRunes(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	return string(r[:limit])
}
