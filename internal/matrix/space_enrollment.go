// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

const (
	enrollmentReconcileInterval = time.Hour
	enrollmentAdminCheckTTL     = 5 * time.Minute
	enrollmentMaxRooms          = 1000
	enrollmentJoinBatch         = 100
	enrollmentMaxAttempts       = 5
)

// SpaceEnrollment owns automatic membership enrollment for spaces the bot was
// explicitly invited to by a verified space administrator.
type SpaceEnrollment struct {
	bot          *Bot
	log          zerolog.Logger
	wake         chan struct{}
	now          func() time.Time
	mu           sync.Mutex
	activationMu sync.Mutex
	admin        AdminJoiner

	adminMu      sync.Mutex
	adminChecked time.Time
	adminErr     error

	lastCapabilityLog string

	parentMu   sync.Mutex
	parentSeen map[spaceParentKey]bool
}

type spaceParentKey struct {
	child  id.RoomID
	parent id.RoomID
}

func newSpaceEnrollment(b *Bot) *SpaceEnrollment {
	s := &SpaceEnrollment{
		bot:        b,
		log:        b.log.With().Str("component", "space_enrollment").Logger(),
		wake:       make(chan struct{}, 1),
		now:        time.Now,
		parentSeen: make(map[spaceParentKey]bool),
	}
	s.admin = newTuwunelAdminJoiner(b)
	return s
}

func (s *SpaceEnrollment) adminJoiner() AdminJoiner {
	s.adminMu.Lock()
	defer s.adminMu.Unlock()
	return s.admin
}

func (s *SpaceEnrollment) SetAdminJoiner(j AdminJoiner) {
	s.adminMu.Lock()
	s.admin = j
	s.adminChecked = time.Time{}
	s.adminErr = nil
	s.adminMu.Unlock()
}

func (s *SpaceEnrollment) Wake() {
	if s == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *SpaceEnrollment) Run(ctx context.Context) {
	initial := time.NewTimer(10 * time.Second)
	defer initial.Stop()
	ticker := time.NewTicker(enrollmentReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
			s.ProcessOnce(ctx)
		case <-ticker.C:
			s.ProcessOnce(ctx)
		case <-s.wake:
			// Collapse bursts of membership and child events into one pass.
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			s.ProcessOnce(ctx)
		}
	}
}

// ProcessOnce reconciles all enabled enrollments and dispatches eligible
// forced joins. It is safe to call from tests and the periodic worker.
func (s *SpaceEnrollment) ProcessOnce(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := findAllByFilter(s.bot.app, pb.CollectionEnrollments,
		"enabled = true", "space_id", nil)
	if err != nil {
		s.log.Debug().Err(err).Msg("failed to load space enrollments")
		return
	}
	if len(records) == 0 {
		return
	}

	started := s.now()
	targets, discovered, reconcileErrors := 0, 0, 0
	for _, rec := range records {
		if ctx.Err() != nil {
			return
		}
		n, changed, err := s.reconcileTargets(ctx, rec)
		targets += n
		if changed {
			discovered++
		}
		if err != nil {
			s.log.Warn().Err(err).Str("space_id", rec.GetString(pb.FieldSpaceID)).Msg("space enrollment reconciliation failed")
			_, _ = s.bot.app.DB().NewQuery(
				"UPDATE space_enrollments SET last_scan_at = {:at}, last_error = {:err} WHERE space_id = {:space}").
				Bind(dbx.Params{
					"at": pb.FilterDate(s.now().UTC()), "err": err.Error(), "space": rec.GetString(pb.FieldSpaceID),
				}).Execute()
			reconcileErrors++
		}
	}

	capable := true
	if err := s.checkAdminCapability(ctx, false); err != nil {
		capable = false
	}
	joined, skippedJoins, failed := 0, 0, 0
	if capable {
		joined, skippedJoins, failed = s.processDueJoins(ctx)
	}
	s.log.Info().
		Int("enrollments", len(records)).
		Int("targets", targets).
		Int("targets_changed", discovered).
		Int("reconcile_errors", reconcileErrors).
		Bool("admin_api", capable).
		Int("joined", joined).
		Int("joins_skipped", skippedJoins).
		Int("joins_failed", failed).
		Dur("duration", s.now().Sub(started)).
		Msg("space enrollment reconciliation complete")
}

