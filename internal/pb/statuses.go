// SPDX-License-Identifier: GPL-3.0-or-later

package pb

// Enrollment status values in schema/iteration order. These are the single
// source of truth for select fields and status aggregation.
var (
	EnrollTargetStatuses = []string{
		EnrollTargetEligible, EnrollTargetPendingJoin, EnrollTargetNeedsInvite,
		EnrollTargetNoParent, EnrollTargetNoPerm, EnrollTargetLeft,
	}
	EnrollJoinStatuses = []string{
		EnrollJoinPending, EnrollJoinJoined, EnrollJoinSkipped,
		EnrollJoinFailed, EnrollJoinDead,
	}
)
