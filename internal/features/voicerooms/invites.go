// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

type inviteJob struct {
	RoomID  string `json:"room_id"`
	Owner   string `json:"owner"`
	SpaceID string `json:"space_id"`
	UserID  string `json:"user_id"`
}

type inviteResult struct {
	Mode string `json:"mode,omitempty"`
}

type forcedJoinState struct {
	checked   bool
	available bool
}

// roomAccessMode distinguishes direct membership from an invitation. Creation
// uses it to describe only access that was actually granted, while the invite
// worker records it with the completed job.
type roomAccessMode string

const (
	roomAccessJoined         roomAccessMode = "already-joined"
	roomAccessForced         roomAccessMode = "forced"
	roomAccessInvited        roomAccessMode = "invite"
	roomAccessAlreadyInvited roomAccessMode = "already-invited"
)

func (m roomAccessMode) joined() bool {
	return m == roomAccessJoined || m == roomAccessForced
}

type roomMembershipClass uint8

const (
	roomMembershipNone roomMembershipClass = iota
	roomMembershipJoined
	roomMembershipInvited
	roomMembershipBlocked
)

func classifyRoomMembership(membership event.Membership, known bool) roomMembershipClass {
	if !known {
		return roomMembershipNone
	}
	switch membership {
	case event.MembershipJoin:
		return roomMembershipJoined
	case event.MembershipInvite:
		return roomMembershipInvited
	default:
		return roomMembershipBlocked
	}
}

func (f *Feature) verifyRoomMembership(ctx context.Context, roomID id.RoomID, userID id.UserID, expected event.Membership) error {
	state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if !known || state.Membership != expected {
		return fmt.Errorf("verified membership of %s is %q, want %q", userID, state.Membership, expected)
	}
	return nil
}

func (f *Feature) inviteJobs() *framework.JobQueue {
	return f.host.Jobs(invitesQueue)
}

func (f *Feature) enqueueInvites(ctx context.Context, rec RoomRecord, users []id.UserID) (int, []id.UserID, error) {
	if len(users) == 0 {
		return 0, nil, nil
	}
	queued := 0
	created := make([]id.UserID, 0, len(users))
	var firstErr error
	for _, userID := range users {
		key := rec.RoomID + "|" + string(userID)
		payload := inviteJob{
			RoomID: rec.RoomID, Owner: rec.Owner, SpaceID: rec.SpaceID, UserID: string(userID),
		}
		wasCreated, err := f.inviteJobs().Enqueue(ctx, key, payload, 0)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !wasCreated {
			continue
		}
		created = append(created, userID)
		queued++
	}
	return queued, created, firstErr
}

func decodeInviteJob(job framework.Job) (inviteJob, bool) {
	var payload inviteJob
	if err := job.DecodePayload(&payload); err != nil || payload.RoomID == "" || payload.Owner == "" || payload.SpaceID == "" || payload.UserID == "" {
		return inviteJob{}, false
	}
	return payload, true
}

func (f *Feature) processInvites(ctx context.Context) {
	if !f.host.Ready() {
		return
	}
	jobs, err := f.inviteJobs().ClaimDue(ctx, f.now().UTC(), 50, 5*time.Minute)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load voice-room invitation jobs")
		return
	}
	if len(jobs) == 0 {
		return
	}
	forced := forcedJoinState{}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		f.processInvite(ctx, job, &forced)
	}
}

// grantRoomAccess directly joins a local user when the homeserver supports
// forced joins, then falls back to a regular invitation. The caller has
// already confirmed that the user is eligible for the room.
func (f *Feature) grantRoomAccess(
	ctx context.Context,
	roomID id.RoomID,
	userID id.UserID,
	forced *forcedJoinState,
	alreadyInvited bool,
	reason string,
) (roomAccessMode, error) {
	if !forced.checked {
		forced.checked = true
		forced.available, _ = f.host.Members().ForcedJoinAvailable(ctx)
	}
	if f.isLocalUser(userID) && forced.available {
		err := f.host.Members().JoinLocalUser(ctx, roomID, userID)
		if err == nil {
			if err := f.verifyRoomMembership(ctx, roomID, userID, event.MembershipJoin); err != nil {
				return "", err
			}
			return roomAccessForced, nil
		}
		if f.host.Members().IsCapabilityError(err) {
			f.host.Members().InvalidateForcedJoin()
			forced.available = false
		} else {
			return "", err
		}
	}
	if alreadyInvited {
		return roomAccessAlreadyInvited, nil
	}
	if err := f.host.Actions().Invite(ctx, roomID, userID, reason); err != nil {
		return "", err
	}
	if err := f.verifyRoomMembership(ctx, roomID, userID, event.MembershipInvite); err != nil {
		return "", err
	}
	return roomAccessInvited, nil
}

// grantCreatorAccess makes the requester's access part of room creation. It
// verifies the resulting membership so Butler never reports a room the
// requester cannot see or join.
func (f *Feature) grantCreatorAccess(ctx context.Context, roomID id.RoomID, owner id.UserID) (roomAccessMode, error) {
	state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, owner)
	if err != nil {
		return "", err
	}
	class := classifyRoomMembership(state.Membership, known)
	switch class {
	case roomMembershipJoined:
		return roomAccessJoined, nil
	case roomMembershipBlocked:
		return "", fmt.Errorf("requester is not eligible to join the new room: %s", state.Membership)
	}
	forced := forcedJoinState{}
	return f.grantRoomAccess(ctx, roomID, owner, &forced, class == roomMembershipInvited, "Temporary voice room owner access")
}

