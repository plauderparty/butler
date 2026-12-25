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

// pendingJoin tracks one queued room, including upgrades that arrive while
// the room is waiting or being processed. Invite verification requirements are
// merged into the pending request instead of being dropped as duplicates.
type pendingJoin struct {
	req        JoinRequest
	version    uint64
	queued     bool
	processing bool
}

// JoinQueue serialises joins so a large space cannot flood the homeserver.
// The pending map and order slice are the single source of truth for queued
// work; wake only signals that the queue is non-empty.
type JoinQueue struct {
	bot  *Bot
	log  zerolog.Logger
	wake chan struct{}

	mu      sync.Mutex
	pending map[id.RoomID]*pendingJoin
	order   []id.RoomID
	wg      sync.WaitGroup
}

// NewJoinQueue creates an empty queue.
func NewJoinQueue(b *Bot) *JoinQueue {
	return &JoinQueue{
		bot:     b,
		log:     b.log.With().Str("component", "joins").Logger(),
		wake:    make(chan struct{}, 1),
		pending: make(map[id.RoomID]*pendingJoin),
	}
}

// Enqueue adds a join request, de-duplicating rooms that are already queued.
// A stricter invite-verification request upgrades an existing queued or
// in-flight request for the same room instead of being discarded.
func (q *JoinQueue) Enqueue(req JoinRequest) bool {
	if req.RoomID == "" {
		return false
	}

	q.mu.Lock()
	notify := false
	if existing, ok := q.pending[req.RoomID]; ok {
		if mergeJoinRequest(&existing.req, req) {
			existing.version++
			if !existing.processing && !existing.queued {
				existing.queued = true
				q.order = append(q.order, req.RoomID)
				notify = true
			}
		}
	} else {
		q.pending[req.RoomID] = &pendingJoin{req: req, queued: true}
		q.order = append(q.order, req.RoomID)
		notify = true
	}
	q.mu.Unlock()

	if notify {
		q.wakeWorker()
	}
	return true
}

// mergeJoinRequest folds a duplicate request into the pending one. An invite
// verification request is never downgraded to a plain join, and a non-invite
// request cannot clear a pending verifier.
func mergeJoinRequest(dst *JoinRequest, incoming JoinRequest) bool {
	changed := false
	if incoming.Source == "invite" && incoming.Inviter != "" {
		if dst.Source != "invite" || dst.Inviter != incoming.Inviter {
			dst.Source = "invite"
			dst.Inviter = incoming.Inviter
			changed = true
		}
		if incoming.Reason != "" && dst.Reason != incoming.Reason {
			dst.Reason = incoming.Reason
			changed = true
		}
	}
	if dst.ParentSpace == "" && incoming.ParentSpace != "" {
		dst.ParentSpace = incoming.ParentSpace
		changed = true
	}
	if len(dst.Via) == 0 && len(incoming.Via) > 0 {
		dst.Via = append([]string(nil), incoming.Via...)
		changed = true
	}
	if dst.Reason == "" && incoming.Reason != "" {
		dst.Reason = incoming.Reason
		changed = true
	}
	return changed
}

func (q *JoinQueue) wakeWorker() {
	select {
	case q.wake <- struct{}{}:
	default:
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
	for q.processNext(ctx) {
		if ctx.Err() != nil {
			return
		}
	}
}

// processNext waits for and processes one queued join. Tests use it to drive
// the same path as Run.
func (q *JoinQueue) processNext(ctx context.Context) bool {
	req, version, ok := q.pop(ctx)
	if !ok {
		return false
	}
	q.processTracked(ctx, req, version)
	return true
}

func (q *JoinQueue) pop(ctx context.Context) (JoinRequest, uint64, bool) {
	for {
		q.mu.Lock()
		for len(q.order) > 0 {
			roomID := q.order[0]
			q.order = q.order[1:]
			p := q.pending[roomID]
			if p == nil || !p.queued || p.processing {
				continue
			}
			p.queued = false
			p.processing = true
			req, version := p.req, p.version
			q.mu.Unlock()
			return req, version, true
		}
		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return JoinRequest{}, 0, false
		case <-q.wake:
		}
	}
}

// Wait blocks until Run has returned. Tests and shutdown use it to avoid
// closing the database while a join is still being persisted.
func (q *JoinQueue) Wait() { q.wg.Wait() }

func (q *JoinQueue) processTracked(ctx context.Context, req JoinRequest, version uint64) {
	defer q.finishProcess(req.RoomID, version)
	q.processJoin(ctx, req)
}

func (q *JoinQueue) finishProcess(roomID id.RoomID, version uint64) {
	q.mu.Lock()
	requeue := false
	p := q.pending[roomID]
	if p == nil || p.version == version {
		delete(q.pending, roomID)
	} else {
		p.processing = false
		if !p.queued {
			p.queued = true
			q.order = append(q.order, roomID)
			requeue = true
		}
	}
	q.mu.Unlock()
	if requeue {
		q.wakeWorker()
	}
}

