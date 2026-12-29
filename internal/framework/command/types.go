// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/spaces"
)

type pendingKey struct {
	room  id.RoomID
	actor id.UserID
}

type pendingCommand struct {
	feature   string
	command   string
	arguments framework.Arguments
	expires   time.Time
}

// ChatMessage is an eligible natural-language message admitted by the router.
// Body has mentions removed and whitespace normalised. Feature is non-empty
// when a feature-owned chat trigger addressed that feature specifically.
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
}

// ChatTarget optionally overrides the target inferred from the source room.
type ChatTarget struct {
	Kind      spaces.Kind
	Reference string
}

// ChatAction is the untrusted structured proposal returned by the assistant.
type ChatAction struct {
	Feature   string
	Command   string
	Arguments map[string]string
	Target    *ChatTarget
}

// ChatHandler runs the optional model-backed conversation worker. The router
// gates access and owns all execution and pending-action state.
type ChatHandler interface {
	Offer(ChatMessage)
	RecordExchange(conversation, userText, botText string)
}

// ChatCommand is one command visible to the model for a specific message.
type ChatCommand struct {
	ID       string
	Manifest framework.Manifest
	Spec     framework.CommandSpec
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

type preparedCommand struct {
	feature    string
	command    string
	arguments  framework.Arguments
	targetKind spaces.Kind
	targetID   id.RoomID
}

type pendingChatTarget struct {
	action  ChatAction
	expires time.Time
}

type pendingChatConfirm struct {
	prepared preparedCommand
	expires  time.Time
}
