// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// JoinRequest describes a room the bot should join.
type JoinRequest struct {
	RoomID      id.RoomID
	Source      string
	ParentSpace id.RoomID
	Via         []string
	Reason      string
	// Inviter is set for invite-driven joins so authority can be verified
	// against the real room state after joining.
	Inviter id.UserID
}

// JoinQueue serialises joins so a large space cannot flood the homeserver.
type JoinQueue struct {
	bot *Bot
	log zerolog.Logger
	ch  chan JoinRequest

	mu      sync.Mutex
	pending map[id.RoomID]struct{}
	wg      sync.WaitGroup
}

// NewJoinQueue creates an empty queue.
func NewJoinQueue(b *Bot) *JoinQueue {
	return &JoinQueue{
		bot:     b,
		log:     b.log.With().Str("component", "joins").Logger(),
		ch:      make(chan JoinRequest, 512),
		pending: make(map[id.RoomID]struct{}),
	}
}

// Enqueue adds a join request, de-duplicating rooms that are already queued.
func (q *JoinQueue) Enqueue(req JoinRequest) bool {
	if req.RoomID == "" {
		return false
	}
	q.mu.Lock()
	if _, exists := q.pending[req.RoomID]; exists {
		q.mu.Unlock()
		return false
	}
	q.pending[req.RoomID] = struct{}{}
	q.mu.Unlock()

	select {
	case q.ch <- req:
		return true
	default:
		q.mu.Lock()
		delete(q.pending, req.RoomID)
		q.mu.Unlock()
		q.log.Warn().Str("room_id", string(req.RoomID)).Msg("join queue full, dropping request")
		return false
	}
}

// Run processes the queue with a fixed minimum interval between joins.
func (q *JoinQueue) Run(ctx context.Context) {
	q.run(ctx)
}

// Start runs the queue in a tracked goroutine. Wait can then be used before
// closing the database.
func (q *JoinQueue) Start(ctx context.Context) {
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		q.run(ctx)
	}()
}

func (q *JoinQueue) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-q.ch:
			q.process(ctx, req)
		}
	}
}

// Wait blocks until Run has returned. Tests and shutdown use it to avoid
// closing the database while a join is still being persisted.
func (q *JoinQueue) Wait() { q.wg.Wait() }

func (q *JoinQueue) process(ctx context.Context, req JoinRequest) {
	defer func() {
		q.mu.Lock()
		delete(q.pending, req.RoomID)
		q.mu.Unlock()
	}()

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

	if info, ok := q.bot.roomInfo(req.RoomID); ok && info.Membership == event.MembershipJoin {
		q.markChild(req, pb.JoinStatusJoined, "")
		return
	}

	q.log.Info().
		Str("room_id", string(req.RoomID)).
		Str("source", req.Source).
		Msg("joining room")

	joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	_, err := q.bot.cli.JoinRoom(joinCtx, string(req.RoomID), &mautrix.ReqJoinRoom{
		Via:    req.Via,
		Reason: req.Reason,
	})
	if err != nil {
		q.handleJoinError(ctx, req, err)
		return
	}

	// In transaction mode there is no full-state /sync response for a newly
	// joined room, so fetch its state explicitly before using the cache.
	q.bot.hydrateRoomState(joinCtx, req.RoomID)

	if req.Source == "invite" && req.Inviter != "" {
		if reason, ok := q.bot.verifyJoinedInvite(ctx, req.RoomID, req.Inviter); !ok {
			q.log.Warn().Str("room_id", string(req.RoomID)).Str("reason", reason).Msg("leaving room after post-join authority check")
			q.bot.markInviteBlocked(req.RoomID, reason)
			_ = q.bot.LeaveRoom(ctx, req.RoomID, "invite authority verification failed: "+reason)
			return
		}
	}

	snap := q.bot.mutateRoom(req.RoomID, func(info *RoomInfo) {
		info.Membership = event.MembershipJoin
		info.AutoRejoin = q.bot.cfg.Matrix.AutoRejoin
		info.JoinSource = req.Source
		if req.ParentSpace != "" {
			info.ParentSpace = req.ParentSpace
		}
	})
	q.bot.persistRoom(snap)
	q.markChild(req, pb.JoinStatusJoined, "")

	// If the room turns out to be a space, walk its children as well.
	if q.bot.isSpaceRoom(joinCtx, req.RoomID) {
		q.bot.StartSpaceWalk(req.RoomID)
	}
}

