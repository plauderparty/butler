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

// chatTurn owns one replaceable waiting message. The first assistant-origin
// response settles it as the final content; closing an unanswered turn removes
// it. Both decisions are recorded durably by the Matrix transport, so a restart
// cannot leave a stale placeholder or lose the final response.
type chatTurn struct {
	message *matrix.ReplaceableMessage

	mu       sync.Mutex
	finished bool
	replaced bool
	closed   bool
}

// BeginChatTurn starts a temporary waiting message for one model interaction.
// It returns a context carrying the turn and an idempotent cleanup function.
// The model and command paths receive only the context; they never handle
// Matrix message IDs or edit operations themselves.
func (r *Router) BeginChatTurn(ctx context.Context, roomID id.RoomID, replyTo id.EventID, waiting string) (context.Context, func()) {
	handle, err := r.bot.BeginReplaceableMessage(ctx, roomID, waiting, matrix.SendOptions{
		Origin:  surfaceAssistant.origin(),
		ReplyTo: replyTo,
	})
	if err != nil {
		r.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to begin temporary assistant message")
		return ctx, func() {}
	}
	turn := &chatTurn{message: handle}
	return context.WithValue(ctx, chatTurnKey{}, turn), func() { turn.close(r) }
}

func chatTurnFromContext(ctx context.Context) *chatTurn {
	if ctx == nil {
		return nil
	}
	turn, _ := ctx.Value(chatTurnKey{}).(*chatTurn)
	return turn
}

// respond tries to use the waiting message for the first visible response.
// false means the turn was already settled (or has no placeholder), so the
// caller sends the response normally.
func (t *chatTurn) respond(ctx context.Context, text string) (bool, error) {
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

func (t *chatTurn) close(r *Router) {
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
	ctx, cancel := context.WithTimeout(context.Background(), turnCleanupTimeout)
	defer cancel()
	if err := t.message.Remove(ctx); err != nil {
		r.log.Warn().Err(err).Str("message_id", t.message.ID()).Msg("failed to remove unanswered temporary assistant message")
	}
}
