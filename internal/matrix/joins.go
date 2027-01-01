// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// ErrRoomUnresolvable marks a join target that the homeserver explicitly
// reported as unknown/not found. Callers may stop aggressive retries until the
// routing metadata changes, but must not treat all room-specific failures this
// way (for example bans or missing permissions remain ordinary errors).
var ErrRoomUnresolvable = errors.New("room is unknown to this homeserver")

// IsRoomUnresolvableError reports whether err is an explicit M_NOT_FOUND room
// resolution failure from a join operation. The protocol client's error
// chain already implements errors.Is for standard Matrix error codes.
func IsRoomUnresolvableError(err error) bool {
	return err != nil && (errors.Is(err, ErrRoomUnresolvable) || errors.Is(err, mautrix.MNotFound))
}

// ClassifyRoomJoinError wraps explicit M_NOT_FOUND join failures with the
// shared ErrRoomUnresolvable sentinel. Other failures are returned unchanged.
func ClassifyRoomJoinError(err error) error {
	if err == nil || errors.Is(err, ErrRoomUnresolvable) || !errors.Is(err, mautrix.MNotFound) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrRoomUnresolvable, err)
}

type JoinRequest struct {
	RoomID    id.RoomID
	Via       []string
	Reason    string
	Source    string
	OnFailure func(error)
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
		if interval <= 0 {
			interval = time.Second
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
			if req.OnFailure != nil {
				req.OnFailure(err)
			}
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
		return ClassifyRoomJoinError(err)
	}
	b.clearIntentionalLeave(roomID)
	hydrateErr := b.hydrateRoomState(ctx, roomID)
	b.mutateRoom(roomID, func(info *RoomInfo) {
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
	b.mutateRoom(roomID, func(info *RoomInfo) {
		info.Membership = event.MembershipLeave
		info.BlockedReason = reason
	})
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
	if _, err := cli.InviteUser(inviteCtx, roomID, &mautrix.ReqInviteUser{UserID: userID, Reason: reason}); err != nil {
		return err
	}
	b.applyLocalMembership(ctx, roomID, userID, event.MembershipInvite)
	return nil
}

// RefreshRoomMetadata replaces room metadata (join rules, hierarchy links,
// names and call state) with the homeserver's current state snapshot without
// replaying the full member list. A successful snapshot is authoritative: state
// entries missing from the response are removed. Member state is reconciled
// separately and is not replaced by a metadata refresh.
var ErrEmptyRoomState = errors.New("homeserver returned an empty room state snapshot")

var ErrRoomStateChanged = errors.New("room state changed while refreshing metadata")

func (b *Bot) RefreshRoomMetadata(ctx context.Context, roomID id.RoomID) error {
	generation := b.roomGeneration(roomID)
	events, err := b.fetchRoomState(ctx, roomID)
	if err != nil {
		return err
	}
	if b.roomGeneration(roomID) != generation {
		return ErrRoomStateChanged
	}
	if len(events) == 0 {
		// An empty snapshot would erase every cached field even though the
		// homeserver returned no replacement state. Keep the projection and
		// let the caller decide whether an already-fresh cache is usable.
		return ErrEmptyRoomState
	}
	b.applyRoomMetadataSnapshot(ctx, roomID, events)
	b.markRoomMetadataFresh(roomID)
	return nil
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