// Activate records automatic enrollment for a Space after its verified invite
// was accepted. It is idempotent and never re-enables an explicit disable.
func (s *SpaceEnrollment) Activate(ctx context.Context, spaceID id.RoomID, actor id.UserID) {
	if s == nil || spaceID == "" || actor == "" {
		return
	}
	s.activationMu.Lock()
	defer s.activationMu.Unlock()
	s.activateLocked(ctx, spaceID, actor)
}

func (s *SpaceEnrollment) activateLocked(_ context.Context, spaceID id.RoomID, actor id.UserID) {
	if rec, err := s.enrollmentBySpace(spaceID); err == nil {
		if !rec.GetBool(pb.FieldEnabled) {
			s.log.Info().Str("space_id", string(spaceID)).Msg("space enrollment remains disabled after a new invite")
		}
		return
	}
	collection, err := s.bot.app.FindCollectionByNameOrId(pb.CollectionEnrollments)
	if err != nil {
		s.log.Warn().Err(err).Msg("space enrollment collection missing")
		return
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldSpaceID, string(spaceID))
	rec.Set(pb.FieldEnabled, true)
	rec.Set(pb.FieldChangedBy, string(actor))
	rec.Set(pb.FieldChangedAt, s.now().UTC())
	if err := s.bot.app.Save(rec); err != nil {
		s.log.Warn().Err(err).Str("space_id", string(spaceID)).Msg("failed to activate space enrollment")
		return
	}
	s.log.Info().Str("space_id", string(spaceID)).Str("actor", string(actor)).Msg("space enrollment activated by verified space invite")
	s.Wake()
}

// SetEnabled lets a current space administrator pause or resume enrollment.
// Manual enabling is allowed; disabling is sticky against later invites.
func (s *SpaceEnrollment) SetEnabled(_ context.Context, spaceID id.RoomID, enabled bool, actor id.UserID) error {
	s.activationMu.Lock()
	defer s.activationMu.Unlock()
	rec, err := s.enrollmentBySpace(spaceID)
	if err != nil {
		if !enabled {
			return fmt.Errorf("space enrollment is not active for %s", spaceID)
		}
		collection, cerr := s.bot.app.FindCollectionByNameOrId(pb.CollectionEnrollments)
		if cerr != nil {
			return cerr
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldSpaceID, string(spaceID))
	}
	now := s.now().UTC()
	rec.Set(pb.FieldEnabled, enabled)
	rec.Set(pb.FieldChangedBy, string(actor))
	rec.Set(pb.FieldChangedAt, now)
	if err := s.bot.app.Save(rec); err != nil {
		return err
	}
	s.log.Info().Str("space_id", string(spaceID)).Str("actor", string(actor)).Bool("enabled", enabled).Msg("space enrollment changed")
	if enabled {
		s.Wake()
	}
	return nil
}

func (s *SpaceEnrollment) enrollmentBySpace(spaceID id.RoomID) (*core.Record, error) {
	return s.bot.app.FindFirstRecordByFilter(pb.CollectionEnrollments,
		"space_id = {:space}", map[string]any{"space": string(spaceID)})
}

func (s *SpaceEnrollment) checkAdminCapability(ctx context.Context, force bool) error {
	now := s.now()
	s.adminMu.Lock()
	if !force && !s.adminChecked.IsZero() && now.Sub(s.adminChecked) < enrollmentAdminCheckTTL {
		err := s.adminErr
		s.adminMu.Unlock()
		return err
	}
	joiner := s.admin
	s.adminMu.Unlock()
	if joiner == nil {
		return errors.New("no admin join capability configured")
	}

	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := joiner.Check(checkCtx)
	cancel()
	s.adminMu.Lock()
	s.adminChecked = now
	s.adminErr = err
	s.adminMu.Unlock()
	state := "ok"
	if errors.Is(err, ErrNotServerAdmin) {
		state = "not_server_admin"
	} else if errors.Is(err, ErrAdminUnsupported) {
		state = "unsupported"
	} else if err != nil {
		state = "unavailable"
	}
	s.adminMu.Lock()
	changed := state != s.lastCapabilityLog
	s.lastCapabilityLog = state
	s.adminMu.Unlock()
	if changed {
		switch {
		case err == nil:
			s.log.Info().Msg("homeserver admin join capability is available")
		case errors.Is(err, ErrNotServerAdmin):
			s.log.Info().Msg("space enrollment cannot force joins because Butler is not a homeserver administrator")
		case errors.Is(err, ErrAdminUnsupported):
			s.log.Warn().Err(err).Msg("space enrollment cannot force joins because the admin join API is unavailable")
		default:
			s.log.Warn().Err(err).Msg("space enrollment admin capability check failed")
		}
	}
	return err
}