func (q *JoinQueue) processJoin(ctx context.Context, req JoinRequest) {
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

	guard := q.bot.ensureInviteGuard()
	verifyInvite := req.Source == "invite" && req.Inviter != ""
	if verifyInvite {
		if guard.isQuarantined(req.RoomID) {
			q.bot.markInviteBlocked(req.RoomID, "bot is already leaving after a failed authority verification")
			return
		}
		if guard.cooldownActive(req.RoomID, req.Inviter) {
			q.bot.markInviteBlocked(req.RoomID, "inviter is in cooldown after failed authority verification")
			q.log.Info().Str("room_id", string(req.RoomID)).Str("inviter", string(req.Inviter)).Msg("join suppressed by invite verification cooldown")
			return
		}
	}

	if info, ok := q.bot.roomInfo(req.RoomID); ok && info.Membership == event.MembershipJoin {
		if verifyInvite {
			if !guard.beginProbation(req.RoomID, req.Inviter) {
				return
			}
			if !q.verifyInviteMembership(ctx, req) {
				return
			}
		}
		q.markChild(req, pb.JoinStatusJoined, "")
		isSpace := q.bot.isSpaceRoom(ctx, req.RoomID)
		if verifyInvite {
			isSpace = q.bot.isVerifiedSpaceRoom(ctx, req.RoomID)
		}
		if isSpace {
			if verifyInvite {
				q.bot.activateEnrollmentForVerifiedSpace(ctx, req.RoomID, req.Inviter)
			}
			q.bot.StartSpaceWalk(req.RoomID)
		}
		q.bot.WakeSpaceEnrollment()
		return
	}

	q.log.Info().
		Str("room_id", string(req.RoomID)).
		Str("source", req.Source).
		Msg("joining room")

	if verifyInvite && !guard.beginProbation(req.RoomID, req.Inviter) {
		q.log.Info().Str("room_id", string(req.RoomID)).Msg("join skipped because the room is quarantined")
		return
	}

	joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cli := q.bot.Client()
	if cli == nil {
		if verifyInvite {
			guard.endProbation(req.RoomID)
		}
		q.handleJoinError(ctx, req, errors.New("matrix client is not connected"))
		return
	}
	_, err := cli.JoinRoom(joinCtx, string(req.RoomID), &mautrix.ReqJoinRoom{
		Via:    req.Via,
		Reason: req.Reason,
	})
	if err != nil {
		if verifyInvite {
			guard.endProbation(req.RoomID)
		}
		q.handleJoinError(ctx, req, err)
		return
	}

	// In transaction mode there is no full-state /sync response for a newly
	// joined room, so fetch its state explicitly before using the cache.
	q.bot.hydrateRoomState(joinCtx, req.RoomID)

	if verifyInvite {
		if !q.verifyInviteMembership(ctx, req) {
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
	isSpace := q.bot.isSpaceRoom(joinCtx, req.RoomID)
	if verifyInvite {
		// Stripped invite state may claim a room is a Space. Activation must
		// use the live create event, not that untrusted hint.
		isSpace = q.bot.isVerifiedSpaceRoom(ctx, req.RoomID)
	}
	if isSpace {
		if verifyInvite {
			q.bot.activateEnrollmentForVerifiedSpace(ctx, req.RoomID, req.Inviter)
		}
		q.bot.StartSpaceWalk(req.RoomID)
	}
	if q.bot.enrollment != nil {
		q.bot.enrollment.Wake()
	}
}

func (q *JoinQueue) verifyInviteMembership(ctx context.Context, req JoinRequest) bool {
	guard := q.bot.ensureInviteGuard()
	if reason, ok := q.bot.verifyJoinedInvite(ctx, req.RoomID, req.Inviter); ok {
		guard.endProbation(req.RoomID)
		q.bot.markInviteVerified(req.RoomID)
		q.log.Info().Str("room_id", string(req.RoomID)).Str("inviter", string(req.Inviter)).Msg("invite authority verified")
		return true
	} else {
		guard.rejectVerifiedInvite(req.RoomID, req.Inviter, reason)
		q.bot.markInviteBlocked(req.RoomID, reason)
		q.log.Warn().Str("room_id", string(req.RoomID)).Str("inviter", string(req.Inviter)).Str("reason", reason).Msg("rejecting invite after post-join authority check")
		leaveCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := q.bot.LeaveRoom(leaveCtx, req.RoomID, "invite authority verification failed: "+reason)
		cancel()
		if err != nil {
			q.log.Warn().Err(err).Str("room_id", string(req.RoomID)).Msg("failed to leave after rejected invite; retry queued")
		} else {
			guard.clearQuarantine(req.RoomID)
			q.log.Info().Str("room_id", string(req.RoomID)).Str("inviter", string(req.Inviter)).Msg("left room after rejected invite verification")
		}
		return false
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

func (b *Bot) liveRoomType(ctx context.Context, roomID id.RoomID) (event.RoomType, bool) {
	cli := b.Client()
	if cli == nil {
		return "", false
	}
	var create event.CreateEventContent
	if err := cli.StateEvent(ctx, roomID, event.StateCreate, "", &create); err != nil {
		return "", false
	}
	return create.Type, true
}

// isVerifiedSpaceRoom checks the live create event. Unlike isSpaceRoom it does
// not trust a cached type derived from stripped invite state.
func (b *Bot) isVerifiedSpaceRoom(ctx context.Context, roomID id.RoomID) bool {
	if b.Client() == nil {
		info, ok := b.roomInfo(roomID)
		return ok && info.Type == pb.RoomTypeSpace
	}
	roomType, ok := b.liveRoomType(ctx, roomID)
	return ok && roomType == event.RoomTypeSpace
}

// isSpaceRoom fetches the create event to determine the room type. The state
// cache may not have caught up yet right after a join.
func (b *Bot) isSpaceRoom(ctx context.Context, roomID id.RoomID) bool {
	if info, ok := b.roomInfo(roomID); ok && info.Type == pb.RoomTypeSpace {
		return true
	}
	roomType, ok := b.liveRoomType(ctx, roomID)
	return ok && roomType == event.RoomTypeSpace
}

// resumePendingJoins requeues space children that were not joined before a
// restart. Manual invite approvals are never resumed automatically.
func (b *Bot) resumePendingJoins(ctx context.Context) {
	records, err := findAllByFilter(b.app, pb.CollectionSpaceChildren,
		"join_status = {:pending} || join_status = {:failed}",
		"child_id",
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
