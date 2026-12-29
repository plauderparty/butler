// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
)

const turnCleanupTimeout = 5 * time.Second

type chatTurnKey struct{}

// ChatTurn owns one replaceable waiting message. The first assistant-origin
// response settles it as the final content; closing an unanswered turn removes
// it. Both decisions are recorded durably by the Matrix transport, so a restart
// cannot leave a stale placeholder or lose the final response.
type ChatTurn struct {
	router  *Router
	message *matrix.ReplaceableMessage

	mu       sync.Mutex
	finished bool
	replaced bool
	closed   bool
}

// NewChatTurn starts an independent replaceable message lifecycle. Callers
// can update it while queued and Bind it to the inference context so the first
// visible response settles it as the final content.
func (r *Router) NewChatTurn(ctx context.Context, roomID id.RoomID, replyTo id.EventID, waiting string) (*ChatTurn, error) {
	handle, err := r.bot.BeginReplaceableMessage(ctx, roomID, waiting, matrix.SendOptions{
		Origin:  surfaceAssistant.origin(),
		ReplyTo: replyTo,
	})
	if err != nil {
		return nil, err
	}
	return &ChatTurn{router: r, message: handle}, nil
}

// Bind makes the first assistant-origin response in ctx settle this turn.
func (t *ChatTurn) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, chatTurnKey{}, t)
}

// Update renders non-final progress without settling the turn. It is ignored
// after a final response or cleanup has been chosen.
func (t *ChatTurn) Update(ctx context.Context, text string) error {
	if t == nil || t.message == nil || text == "" {
		return nil
	}
	t.mu.Lock()
	finished := t.finished || t.closed
	t.mu.Unlock()
	if finished {
		return nil
	}
	return t.message.Update(ctx, text)
}

func chatTurnFromContext(ctx context.Context) *ChatTurn {
	if ctx == nil {
		return nil
	}
	turn, _ := ctx.Value(chatTurnKey{}).(*ChatTurn)
	return turn
}

// respond tries to use the waiting message for the first visible response.
// false means the turn was already settled (or has no placeholder), so the
// caller sends the response normally.
func (t *ChatTurn) respond(ctx context.Context, text string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || t.closed {
		return false, nil
	}
	t.finished = true
	err := t.message.Replace(ctx, text)
	if err == nil {
		t.replaced = true
	}
	return true, err
}

// Close removes an unanswered turn and is idempotent.
func (t *ChatTurn) Close() {
	if t == nil || t.message == nil {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	remove := !t.replaced
	t.mu.Unlock()
	if !remove {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), turnCleanupTimeout)
	defer cancel()
	if err := t.message.Remove(cleanupCtx); err != nil {
		t.router.log.Warn().Err(err).Str("message_id", t.message.ID()).Msg("failed to remove unanswered temporary assistant message")
	}
}
