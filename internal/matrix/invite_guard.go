// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"sync"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const inviteFailureCooldown = time.Hour

// Invite verification state is encoded in the existing status/decided_by/error
// columns. There is no parallel set of verification flags to drift from them.
const (
	inviteDecisionVerification = "verification"
	inviteDecisionPostJoin     = "post-join verification"
)

type inviteCooldownKey struct {
	roomID  id.RoomID
	inviter id.UserID
}

type inviteRoomPhase uint8

const (
	inviteRoomProbation inviteRoomPhase = iota + 1
	inviteRoomQuarantine
)

// inviteRoomState is the single in-memory state for temporary invite joins.
// A room is either under probation while authority is checked, or quarantined
// while Butler removes itself after a failed check.
type inviteRoomState struct {
	roomID   id.RoomID
	phase    inviteRoomPhase
	inviter  id.UserID
	reason   string
	attempts int
	nextAt   time.Time
}

// InviteGuard keeps the short-lived verification state for invites. Only the
// cooldown and temporary room membership state live here; everything that must
// survive a restart is stored with the invite itself.
type InviteGuard struct {
	mu        sync.Mutex
	now       func() time.Time
	cooldowns map[inviteCooldownKey]time.Time
	rooms     map[id.RoomID]inviteRoomState
}

func newInviteGuard() *InviteGuard {
	return &InviteGuard{
		now:       time.Now,
		cooldowns: make(map[inviteCooldownKey]time.Time),
		rooms:     make(map[id.RoomID]inviteRoomState),
	}
}

func (g *InviteGuard) beginProbation(roomID id.RoomID, inviter id.UserID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.rooms[roomID]; exists {
		return false
	}
	g.rooms[roomID] = inviteRoomState{roomID: roomID, phase: inviteRoomProbation, inviter: inviter}
	return true
}

func (g *InviteGuard) endProbation(roomID id.RoomID) {
	g.mu.Lock()
	if state, ok := g.rooms[roomID]; ok && state.phase == inviteRoomProbation {
		delete(g.rooms, roomID)
	}
	g.mu.Unlock()
}

// blocked reports whether events and commands from the room must be ignored
// until membership is verified or removed.
func (g *InviteGuard) blocked(roomID id.RoomID) bool {
	g.mu.Lock()
	_, ok := g.rooms[roomID]
	g.mu.Unlock()
	return ok
}

func (g *InviteGuard) isQuarantined(roomID id.RoomID) bool {
	g.mu.Lock()
	state, ok := g.rooms[roomID]
	g.mu.Unlock()
	return ok && state.phase == inviteRoomQuarantine
}

func (g *InviteGuard) cooldownActive(roomID id.RoomID, inviter id.UserID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := inviteCooldownKey{roomID: roomID, inviter: inviter}
	until, ok := g.cooldowns[key]
	if !ok {
		return false
	}
	if !g.now().Before(until) {
		delete(g.cooldowns, key)
		return false
	}
	return true
}

// rejectVerifiedInvite records the one-hour in-memory cooldown and transitions
// the room to quarantine until Butler has actually left it.
func (g *InviteGuard) rejectVerifiedInvite(roomID id.RoomID, inviter id.UserID, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if inviter != "" {
		g.cooldowns[inviteCooldownKey{roomID: roomID, inviter: inviter}] = g.now().Add(inviteFailureCooldown)
	}
	g.setQuarantineLocked(roomID, inviter, reason)
}

func (g *InviteGuard) quarantineOnly(roomID id.RoomID, inviter id.UserID, reason string) {
	g.mu.Lock()
	g.setQuarantineLocked(roomID, inviter, reason)
	g.mu.Unlock()
}

func (g *InviteGuard) setQuarantineLocked(roomID id.RoomID, inviter id.UserID, reason string) {
	g.rooms[roomID] = inviteRoomState{
		roomID:  roomID,
		phase:   inviteRoomQuarantine,
		inviter: inviter,
		reason:  reason,
		nextAt:  g.now(),
	}
}

func (g *InviteGuard) clearQuarantine(roomID id.RoomID) {
	g.mu.Lock()
	if state, ok := g.rooms[roomID]; ok && state.phase == inviteRoomQuarantine {
		delete(g.rooms, roomID)
	}
	g.mu.Unlock()
}

func (g *InviteGuard) dueQuarantines() []inviteRoomState {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	var due []inviteRoomState
	for _, state := range g.rooms {
		if state.phase == inviteRoomQuarantine && !state.nextAt.After(now) {
			due = append(due, state)
		}
	}
	return due
}

func (g *InviteGuard) retryQuarantine(roomID id.RoomID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	state, ok := g.rooms[roomID]
	if !ok || state.phase != inviteRoomQuarantine {
		return
	}
	state.attempts++
	delay := time.Duration(state.attempts) * 5 * time.Second
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	state.nextAt = g.now().Add(delay)
	g.rooms[roomID] = state
}

func (g *InviteGuard) cleanupCooldowns() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for key, until := range g.cooldowns {
		if !now.Before(until) {
			delete(g.cooldowns, key)
		}
	}
}

// runInviteGuard retries leaving rooms whose post-join authority check failed.
// It is intentionally separate from the join queue so a failed leave can never
// allow normal room processing to resume.
func (b *Bot) runInviteGuard(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		guard := b.inviteGuard
		if guard == nil {
			continue
		}
		guard.cleanupCooldowns()
		for _, entry := range guard.dueQuarantines() {
			if ctx.Err() != nil {
				return
			}
			if info, ok := b.roomInfo(entry.roomID); ok && info.Membership != event.MembershipJoin {
				guard.clearQuarantine(entry.roomID)
				continue
			}
			leaveCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := b.LeaveRoom(leaveCtx, entry.roomID, "invite authority verification failed: "+entry.reason)
			cancel()
			if err != nil {
				guard.retryQuarantine(entry.roomID)
				b.log.Warn().Err(err).
					Str("room_id", string(entry.roomID)).
					Str("inviter", string(entry.inviter)).
					Msg("failed to leave room after rejected invite verification; retrying")
				continue
			}
			guard.clearQuarantine(entry.roomID)
			b.log.Info().
				Str("room_id", string(entry.roomID)).
				Str("inviter", string(entry.inviter)).
				Msg("left room after rejected invite verification")
		}
	}
}
