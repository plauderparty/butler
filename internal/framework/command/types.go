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

// PendingAction is the bounded, model-proposed action whose required detail
// triggered an assistant question. It is prompt context only: it never
// executes, never grants authority and is revalidated like any other model
// proposal.
type PendingAction struct {
	Name      string
	Feature   string
	Command   string
	Arguments map[string]string
}

// Clarification is the one-shot note attached to a reply to an assistant
// question. Its fields are bounded, untrusted model output and never grant
// authority.
type Clarification struct {
	Question string
	Remember string
	Users    string
	Action   *PendingAction
}

// ChatMessage is an eligible natural-language message admitted by the router.
// Body has mentions removed and whitespace normalised. Feature is non-empty
// when a feature-owned chat trigger addressed that feature specifically.
// FollowUp marks a reply to a framework-owned target or confirmation prompt;
// follow-ups never enter the model queue. Clarification is set when this
// message answers a pending assistant question; such a turn invokes the model
// and keeps its note across time spent waiting in the queue.
type ChatMessage struct {
	Event                *event.Event
	RoomID               id.RoomID
	Actor                id.UserID
	Body                 string
	Length               int // visible runes before whitespace normalisation
	IsDM                 bool
	Received             time.Time
	Feature              string
	FollowUp             bool
	Clarification        *Clarification
	ClarificationExpires time.Time
}

// ToolCall is an untrusted command proposal emitted by the assistant. It
// contains no actor, role, source room or target: those come only from the
// authenticated Matrix message and the framework's own resolution.
type ToolCall struct {
	Feature   string
	Command   string
	Arguments map[string]string
}

// ChatHandler runs the optional model-backed conversation worker. The router
// gates access and owns all execution and pending-action state. Offer reports
// whether the message was admitted to the queue.
type ChatHandler interface {
	Offer(ChatMessage) bool
}

// ChatCommand is one command exposed to the model for a specific message. It
// contains no authority of its own; SubmitToolCall revalidates everything.
type ChatCommand struct {
	Feature    string
	Command    string
	Summary    string
	Parameters []framework.Parameter
	Model      framework.ModelHint
}

// ChatContext is the trusted, per-message context supplied to the model.
// Location and facts are generated from live framework state, are bounded and
// never include protected rooms, other users' private resources or IDs.
type ChatContext struct {
	Location string
	Facts    []string
}

// ChatView is the filtered, per-message capability view given to the model.
// It contains only commands the actor can actually run from this origin and
// the live context needed to explain availability without inventing state.
type ChatView struct {
	Commands []ChatCommand
	Context  ChatContext
}

type pendingKind uint8

const (
	pendingTarget pendingKind = iota + 1
	pendingConfirm
	pendingClarify
)

// pendingFlow is the one server-owned state machine entry for a framework
// target prompt, confirmation or assistant clarification, shared by typed
// commands and assistant tools. Only one prompt may be pending per actor+room.
type pendingFlow struct {
	kind          pendingKind
	surface       commandSurface
	feature       string
	command       string
	arguments     framework.Arguments
	candidates    []targetChoice
	targetKind    framework.Kind
	targetID      id.RoomID
	clarification Clarification
	expires       time.Time
}
