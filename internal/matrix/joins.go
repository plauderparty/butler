// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

type JoinRequest struct {
	RoomID id.RoomID
	Via    []string
	Reason string
	Source string
}

// JoinQueue serialises feature-driven joins with a minimum interval. Duplicate
// requests for the same room are collapsed.
type JoinQueue struct {
	bot   *Bot
	wake  chan struct{}
	mu    sync.Mutex
	queue []JoinRequest
	seen  map[id.RoomID]struct{}
}

func NewJoinQueue(b *Bot) *JoinQueue {
	return &JoinQueue{bot: b, wake: make(chan struct{}, 1), seen: make(map[id.RoomID]struct{})}
}

func (q *JoinQueue) Enqueue(req JoinRequest) bool {
	if req.RoomID == "" {
		return false
	}
	q.mu.Lock()
	if _, exists := q.seen[req.RoomID]; exists {
		q.mu.Unlock()
		return false
	}
	q.seen[req.RoomID] = struct{}{}
	q.queue = append(q.queue, req)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *JoinQueue) Run(ctx context.Context) {
	for {
		req, ok := q.next(ctx)
		if !ok {
			return
		}
		settings := q.bot.Settings()
		interval := time.Duration(float64(time.Second) / settings.JoinRate)
		if interval < 100*time.Millisecond {
			interval = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		err := q.bot.JoinRoomNow(joinCtx, req.RoomID, req.Via, req.Reason, req.Source)
		cancel()
		q.done(req.RoomID)
		if err != nil {
			q.bot.log.Warn().Err(err).Str("room_id", string(req.RoomID)).Strs("via", req.Via).Str("source", req.Source).Msg("queued join failed")
		}
	}
}

func (q *JoinQueue) next(ctx context.Context) (JoinRequest, bool) {
	for {
		q.mu.Lock()
		if len(q.queue) > 0 {
			req := q.queue[0]
			q.queue = q.queue[1:]
			q.mu.Unlock()
			return req, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return JoinRequest{}, false
		case <-q.wake:
		}
	}
}

func (q *JoinQueue) done(roomID id.RoomID) {
	q.mu.Lock()
	delete(q.seen, roomID)
	q.mu.Unlock()
}

// JoinRoomNow joins a room directly and refreshes its state. Callers that need
// rate limiting should enqueue through Enqueue instead.
func (b *Bot) JoinRoomNow(ctx context.Context, roomID id.RoomID, via []string, reason, source string) error {
	cli := b.Client()
	if cli == nil {
		return context.Canceled
	}
	joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := cli.JoinRoom(joinCtx, string(roomID), &mautrix.ReqJoinRoom{Via: via, Reason: reason}); err != nil {
		return err
	}
	b.clearIntentionalLeave(roomID)
	hydrateErr := b.hydrateRoomState(ctx, roomID)
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
		if hydrateErr == nil {
			info.Membership = event.MembershipJoin
			info.OwnerKicked = false
			info.BlockedReason = ""
		} else {
			info.BlockedReason = HydrationBlockedReason(hydrateErr)
		}
		if source != "" {
			info.JoinSource = source
		}
	})
	b.persistRoom(snap)
	return hydrateErr
}

func (b *Bot) clearIntentionalLeave(roomID id.RoomID) {
	b.intentionalMu.Lock()
	delete(b.intentional, roomID)
	b.intentionalMu.Unlock()
}

// EnqueueJoin adds a room to the rate-limited join queue.
func (b *Bot) EnqueueJoin(req JoinRequest) bool { return b.joins.Enqueue(req) }

// LeaveRoom leaves a room as an intentional bot action.
func (b *Bot) LeaveRoom(ctx context.Context, roomID id.RoomID, reason string) error {
	b.MarkIntentionalLeave(roomID)
	cli := b.Client()
	if cli == nil {
		return context.Canceled
	}
	leaveCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := cli.LeaveRoom(leaveCtx, roomID, &mautrix.ReqLeave{Reason: reason}); err != nil {
		return err
	}
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
		info.Membership = event.MembershipLeave
		info.BlockedReason = reason
	})
	b.persistRoom(snap)
	return nil
}

// InviteUser invites a local or remote user to a room using Butler's client.
func (b *Bot) InviteUser(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	cli := b.Client()
	if cli == nil {
		return context.Canceled
	}
	inviteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := cli.InviteUser(inviteCtx, roomID, &mautrix.ReqInviteUser{UserID: userID, Reason: reason})
	return err
}

// RefreshRoomMetadata refreshes room metadata (join rules, hierarchy links,
// names and call state) without replaying the full member list. Member state is
// reconciled separately and must not be replaced by a metadata refresh.
func (b *Bot) RefreshRoomMetadata(ctx context.Context, roomID id.RoomID) error {
	if err := b.hydrateRoomStateMatching(ctx, roomID, b.isRoomMetadataEvent); err != nil {
		return err
	}
	b.UpdateRoomMeta(roomID, func(info *RoomInfo) {
		if IsHydrationBlocked(*info) {
			info.BlockedReason = ""
		}
	})
	return nil
}

func (b *Bot) isRoomMetadataEvent(evt *event.Event) bool {
	if evt == nil {
		return false
	}
	switch evt.Type {
	case event.StateCreate, event.StateJoinRules, event.StateRoomName, event.StateTopic,
		event.StateCanonicalAlias, event.StatePowerLevels, event.StateEncryption,
		event.StateTombstone, event.StateSpaceChild, event.StateSpaceParent, stateCallMember:
		return true
	case event.StateMember:
		return evt.StateKey != nil && *evt.StateKey == string(b.UserID())
	default:
		return false
	}
}

// RefreshRoomState fetches and folds the room state without issuing a join.
// It is used after a homeserver-specific forced join for the bot itself.
func (b *Bot) RefreshRoomState(ctx context.Context, roomID id.RoomID, source string) error {
	hydrateErr := b.hydrateRoomState(ctx, roomID)
	b.UpdateRoomMeta(roomID, func(info *RoomInfo) {
		if source != "" {
			info.JoinSource = source
		}
		if hydrateErr == nil {
			if info.Membership != event.MembershipJoin {
				info.Membership = event.MembershipJoin
			}
		} else {
			info.BlockedReason = HydrationBlockedReason(hydrateErr)
		}
	})
	return hydrateErr
}
