// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"net/http"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// ---------------------------------------------------------------------------
// Enrollment work and forced joins
// ---------------------------------------------------------------------------

func (s *SpaceEnrollment) queueTargetMembers(ctx context.Context, enrollment *core.Record, target id.RoomID) {
	spaceID := id.RoomID(enrollment.GetString(pb.FieldSpaceID))
	existing := make(map[id.UserID]struct{})
	if records, err := findAllByFilter(s.bot.app, pb.CollectionEnrollJoins,
		"space_id = {:space} && room_id = {:room}", "user_id",
		map[string]any{"space": string(spaceID), "room": string(target)}); err == nil {
		for _, rec := range records {
			existing[id.UserID(rec.GetString(pb.FieldUserID))] = struct{}{}
		}
	}
	collection, err := s.bot.app.FindCollectionByNameOrId(pb.CollectionEnrollJoins)
	if err != nil {
		return
	}
	for _, userID := range s.bot.enrollmentMembers(spaceID) {
		if ctx.Err() != nil {
			return
		}
		if _, ok := existing[userID]; ok {
			continue
		}
		if !s.createJoinWork(collection, spaceID, userID, target) {
			continue
		}
		existing[userID] = struct{}{}
	}
}

func (s *SpaceEnrollment) createJoinWork(collection *core.Collection, spaceID id.RoomID, userID id.UserID, roomID id.RoomID) bool {
	if userID == "" || userID == s.bot.UserID() || serverName(userID) != serverName(s.bot.UserID()) {
		return false
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldSpaceID, string(spaceID))
	rec.Set(pb.FieldRoomID, string(roomID))
	rec.Set(pb.FieldUserID, string(userID))
	rec.Set(pb.FieldStatus, pb.EnrollJoinPending)
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldNextAttemptAt, s.now().UTC())
	if err := s.bot.app.Save(rec); err != nil {
		return false
	}
	s.log.Debug().
		Str("space_id", string(spaceID)).
		Str("room_id", string(roomID)).
		Str("user_id", string(userID)).
		Msg("enrollment join queued")
	return true
}

