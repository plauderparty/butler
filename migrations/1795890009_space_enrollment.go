// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upSpaceEnrollment, downSpaceEnrollment, "1795890009_space_enrollment.go")
}

func upSpaceEnrollment(app core.App) error {
	enrollments := core.NewBaseCollection(pb.CollectionEnrollments)
	enrollments.Fields.Add(
		text(pb.FieldSpaceID, true),
		boolean(pb.FieldEnabled),
		text(pb.FieldChangedBy, false),
		date(pb.FieldChangedAt),
		date(pb.FieldLastScanAt),
		text(pb.FieldLastError, false),
	)
	enrollments.AddIndex("idx_enrollments_space", true, "space_id", "")
	if err := createCollection(app, enrollments); err != nil {
		return err
	}

	targets := core.NewBaseCollection(pb.CollectionEnrollTargets)
	targets.Fields.Add(
		text(pb.FieldSpaceID, true),
		text(pb.FieldRoomID, true),
		selectOne(pb.FieldStatus,
			pb.EnrollTargetEligible, pb.EnrollTargetPendingJoin,
			pb.EnrollTargetNeedsInvite, pb.EnrollTargetNoParent,
			pb.EnrollTargetNoPerm, pb.EnrollTargetLeft),
		text(pb.FieldLastError, false),
	)
	targets.AddIndex("idx_enroll_targets_unique", true, "space_id,room_id", "")
	targets.AddIndex("idx_enroll_targets_room", false, "room_id", "")
	if err := createCollection(app, targets); err != nil {
		return err
	}

	joins := core.NewBaseCollection(pb.CollectionEnrollJoins)
	joins.Fields.Add(
		text(pb.FieldSpaceID, true),
		text(pb.FieldRoomID, true),
		text(pb.FieldUserID, true),
		selectOne(pb.FieldStatus,
			pb.EnrollJoinPending, pb.EnrollJoinJoined, pb.EnrollJoinSkipped,
			pb.EnrollJoinFailed, pb.EnrollJoinDead),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		text(pb.FieldLastError, false),
	)
	joins.AddIndex("idx_enroll_joins_unique", true, "space_id,room_id,user_id", "")
	joins.AddIndex("idx_enroll_joins_status", false, "status", "")
	joins.AddIndex("idx_enroll_joins_next", false, "next_attempt_at", "")
	if err := createCollection(app, joins); err != nil {
		return err
	}
	return nil
}

func downSpaceEnrollment(app core.App) error {
	for _, name := range []string{
		pb.CollectionEnrollJoins,
		pb.CollectionEnrollTargets,
		pb.CollectionEnrollments,
	} {
		if err := dropCollection(app, name); err != nil {
			return err
		}
	}
	return nil
}