func (q *JoinQueue) handleJoinError(ctx context.Context, req JoinRequest, err error) {
	status := pb.JoinStatusFailed
	switch {
	case errors.Is(err, mautrix.MForbidden):
		status = pb.JoinStatusNeedsInvite
	case errors.Is(err, mautrix.MLimitExceeded):
		status = pb.JoinStatusPending
	case errors.Is(err, mautrix.MNotFound):
		status = pb.JoinStatusForbidden
	}

	q.log.Warn().Err(err).
		Str("room_id", string(req.RoomID)).
		Str("status", status).
		Msg("join failed")

	q.markChild(req, status, err.Error())
	if req.Source == "invite" && status != pb.JoinStatusPending {
		q.bot.markInviteFailed(req.RoomID, err)
	}

	snap := q.bot.mutateRoom(req.RoomID, func(info *RoomInfo) {
		if status == pb.JoinStatusNeedsInvite {
			info.Membership = event.MembershipLeave
		}
		info.BlockedReason = err.Error()
	})
	q.bot.persistRoom(snap)

	if status == pb.JoinStatusPending {
		// Rate limited: retry after the server-provided delay.
		delay, _ := retryAfter(err)
		if delay <= 0 {
			delay = 30 * time.Second
		}
		go func() {
			select {
			case <-ctx.Done():
			case <-time.After(delay):
				q.Enqueue(req)
			}
		}()
	}
}

func (q *JoinQueue) markChild(req JoinRequest, status, lastErr string) {
	if req.ParentSpace == "" {
		return
	}
	rec, err := q.bot.app.FindFirstRecordByFilter(pb.CollectionSpaceChildren,
		"space_id = {:space} && child_id = {:child}",
		map[string]any{"space": string(req.ParentSpace), "child": string(req.RoomID)})
	if err != nil {
		return
	}
	rec.Set(pb.FieldJoinStatus, status)
	rec.Set(pb.FieldLastError, lastErr)
	rec.Set(pb.FieldAttempts, rec.GetInt(pb.FieldAttempts)+1)
	if err := q.bot.app.Save(rec); err != nil {
		q.log.Debug().Err(err).Msg("failed to update space child status")
	}
}

// isSpaceRoom fetches the create event to determine the room type. The state
// cache may not have caught up yet right after a join.
func (b *Bot) isSpaceRoom(ctx context.Context, roomID id.RoomID) bool {
	if info, ok := b.roomInfo(roomID); ok && info.Type == "space" {
		return true
	}
	var create event.CreateEventContent
	if err := b.cli.StateEvent(ctx, roomID, event.StateCreate, "", &create); err != nil {
		return false
	}
	return string(create.Type) == string(event.RoomTypeSpace)
}

// resumePendingJoins requeues space children that were not joined before a
// restart. Manual invite approvals are never resumed automatically.
func (b *Bot) resumePendingJoins(ctx context.Context) {
	records, err := b.app.FindRecordsByFilter(pb.CollectionSpaceChildren,
		"join_status = {:pending} || join_status = {:failed}",
		"", 200, 0,
		map[string]any{"pending": pb.JoinStatusPending, "failed": pb.JoinStatusFailed})
	if err != nil {
		return
	}
	for _, rec := range records {
		via := make([]string, 0, 2)
		if raw := rec.Get(pb.FieldVia); raw != nil {
			if data, err := json.Marshal(raw); err == nil {
				_ = json.Unmarshal(data, &via)
			}
		}
		b.joins.Enqueue(JoinRequest{
			RoomID:      id.RoomID(rec.GetString(pb.FieldChildID)),
			Source:      "space",
			ParentSpace: id.RoomID(rec.GetString(pb.FieldSpaceID)),
			Via:         via,
			Reason:      "resume after restart",
		})
	}
	if len(records) > 0 {
		b.log.Info().Int("count", len(records)).Msg("resuming pending space joins")
	}
}

// EnqueueJoin adds a room to the join queue.
func (b *Bot) EnqueueJoin(req JoinRequest) bool { return b.joins.Enqueue(req) }
