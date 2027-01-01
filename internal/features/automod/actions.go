// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"fmt"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// liveChecker refreshes each room's metadata and verified parent lineage
// before asking the framework for the target's current effective role. It
// never authorizes from a warm projection.
type liveChecker struct {
	f        *Feature
	ctx      context.Context
	user     id.UserID
	prepared map[id.RoomID]error
	admins   map[id.RoomID]bool
}

func (f *Feature) newLiveChecker(ctx context.Context, user id.UserID) *liveChecker {
	return &liveChecker{
		f: f, ctx: ctx, user: user,
		prepared: make(map[id.RoomID]error), admins: make(map[id.RoomID]bool),
	}
}

func (c *liveChecker) prepare(roomID id.RoomID) error {
	return c.prepareDepth(roomID, map[id.RoomID]bool{}, 0)
}

func (c *liveChecker) prepareDepth(roomID id.RoomID, seen map[id.RoomID]bool, depth int) error {
	if err, ok := c.prepared[roomID]; ok {
		return err
	}
	if depth > 32 {
		c.prepared[roomID] = fmt.Errorf("room hierarchy exceeds moderation depth")
		return c.prepared[roomID]
	}
	if seen[roomID] {
		return fmt.Errorf("room hierarchy cycle while checking moderation role")
	}
	seen[roomID] = true
	defer delete(seen, roomID)
	if c.f.host.Rooms().Protected(roomID) {
		err := framework.ErrProtectedRoom
		c.prepared[roomID] = err
		return err
	}
	if err := c.f.host.Rooms().RefreshMetadata(c.ctx, roomID); err != nil {
		c.prepared[roomID] = err
		return err
	}
	for _, parent := range c.f.host.Moderation().Parents(roomID) {
		if err := c.prepareDepth(parent, seen, depth+1); err != nil {
			c.prepared[roomID] = err
			return err
		}
	}
	c.prepared[roomID] = nil
	return nil
}

// isAdmin reports whether the target currently has Admin or Owner authority
// in roomID, including through a governing verified Space.
func (c *liveChecker) isAdmin(roomID id.RoomID) (bool, error) {
	if admin, ok := c.admins[roomID]; ok {
		return admin, nil
	}
	if err := c.prepare(roomID); err != nil {
		return false, err
	}
	admin := c.f.host.Authorize(c.ctx, c.user, framework.KindRoom, roomID, framework.Admin)
	c.admins[roomID] = admin
	if admin {
		c.f.rememberExemption(roomID, c.user)
	}
	return admin, nil
}

func (f *Feature) rememberExemption(roomID id.RoomID, userID id.UserID) {
	// Exemptions are only a short-lived hint for skipping future observations;
	// every actual enforcement still performs a live check.
	until := f.now().Add(30 * time.Second)
	f.mu.Lock()
	for _, state := range f.states {
		if user := state.users[userID]; user != nil {
			if user.exemptUntil == nil {
				user.exemptUntil = make(map[id.RoomID]time.Time)
			}
			user.exemptUntil[roomID] = until
		}
	}
	f.mu.Unlock()
}

func (f *Feature) filterLiveViolation(ctx context.Context, task *actionTask, policy Policy) (violation, *liveChecker) {
	checker := f.newLiveChecker(ctx, task.Key.User)
	allowed := func(roomID id.RoomID) bool {
		admin, err := checker.isAdmin(roomID)
		return err == nil && !admin
	}
	return filterViolation(task.Violation, allowed, policy), checker
}

func (f *Feature) runWarning(ctx context.Context, task *actionTask) {
	policy, ok := f.policyFor(task.Key.Community)
	if !ok {
		return
	}
	f.mu.Lock()
	state := f.states[task.Key.Community]
	var user *userState
	var warning *warningState
	var token string
	if state != nil {
		user = state.users[task.Key.User]
	}
	if user != nil && user.warning != nil && user.warning.Pending {
		warning = user.warning
		token = warning.Token
	}
	f.mu.Unlock()
	if warning == nil {
		return
	}
	filtered, checker := f.filterLiveViolation(ctx, task, policy)
	if filtered.empty() {
		f.clearPendingWarning(task.Key, token)
		return
	}
	roomID := task.TriggerRoom
	if !containsRoom(filtered.rooms(), roomID) || !f.warningRoomReady(ctx, checker, roomID, task.Key.User) {
		roomID = ""
		for _, candidate := range filtered.rooms() {
			if f.warningRoomReady(ctx, checker, candidate, task.Key.User) {
				roomID = candidate
				break
			}
		}
	}
	if roomID == "" {
		f.clearPendingWarning(task.Key, token)
		return
	}
	f.mu.Lock()
	if state := f.states[task.Key.Community]; state != nil {
		if u := state.users[task.Key.User]; u != nil && u.warning != nil && u.warning.Token == token {
			u.warning.Room = roomID
		}
	}
	f.mu.Unlock()
	const lead = "please stop spamming."
	const text = "Further duplicate spam, emoji flooding or upload flooding in this community within 10 minutes will result in a 24-hour ban and removal of your messages from the last 24 hours."
	if _, err := f.host.NotifyMention(ctx, roomID, task.Key.User, lead, text, func(result framework.NotifyResult) {
		f.onWarningDelivered(task.Key.Community, task.Key.User, token, result)
	}); err != nil {
		f.clearPendingWarning(task.Key, token)
		f.log.Warn().Err(err).Str("user_id", string(task.Key.User)).Msg("failed to queue automod warning")
	}
}

