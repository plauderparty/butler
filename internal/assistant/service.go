// SPDX-License-Identifier: GPL-3.0-or-later

// Package assistant is the optional local-model bridge for natural-language
// chat. It turns untrusted model output into one typed command proposal or a
// short conversational reply and delegates all validation, authorization,
// pending-action state and delivery to the command router.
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

	"github.com/plauderparty/butler/internal/commands"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/spaces"
	"maunium.net/go/mautrix/id"
)

const (
	maxChatCharacters = 255
	queueCapacity     = 64
	jobTTL            = 30 * time.Second
)

type decision struct {
	kind    string
	command commands.ChatAction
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
	router  *commands.Router
	client  *modelClient
	catalog map[string]commandDef
	schema  json.RawMessage
	prompt  string
	history *roomHistory
	queue   chan commands.ChatMessage
	log     zerolog.Logger
	wg      sync.WaitGroup
	now     func() time.Time
}

func New(cfg config.Assistant, registry *feature.Registry, router *commands.Router, log zerolog.Logger) (*Service, error) {
	defs := commandCatalog(registry)
	schema, err := buildResponseSchema(defs)
	if err != nil {
		return nil, err
	}
	catalog := make(map[string]commandDef, len(defs))
	for _, def := range defs {
		catalog[def.id] = def
	}
	return &Service{
		router: router, client: newModelClient(cfg),
		catalog: catalog, schema: schema, prompt: buildSystemPrompt(defs),
		history: newRoomHistory(), queue: make(chan commands.ChatMessage, queueCapacity),
		log: log.With().Str("component", "assistant").Logger(), now: time.Now,
	}, nil
}

// Start runs the single worker that matches llama.cpp's single inference slot.
// Handle sync never waits on model I/O.
func (s *Service) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-s.queue:
				if s.now().Sub(msg.Received) > jobTTL {
					s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant request expired in queue")
					continue
				}
				s.process(ctx, msg)
			}
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

// Offer queues an eligible message without blocking Matrix processing.
func (s *Service) Offer(msg commands.ChatMessage) {
	select {
	case s.queue <- msg:
	default:
		s.log.Warn().Str("room_id", string(msg.RoomID)).Msg("assistant queue full; dropping chat message")
	}
}

// RecordExchange implements commands.ChatHandler. Both successful model
// actions and framework-owned confirmations/target replies use the same
// room-scoped, memory-only context.
func (s *Service) RecordExchange(roomID id.RoomID, userText, botText string) {
	s.history.Record(roomID, userText, botText)
}

func (s *Service) process(ctx context.Context, msg commands.ChatMessage) {
	if !s.router.ChatActorAllowed(msg.RoomID, msg.Actor, msg.IsDM) {
		return
	}
	// Pending confirmations and DM target prompts do not require inference and
	// remain usable while the model is switching or temporarily unavailable.
	if s.router.HandleChatFollowUp(ctx, msg) {
		return
	}
	if !s.client.Ready(ctx) {
		s.log.Debug().Str("room_id", string(msg.RoomID)).Msg("assistant model not ready; dropping chat message")
		return
	}
	count := msg.Length
	if count > maxChatCharacters {
		_, _ = s.router.SendChatText(ctx, msg.Event, TooLongMessage(count))
		return
	}
	content, err := s.client.Complete(ctx, s.messages(msg), s.schema)
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant inference failed; dropping chat message")
		return
	}
	dec, err := decodeDecision(content, s.catalog)
	if err != nil {
		s.log.Debug().Err(err).Str("room_id", string(msg.RoomID)).Msg("assistant returned an invalid action")
		s.fallback(ctx, msg)
		return
	}
	if dec.kind == "reply" {
		reply, sent := s.router.SendChatText(ctx, msg.Event, dec.reply)
		if sent {
			s.RecordExchange(msg.RoomID, msg.Body, reply)
		}
		return
	}
	reply, sent := s.router.SubmitChatAction(ctx, msg, dec.command)
	if sent {
		s.RecordExchange(msg.RoomID, msg.Body, reply)
	}
}

// TooLongMessage is the single user-facing response for an over-limit chat
// message. It is only sent while the assistant is enabled and ready.
func TooLongMessage(count int) string {
	return fmt.Sprintf("Your message is too long. The limit is %d characters, and you wrote %d. Please shorten it and try again.", maxChatCharacters, count)
}

func (s *Service) fallback(ctx context.Context, msg commands.ChatMessage) {
	reply, sent := s.router.SendChatText(ctx, msg.Event, "I could not match that to a Butler action. Use !butler help.")
	if sent {
		s.RecordExchange(msg.RoomID, msg.Body, reply)
	}
}

func (s *Service) messages(msg commands.ChatMessage) []chatMessage {
	out := make([]chatMessage, 0, 2+2*historyMaxExchanges)
	out = append(out, chatMessage{Role: "system", Content: s.prompt})
	for _, ex := range s.history.Snapshot(msg.RoomID) {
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
		action := commands.ChatAction{
			Feature: parts[0], Command: parts[1],
			Arguments: make(map[string]string, len(raw.Arguments)),
		}
		for k, v := range raw.Arguments {
			action.Arguments[k] = v
		}
		if raw.Target != nil {
			kind := spaces.Kind(raw.Target.Kind)
			if kind != spaces.KindSpace && kind != spaces.KindRoom {
				return decision{}, errors.New("invalid target kind")
			}
			action.Target = &commands.ChatTarget{Kind: kind, Reference: strings.TrimSpace(raw.Target.Reference)}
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