func (f *Feature) processInvite(ctx context.Context, job framework.Job, forced *forcedJoinState) {
	payload, ok := decodeInviteJob(job)
	if !ok {
		f.deleteInviteJob(ctx, job, "invalid job payload")
		return
	}
	owner := id.UserID(payload.Owner)
	roomID := id.RoomID(payload.RoomID)
	spaceID := id.RoomID(payload.SpaceID)
	userID := id.UserID(payload.UserID)
	if f.host.IsProtectedUser(userID) {
		f.deleteInviteJob(ctx, job, "user is a protected account")
		return
	}
	rec, exists, err := f.getRecord(ctx, owner)
	if err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	if !exists || rec.RoomID != payload.RoomID || rec.Closing {
		f.deleteInviteJob(ctx, job, "temporary voice room no longer exists")
		return
	}
	enabled, err := f.host.Enabled(framework.KindSpace, spaceID)
	if err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	if !enabled {
		f.deleteInviteJob(ctx, job, "temporary voice rooms are disabled for the Space")
		return
	}
	state, known, err := f.host.Rooms().RefreshMember(ctx, spaceID, userID)
	if err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	if !known || state.Membership != event.MembershipJoin {
		f.finishInvite(ctx, job, payload, framework.JobSkipped, "user is no longer a member of the Space", "")
		return
	}
	roomState, roomKnown, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
	if err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	class := classifyRoomMembership(roomState.Membership, roomKnown)
	switch class {
	case roomMembershipJoined:
		f.finishInvite(ctx, job, payload, framework.JobDone, "", string(roomAccessJoined))
		return
	case roomMembershipBlocked:
		f.finishInvite(ctx, job, payload, framework.JobSkipped, "user is not eligible: "+string(roomState.Membership), "")
		return
	}
	if !f.inviteActorLimit.Allow(payload.Owner) || !f.inviteGlobalLimit.Allow("global") {
		f.deferInvite(ctx, job, 2*time.Second)
		return
	}
	mode, err := f.grantRoomAccess(ctx, roomID, userID, forced, class == roomMembershipInvited, "Temporary voice room invitation")
	if err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	if mode == roomAccessAlreadyInvited {
		f.finishInvite(ctx, job, payload, framework.JobSkipped, "user already has an invitation", string(roomAccessInvited))
		return
	}
	f.finishInvite(ctx, job, payload, framework.JobDone, "", string(mode))
}

func (f *Feature) finishInvite(ctx context.Context, job framework.Job, payload inviteJob, status, reason, mode string) {
	job.Status = status
	job.LastError = reason
	if mode != "" {
		if raw, err := json.Marshal(inviteResult{Mode: mode}); err == nil {
			job.Result = raw
		}
	}
	if err := f.inviteJobs().Settle(ctx, job.ID); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to settle voice-room invite job")
	}
	log := f.log.With().Str("room_id", payload.RoomID).Str("user_id", payload.UserID).Str("job_id", job.ID).Logger()
	switch status {
	case framework.JobDone:
		log.Info().Str("mode", mode).Msg("voice-room invitation complete")
	case framework.JobSkipped:
		log.Info().Str("mode", mode).Str("reason", reason).Msg("voice-room invitation skipped")
	}
}

func (f *Feature) retryInvite(ctx context.Context, job framework.Job, payload inviteJob, err error) {
	attempts := job.Attempts + 1
	job.Attempts = attempts
	job.LastError = err.Error()
	if attempts >= maxJobAttempts {
		if delErr := f.inviteJobs().Delete(ctx, job.ID); delErr != nil {
			f.log.Warn().Err(delErr).Str("job_id", job.ID).Msg("failed to settle terminal voice-room invite job")
		}
		f.log.Warn().Err(err).Str("room_id", payload.RoomID).Str("user_id", payload.UserID).Int("attempts", attempts).Msg("voice-room invitation failed permanently")
		return
	}
	backoff := time.Duration(1<<min(attempts, 6)) * 30 * time.Second
	job.Status = framework.JobFailed
	job.NextAttemptAt = f.now().UTC().Add(backoff)
	if saveErr := f.inviteJobs().Save(ctx, job); saveErr != nil {
		f.log.Warn().Err(saveErr).Str("job_id", job.ID).Msg("failed to save voice-room invite retry")
	}
	f.log.Warn().Err(err).Str("room_id", payload.RoomID).Str("user_id", payload.UserID).Int("attempts", attempts).Dur("retry_in", backoff).Msg("voice-room invitation failed; retrying")
}

func (f *Feature) deferInvite(ctx context.Context, job framework.Job, delay time.Duration) {
	job.Status = framework.JobPending
	job.NextAttemptAt = f.now().UTC().Add(delay)
	if err := f.inviteJobs().Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to defer voice-room invitation job")
	}
}

func (f *Feature) deleteInviteJob(ctx context.Context, job framework.Job, reason string) {
	if err := f.inviteJobs().Delete(ctx, job.ID); err != nil {
		f.log.Debug().Err(err).Str("job_id", job.ID).Msg("failed to delete voice-room invitation job")
		return
	}
	f.log.Info().Str("job_id", job.ID).Str("reason", reason).Msg("voice-room invitation job deleted")
}