func (s *SpaceEnrollment) processDueJoins(ctx context.Context) (joined, skipped, failed int) {
	for {
		now := s.now().UTC()
		records, err := s.bot.app.FindRecordsByFilter(pb.CollectionEnrollJoins,
			"(status = {:pending} || status = {:failed}) && next_attempt_at <= {:now}",
			"next_attempt_at", enrollmentJoinBatch, 0,
			map[string]any{"pending": pb.EnrollJoinPending, "failed": pb.EnrollJoinFailed, "now": pb.FilterDate(now)})
		if err != nil {
			s.log.Debug().Err(err).Msg("failed to load enrollment join work")
			return joined, skipped, failed
		}
		if len(records) == 0 {
			return joined, skipped, failed
		}
		for _, work := range records {
			if ctx.Err() != nil {
				return joined, skipped, failed
			}
			spaceID := id.RoomID(work.GetString(pb.FieldSpaceID))
			roomID := id.RoomID(work.GetString(pb.FieldRoomID))
			userID := id.UserID(work.GetString(pb.FieldUserID))
			enrollment, err := s.enrollmentBySpace(spaceID)
			if err != nil || !enrollment.GetBool(pb.FieldEnabled) {
				if !s.deferJoin(work, time.Hour) {
					return joined, skipped, failed
				}
				continue
			}
			rootInfo, rootOK := s.bot.roomInfo(spaceID)
			if !rootOK || rootInfo.Membership != event.MembershipJoin {
				if !s.deferJoin(work, time.Hour) {
					return joined, skipped, failed
				}
				continue
			}
			target, err := s.findTarget(spaceID, roomID)
			if err != nil || target.GetString(pb.FieldStatus) != pb.EnrollTargetEligible {
				if !s.deferJoin(work, time.Hour) {
					return joined, skipped, failed
				}
				continue
			}
			targetInfo, targetOK := s.bot.roomInfo(roomID)
			if !targetOK || targetInfo.Membership != event.MembershipJoin {
				if !s.deferJoin(work, time.Hour) {
					return joined, skipped, failed
				}
				continue
			}
			if !s.bot.canForceJoin(targetInfo) {
				if !s.deferJoin(work, time.Hour) {
					return joined, skipped, failed
				}
				continue
			}
			if membership, known := s.bot.enrollmentMembership(roomID, userID); known {
				switch membership {
				case event.MembershipJoin:
					if !s.markJoin(work, pb.EnrollJoinJoined, "") {
						return joined, skipped, failed
					}
					s.log.Debug().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("user already joined enrolled room")
					joined++
					continue
				case event.MembershipInvite:
					if !s.markJoin(work, pb.EnrollJoinSkipped, "user is already invited to the room") {
						return joined, skipped, failed
					}
					s.log.Debug().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("enrollment join skipped because the user already has an invite")
					skipped++
					continue
				case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
					if !s.markJoin(work, pb.EnrollJoinSkipped, "user is not eligible to be added: "+string(membership)) {
						return joined, skipped, failed
					}
					s.log.Debug().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Str("membership", string(membership)).Msg("enrollment join skipped")
					skipped++
					continue
				}
			}
			if rootMembership, known := s.bot.enrollmentMembership(spaceID, userID); !known || rootMembership != event.MembershipJoin {
				// The user left the authorising space before work ran. Removing
				// the row lets a future rejoin create fresh work without
				// re-adding someone who already left a target room.
				if err := s.bot.app.Delete(work); err != nil {
					s.log.Warn().Err(err).Str("space_id", string(spaceID)).Str("user_id", string(userID)).Msg("failed to remove enrollment work after user left space")
					return joined, skipped, failed
				}
				s.log.Debug().Str("space_id", string(spaceID)).Str("user_id", string(userID)).Msg("enrollment work removed after user left space")
				skipped++
				continue
			}
			joinCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err = s.adminJoiner().JoinLocalUser(joinCtx, roomID, userID)
			cancel()
			if err == nil {
				if !s.markJoin(work, pb.EnrollJoinJoined, "") {
					return joined, skipped, failed
				}
				s.log.Debug().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("user added to enrolled room")
				joined++
				continue
			}
			if errors.Is(err, ErrNotServerAdmin) || errors.Is(err, ErrAdminUnsupported) {
				s.invalidateCapability(err)
				s.log.Info().Err(err).Msg("stopping enrollment join batch: admin capability lost")
				return joined, skipped, failed
			}
			status, permanent := classifyAdminJoinError(err)
			if !permanent && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
				if checkErr := s.checkAdminCapability(ctx, true); checkErr != nil {
					return joined, skipped, failed
				}
			}
			if permanent {
				if !s.markJoin(work, pb.EnrollJoinSkipped, err.Error()) {
					return joined, skipped, failed
				}
				s.log.Info().Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Str("reason", err.Error()).Msg("enrollment join skipped")
				skipped++
				continue
			}
			attempts := work.GetInt(pb.FieldAttempts) + 1
			work.Set(pb.FieldAttempts, attempts)
			work.Set(pb.FieldLastError, err.Error())
			if attempts >= enrollmentMaxAttempts {
				work.Set(pb.FieldStatus, pb.EnrollJoinDead)
				work.Set(pb.FieldNextAttemptAt, time.Time{})
				s.log.Warn().Err(err).Str("space_id", string(spaceID)).Str("room_id", string(roomID)).Str("user_id", string(userID)).Msg("enrollment join failed permanently")
				failed++
			} else {
				work.Set(pb.FieldStatus, pb.EnrollJoinFailed)
				delay := time.Duration(1<<attempts) * time.Minute
				if wait, ok := retryAfter(err); ok && wait > delay {
					delay = wait
				}
				work.Set(pb.FieldNextAttemptAt, s.now().UTC().Add(delay))
				s.log.Debug().Err(err).Str("room_id", string(roomID)).Str("user_id", string(userID)).Dur("retry_in", delay).Msg("enrollment join will retry")
				failed++
			}
			if saveErr := s.bot.app.Save(work); saveErr != nil {
				s.log.Warn().Err(saveErr).Msg("failed to save enrollment join retry")
				return joined, skipped, failed
			}
		}
		if len(records) < enrollmentJoinBatch {
			return joined, skipped, failed
		}
	}
}