// ---------------------------------------------------------------------------
// Membership and bot integration helpers
// ---------------------------------------------------------------------------

func (b *Bot) enrollmentMembers(spaceID id.RoomID) []id.UserID {
	seen := make(map[id.UserID]struct{})
	b.roomsMu.RLock()
	for userID, member := range b.members[spaceID] {
		if member.Membership == event.MembershipJoin {
			seen[userID] = struct{}{}
		}
	}
	b.roomsMu.RUnlock()
	records, _ := findAllByFilter(b.app, pb.CollectionRoomMembers,
		"room_id = {:room} && membership = {:join}", "user_id",
		map[string]any{"room": string(spaceID), "join": string(event.MembershipJoin)})
	for _, rec := range records {
		seen[id.UserID(rec.GetString(pb.FieldUserID))] = struct{}{}
	}
	out := make([]id.UserID, 0, len(seen))
	for userID := range seen {
		if userID != b.UserID() && serverName(userID) == serverName(b.UserID()) {
			out = append(out, userID)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (b *Bot) enrollmentMembership(roomID id.RoomID, userID id.UserID) (event.Membership, bool) {
	b.roomsMu.RLock()
	if members := b.members[roomID]; members != nil {
		if member, ok := members[userID]; ok {
			b.roomsMu.RUnlock()
			return member.Membership, true
		}
	}
	b.roomsMu.RUnlock()
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionRoomMembers,
		"room_id = {:room} && user_id = {:user}",
		map[string]any{"room": string(roomID), "user": string(userID)})
	if err != nil {
		return "", false
	}
	return event.Membership(rec.GetString(pb.FieldMembership)), true
}

func (b *Bot) ensureEnrollment() *SpaceEnrollment {
	if b.enrollment != nil {
		return b.enrollment
	}
	b.enrollment = newSpaceEnrollment(b)
	return b.enrollment
}

// maybeActivateEnrollmentFromVerifiedInvite recovers activation when the live
// create event (rather than stripped state) was needed to confirm the room is
// a Space after a verified invite.
func (b *Bot) maybeActivateEnrollmentFromVerifiedInvite(roomID id.RoomID) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:room} && status = {:accepted} && decided_by = {:by}",
		map[string]any{
			"room":     string(roomID),
			"accepted": pb.InviteStatusAccepted,
			"by":       inviteDecisionPostJoin,
		})
	if err != nil {
		return
	}
	inviter := id.UserID(rec.GetString(pb.FieldInviter))
	if inviter == "" {
		return
	}
	b.activateEnrollmentForVerifiedSpace(context.Background(), roomID, inviter)
}

func (b *Bot) activateEnrollmentForVerifiedSpace(ctx context.Context, spaceID id.RoomID, inviter id.UserID) {
	s := b.ensureEnrollment()
	s.Activate(ctx, spaceID, inviter)
}

// WakeSpaceEnrollment asks the worker to reconcile after relevant state or
// membership changes. It never blocks the sync handler.
func (b *Bot) WakeSpaceEnrollment() {
	if b.enrollment != nil {
		b.enrollment.Wake()
	}
}

// SpaceEnrollmentStatus returns admin-only enrollment diagnostics.
func (b *Bot) SpaceEnrollmentStatus(spaceID id.RoomID) EnrollmentStatus {
	return b.ensureEnrollment().Status(spaceID)
}

// EnableSpaceEnrollment is called by a tool after target-space authority has
// been verified.
func (b *Bot) EnableSpaceEnrollment(ctx context.Context, spaceID id.RoomID, enabled bool, actor id.UserID) error {
	return b.ensureEnrollment().SetEnabled(ctx, spaceID, enabled, actor)
}
