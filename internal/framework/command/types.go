// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

type pendingKey struct {
	room  id.RoomID
	actor id.UserID
}

// commandSurface identifies the trusted entry point of an invocation. It
// selects chat-only policy checks and the outbox origin label together so the
// two can never drift apart.
type commandSurface uint8

const (
	surfaceCommand commandSurface = iota
	surfaceAssistant
)

func (s commandSurface) chat() bool { return s == surfaceAssistant }

func (s commandSurface) origin() string {
	if s.chat() {
		return "assistant"
	}
	return "command"
}

// ChatMessage is an eligible natural-language message admitted by the router.
// Body has mentions removed and whitespace normalised. Feature is non-empty
// when a feature-owned chat trigger addressed that feature specifically.
// FollowUp marks a reply to a framework-owned target or confirmation prompt;
// follow-ups never invoke the model or consume an AI request cooldown.
type ChatMessage struct {
	Event        *event.Event
	RoomID       id.RoomID
	Actor        id.UserID
	Body         string
	Length       int // visible runes before whitespace normalisation
	IsDM         bool
	Received     time.Time
	Feature      string
	Mode         framework.ChatMode
	Conversation string
	FollowUp     bool
}

// ToolCall is an untrusted command proposal emitted by the assistant. It
// contains no actor, role, source room or target: those come only from the
// authenticated Matrix message that triggered the model request.
type ToolCall struct {
	Feature   string
	Command   string
	Arguments map[string]string
}

// ChatHandler runs the optional model-backed conversation worker. The router
// gates access and owns all execution and pending-action state.
type ChatHandler interface {
	Offer(ChatMessage)
	RecordExchange(conversation, userText, botText string)
}

// ChatCommand is one command exposed to the model for a specific message. It
// contains no authority of its own; SubmitToolCall revalidates everything.
type ChatCommand struct {
	Feature    string
	Command    string
	Summary    string
	Parameters []framework.Parameter
	Effect     framework.Effect
	Where      string
}

// ChatView is the filtered, per-message capability view given to the model.
// It never contains features or commands the actor cannot use in this scope.
type ChatView struct {
	Commands []ChatCommand
	Features []string
	Mode     framework.ChatMode
	InDM     bool
	Feature  string
	RoomID   id.RoomID
	Actor    id.UserID
}

type pendingKind uint8

const (
	pendingTarget pendingKind = iota + 1
	pendingConfirm
)

// pendingFlow is the one server-owned state machine entry for a framework
// target prompt or confirmation, shared by typed commands and assistant tools.
type pendingFlow struct {
	kind         pendingKind
	surface      commandSurface
	feature      string
	command      string
	arguments    framework.Arguments
	candidates   []targetChoice
	targetKind   framework.Kind
	targetID     id.RoomID
	mode         framework.ChatMode
	conversation string
	expires      time.Time
}