func (f *Feature) warningRoomReady(ctx context.Context, checker *liveChecker, roomID id.RoomID, userID id.UserID) bool {
	if roomID == "" || f.host.Rooms().Protected(roomID) {
		return false
	}
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		return false
	}
	admin, err := checker.isAdmin(roomID)
	if err != nil || admin {
		return false
	}
	member, known, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
	return err == nil && known && member.Membership == event.MembershipJoin
}

func (f *Feature) onWarningDelivered(community communityKey, userID id.UserID, token string, result framework.NotifyResult) {
	f.mu.Lock()
	if state := f.states[community]; state != nil {
		if user := state.users[userID]; user != nil && user.warning != nil && user.warning.Token == token && user.warning.Pending {
			if result.Err != nil {
				user.warning = nil
			} else {
				now := f.now()
				user.warning.Pending = false
				user.warning.DeliveredAt = now
				user.warning.ExpiresAt = now.Add(warningTTL)
			}
		}
	}
	f.mu.Unlock()
	f.Wake()
}

func (f *Feature) clearPendingWarning(key taskKey, token string) {
	f.mu.Lock()
	if state := f.states[key.Community]; state != nil {
		if user := state.users[key.User]; user != nil && user.warning != nil && user.warning.Token == token {
			user.warning = nil
		}
	}
	f.mu.Unlock()
}

func containsRoom(rooms []id.RoomID, roomID id.RoomID) bool {
	for _, candidate := range rooms {
		if candidate == roomID {
			return true
		}
	}
	return false
}

func (f *Feature) runBanTrigger(ctx context.Context, task *actionTask) {
	policy, ok := f.policyFor(task.Key.Community)
	if !ok {
		return
	}
	f.mu.Lock()
	state := f.states[task.Key.Community]
	var user *userState
	var token string
	if state != nil {
		user = state.users[task.Key.User]
	}
	if user != nil && user.banPending && user.warning != nil && !user.warning.Pending && !user.warning.DeliveredAt.IsZero() {
		token = user.warning.Token
	}
	f.mu.Unlock()
	if token == "" {
		f.clearBanPending(task.Key)
		return
	}
	filtered, checker := f.filterLiveViolation(ctx, task, policy)
	if filtered.empty() {
		f.clearBanPending(task.Key)
		return
	}
	existing, err := f.hasActiveObligation(ctx, task.Key.Community, task.Key.User)
	if err != nil || existing {
		f.clearBanPending(task.Key)
		return
	}
	now := f.now().UTC()
	rooms, err := f.host.Moderation().CoveredRooms(ctx, task.Key.Community.Kind, task.Key.Community.ID)
	if err != nil {
		f.log.Warn().Err(err).Str("community", string(task.Key.Community.ID)).Msg("automod could not resolve community rooms")
		f.clearBanPending(task.Key)
		return
	}
	candidates := make([]id.RoomID, 0, len(rooms))
	for _, roomID := range rooms {
		if f.host.Rooms().Protected(roomID) {
			continue
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			continue
		}
		admin, err := checker.isAdmin(roomID)
		if err != nil || admin {
			continue
		}
		candidates = append(candidates, roomID)
	}
	if len(candidates) == 0 {
		f.clearBanPending(task.Key)
		return
	}
	obligation, err := f.createObligation(ctx, task.Key.Community, task.Key.User, candidates, now, "")
	if err != nil {
		f.log.Warn().Err(err).Str("user_id", string(task.Key.User)).Msg("failed to record or schedule automod ban obligation")
		if obligation.ID == "" {
			f.clearBanPending(task.Key)
			return
		}
		// The obligation itself is durable; the reconciling loop will enqueue
		// any missing jobs after a failed enqueue.
	}
	f.mu.Lock()
	if state := f.states[task.Key.Community]; state != nil {
		if user := state.users[task.Key.User]; user != nil {
			user.banPending = false
			if user.warning != nil && user.warning.Token == token {
				user.warning = nil
			}
			user.obligationUntil = obligation.ExpiresAt
		}
	}
	f.mu.Unlock()
	f.Wake()
}

func (f *Feature) clearBanPending(key taskKey) {
	f.mu.Lock()
	if state := f.states[key.Community]; state != nil {
		if user := state.users[key.User]; user != nil {
			user.banPending = false
		}
	}
	f.mu.Unlock()
}

func (f *Feature) hasActiveObligation(ctx context.Context, community communityKey, userID id.UserID) (bool, error) {
	docs, err := f.obligations().List(ctx)
	if err != nil {
		return false, err
	}
	now := f.now()
	for _, doc := range docs {
		obligation, err := decodeObligation(doc.Value)
		if err != nil {
			continue
		}
		if obligation.CommunityKind == community.Kind && obligation.CommunityID == community.ID &&
			obligation.UserID == userID && !obligation.LiftSettled && now.Before(obligation.ExpiresAt) {
			return true, nil
		}
	}
	return false, nil
}