func (s *SpaceEnrollment) deferJoin(work *core.Record, delay time.Duration) bool {
	work.Set(pb.FieldNextAttemptAt, s.now().UTC().Add(delay))
	if err := s.bot.app.Save(work); err != nil {
		s.log.Warn().Err(err).Msg("failed to defer enrollment join work")
		return false
	}
	return true
}

func classifyAdminJoinError(err error) (status int, permanent bool) {
	var httpErr mautrix.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.Response != nil {
			status = httpErr.Response.StatusCode
		}
		switch status {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed:
			return status, true
		case http.StatusForbidden:
			// Permission may be restored. Retry with backoff and let the
			// hourly target scan stop attempts if the room is no longer eligible.
			return status, false
		case http.StatusTooManyRequests:
			return status, false
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, false
	}
	return status, false
}

func (s *SpaceEnrollment) invalidateCapability(err error) {
	s.adminMu.Lock()
	s.adminChecked = s.now()
	s.adminErr = err
	s.adminMu.Unlock()
}

func (s *SpaceEnrollment) markJoin(work *core.Record, status, reason string) bool {
	work.Set(pb.FieldStatus, status)
	work.Set(pb.FieldNextAttemptAt, time.Time{})
	work.Set(pb.FieldLastError, reason)
	if err := s.bot.app.Save(work); err != nil {
		s.log.Warn().Err(err).Msg("failed to save enrollment join result")
		return false
	}
	return true
}

func (s *SpaceEnrollment) findTarget(spaceID id.RoomID, roomID id.RoomID) (*core.Record, error) {
	return s.bot.app.FindFirstRecordByFilter(pb.CollectionEnrollTargets,
		"space_id = {:space} && room_id = {:room}",
		map[string]any{"space": string(spaceID), "room": string(roomID)})
}

// EnrollmentStatus is the stable admin-facing snapshot of one enrollment.
// Both the command and the superuser HTTP API use this type.
type EnrollmentStatus struct {
	SpaceID      string         `json:"space_id"`
	Active       bool           `json:"active"`
	ChangedBy    string         `json:"changed_by,omitempty"`
	ChangedAt    time.Time      `json:"changed_at,omitempty"`
	LastScanAt   time.Time      `json:"last_scan_at,omitempty"`
	LastError    string         `json:"last_error,omitempty"`
	Targets      map[string]int `json:"targets"`
	Joins        map[string]int `json:"joins"`
	AdminCapable bool           `json:"admin_capable"`
	AdminError   string         `json:"admin_error,omitempty"`
}

func (s *SpaceEnrollment) statusCounts(collection string, spaceID id.RoomID, statuses []string) map[string]int {
	out := make(map[string]int)
	for _, status := range statuses {
		count, err := s.bot.app.CountRecords(collection,
			dbx.NewExp("space_id = {:space} && status = {:status}",
				dbx.Params{"space": string(spaceID), "status": status}))
		if err == nil && count > 0 {
			out[status] = int(count)
		}
	}
	return out
}

// Status returns a safe admin-facing snapshot of an enrollment.
func (s *SpaceEnrollment) Status(spaceID id.RoomID) EnrollmentStatus {
	result := EnrollmentStatus{
		SpaceID: string(spaceID),
		Targets: map[string]int{},
		Joins:   map[string]int{},
	}
	if rec, err := s.enrollmentBySpace(spaceID); err == nil {
		result.Active = rec.GetBool(pb.FieldEnabled)
		result.ChangedBy = rec.GetString(pb.FieldChangedBy)
		result.ChangedAt = pb.TimeOf(rec, pb.FieldChangedAt)
		result.LastScanAt = pb.TimeOf(rec, pb.FieldLastScanAt)
		result.LastError = rec.GetString(pb.FieldLastError)
	}
	result.Targets = s.statusCounts(pb.CollectionEnrollTargets, spaceID, pb.EnrollTargetStatuses)
	result.Joins = s.statusCounts(pb.CollectionEnrollJoins, spaceID, pb.EnrollJoinStatuses)
	s.adminMu.Lock()
	result.AdminCapable = s.adminErr == nil && !s.adminChecked.IsZero()
	if s.adminErr != nil {
		result.AdminError = s.adminErr.Error()
	}
	s.adminMu.Unlock()
	return result
}
