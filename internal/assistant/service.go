// SPDX-License-Identifier: GPL-3.0-or-later

// Package assistant is the optional local-model bridge for natural-language
// chat. It consumes only the framework-filtered capability view, turns
// untrusted model output into one typed command proposal or a short reply and
// delegates validation, authorization, pending state and delivery to the
// command router.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	queueCapacity     = 64
	queuePerScope     = 2
	jobTTL            = 30 * time.Second
)

type decision struct {
	kind    string
	command command.ChatAction
	reply   string
}

type rawModelTarget struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

type rawModelAction struct {
	Action    string            `json:"action"`
	Command   string            `json:"command"`
	Arguments map[string]string `json:"arguments"`
	Target    *rawModelTarget   `json:"target"`
	Text      string            `json:"text"`
}

type Service struct {
	router  *command.Router
	client  *modelClient
	history *conversationHistory
	queue   *work.FairQueue[command.ChatMessage]
	log     zerolog.Logger
	wg      sync.WaitGroup
	now     func() time.Time
}

func New(cfg config.Assistant, router *command.Router, log zerolog.Logger) (*Service, error) {
	return &Service{
		router: router, client: newModelClient(cfg),
		history: newConversationHistory(),
		queue:   work.NewFairQueue[command.ChatMessage](queueCapacity, queuePerScope),
		log:     log.With().Str("component", "assistant").Logger(), now: time.Now,
	}, nil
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
				s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant request expired in queue")
				continue
			}
			s.process(ctx, msg)
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

// Offer queues an eligible message without blocking Matrix processing. The
// fair queue bounds total and per-conversation pending work.
func (s *Service) Offer(msg command.ChatMessage) {
	key := msg.Conversation
	if key == "" {
		key = string(msg.RoomID)
	}
	if !s.queue.Offer(key, msg) {
		s.log.Warn().Str("room_id", string(msg.RoomID)).Msg("assistant queue full; dropping chat message")
	}
}

// RecordExchange implements command.ChatHandler. Both model actions and
// framework-owned confirmations use the same conversation scope key.
func (s *Service) RecordExchange(conversation, userText, botText string) {
	s.history.Record(conversation, userText, botText)
}

func (s *Service) process(ctx context.Context, msg command.ChatMessage) {
	if !s.router.ChatActorAllowed(msg.RoomID, msg.Actor, msg.IsDM) {
		return
	}
	if s.router.HandleChatFollowUp(ctx, msg) {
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
	defs := catalogFor(view)
	schema, err := buildResponseSchema(defs)
	if err != nil {
		s.log.Warn().Err(err).Msg("failed to build assistant schema")
		return
	}
	catalog := make(map[string]commandDef, len(defs))
	for _, def := range defs {
		catalog[def.id] = def
	}
	content, err := s.client.Complete(ctx, s.messages(msg, defs, view), schema)
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; dropping chat message")
		return
	}
	dec, err := decodeDecision(content, catalog)
	if err != nil {
		s.log.Debug().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant returned an invalid action")
		s.fallback(ctx, msg)
		return
	}
	if dec.kind == "reply" {
		reply, sent := s.router.SendChatText(ctx, msg.Event, dec.reply)
		if sent {
			s.RecordExchange(msg.Conversation, msg.Body, reply)
		}
		return
	}
	reply, sent := s.router.SubmitChatAction(ctx, msg, dec.command)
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

func (s *Service) messages(msg command.ChatMessage, defs []commandDef, view command.ChatView) []chatMessage {
	out := make([]chatMessage, 0, 2+2*historyMaxExchanges)
	out = append(out, chatMessage{Role: "system", Content: buildSystemPrompt(defs, view)})
	for _, ex := range s.history.Snapshot(msg.Conversation) {
		out = append(out,
			chatMessage{Role: "user", Content: ex.user},
			chatMessage{Role: "assistant", Content: ex.bot},
		)
	}
	out = append(out, chatMessage{Role: "user", Content: msg.Body})
	return out
}

func decodeDecision(content string, catalog map[string]commandDef) (decision, error) {
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	var raw rawModelAction
	if err := decoder.Decode(&raw); err != nil {
		return decision{}, fmt.Errorf("decode action: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return decision{}, errors.New("action contains trailing JSON")
	}
	switch raw.Action {
	case "reply":
		if raw.Command != "" || len(raw.Arguments) > 0 || raw.Target != nil {
			return decision{}, errors.New("reply action contains command fields")
		}
		text := cleanReply(raw.Text)
		if text == "" {
			return decision{}, errors.New("reply text is empty")
		}
		return decision{kind: "reply", reply: text}, nil
	case "command":
		if strings.TrimSpace(raw.Text) != "" {
			return decision{}, errors.New("command action contains reply text")
		}
		if _, ok := catalog[raw.Command]; !ok {
			return decision{}, errors.New("unknown command")
		}
		parts := strings.SplitN(raw.Command, ".", 2)
		if len(parts) != 2 {
			return decision{}, errors.New("invalid command identifier")
		}
		action := command.ChatAction{
			Feature: parts[0], Command: parts[1],
			Arguments: make(map[string]string, len(raw.Arguments)),
		}
		for k, v := range raw.Arguments {
			action.Arguments[k] = v
		}
		if raw.Target != nil {
			kind := framework.Kind(raw.Target.Kind)
			if kind != framework.KindSpace && kind != framework.KindRoom {
				return decision{}, errors.New("invalid target kind")
			}
			action.Target = &command.ChatTarget{Kind: kind, Reference: strings.TrimSpace(raw.Target.Reference)}
			if action.Target.Reference == "" {
				return decision{}, errors.New("empty target reference")
			}
		}
		return decision{kind: "command", command: action}, nil
	default:
		return decision{}, errors.New("unknown action")
	}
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
