// SPDX-License-Identifier: GPL-3.0-or-later

// Package assistant is the optional local-model bridge for natural-language
// chat. It consumes only the framework-filtered capability view, turns
// untrusted model output into one typed command proposal or a short reply and
// delegates validation, authorization, pending state and delivery to the
// command router.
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
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/framework/work"
)

const (
	maxChatCharacters = 255
	queueCapacity     = 64
	queuePerScope     = 2
	jobTTL            = 30 * time.Second
	requestCooldown   = 5 * time.Second
)

type Service struct {
	router   *command.Router
	client   *modelClient
	history  *conversationHistory
	queue    *work.FairQueue[command.ChatMessage]
	requests *work.CooldownGate
	log      zerolog.Logger
	wg       sync.WaitGroup
	now      func() time.Time
}

func New(cfg config.Assistant, router *command.Router, log zerolog.Logger) *Service {
	return &Service{
		router: router, client: newModelClient(cfg),
		history:  newConversationHistory(),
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
func (s *Service) Offer(msg command.ChatMessage) {
	key := msg.Conversation
	if key == "" {
		key = string(msg.RoomID)
	}
	if !msg.FollowUp {
		if !s.requests.TryStart(string(msg.Actor)) {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Str("actor", string(msg.Actor)).Msg("assistant request suppressed by per-user cooldown")
			return
		}
	}
	if !s.queue.Offer(key, msg) {
		if !msg.FollowUp {
			s.requests.Finish(string(msg.Actor))
		}
		s.log.Warn().Str("room_id", string(msg.RoomID)).Msg("assistant queue full; dropping chat message")
	}
}

// RecordExchange implements command.ChatHandler. Both model actions and
// framework-owned confirmations use the same conversation scope key.
func (s *Service) RecordExchange(conversation, userText, botText string) {
	s.history.Record(conversation, userText, botText)
}

func (s *Service) process(ctx context.Context, msg command.ChatMessage) {
	// Pending target and confirmation replies are settled by the framework
	// before any model readiness, length or capability checks. They never
	// spend inference and remain available even when the model is offline.
	if s.router.HandleChatFollowUp(ctx, msg) {
		return
	}
	if !s.router.ChatActorAllowed(msg.RoomID, msg.Actor, msg.IsDM) {
		return
	}
	if !s.client.Ready(ctx) {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant model not ready; dropping chat message")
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
	if msg.Mode == "" {
		msg.Mode = view.Mode
	}
	if msg.Conversation == "" {
		msg.Conversation = command.ConversationKey(msg, view.Mode)
	}
	tools, err := buildTools(view)
	if err != nil {
		s.log.Warn().Err(err).Msg("failed to build assistant tools")
		return
	}
	completion, err := s.client.Complete(ctx, s.messages(msg, view), tools.definitions)
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; dropping chat message")
		return
	}
	if completion.Call != nil {
		selected, ok := tools.byName[completion.Call.Name]
		if !ok {
			s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant selected an unknown tool")
			s.fallback(ctx, msg)
			return
		}
		reply, sent := s.router.SubmitToolCall(ctx, msg, command.ToolCall{
			Feature: selected.Feature, Command: selected.Command,
			Arguments: completion.Call.Arguments,
		})
		if sent {
			s.RecordExchange(msg.Conversation, msg.Body, reply)
		}
		return
	}
	replyText := cleanReply(completion.Reply)
	if replyText == "" {
		s.fallback(ctx, msg)
		return
	}
	reply, sent := s.router.SendChatText(ctx, msg.Event, replyText)
	if sent {
		s.RecordExchange(msg.Conversation, msg.Body, reply)
	}
}

// TooLongMessage is the single user-facing response for an over-limit chat
// message. It is only sent while the assistant is enabled and ready.
func TooLongMessage(count int) string {
	return fmt.Sprintf("Your message is too long. The limit is %d characters, and you wrote %d. Please shorten it and try again.", maxChatCharacters, count)
}

func (s *Service) fallback(ctx context.Context, msg command.ChatMessage) {
	reply, sent := s.router.SendChatText(ctx, msg.Event, "I could not match that to a Butler action. Use !butler help.")
	if sent {
		s.RecordExchange(msg.Conversation, msg.Body, reply)
	}
}

func (s *Service) messages(msg command.ChatMessage, view command.ChatView) []chatMessage {
	out := make([]chatMessage, 0, 2+2*historyMaxExchanges)
	out = append(out, chatMessage{Role: "system", Content: buildSystemPrompt(view)})
	for _, ex := range s.history.Snapshot(msg.Conversation) {
		out = append(out,
			chatMessage{Role: "user", Content: ex.user},
			chatMessage{Role: "assistant", Content: ex.bot},
		)
	}
	out = append(out, chatMessage{Role: "user", Content: msg.Body})
	return out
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
