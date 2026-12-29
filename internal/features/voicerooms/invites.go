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

func (f *Feature) inviteJobs() *framework.JobQueue {
	return f.host.Jobs(invitesQueue)
}

func (f *Feature) enqueueInvites(ctx context.Context, rec RoomRecord, users []id.UserID) (int, error) {
	if len(users) == 0 {
		return 0, nil
	}
	queued := 0
	var firstErr error
	for _, userID := range users {
		key := rec.RoomID + "|" + string(userID)
		payload := inviteJob{
			RoomID: rec.RoomID, Owner: rec.Owner, SpaceID: rec.SpaceID, UserID: string(userID),
		}
		if err := f.inviteJobs().Enqueue(ctx, key, payload, 0); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		queued++
	}
	return queued, firstErr
}

func decodeInviteJob(job framework.Job) (inviteJob, bool) {
	var payload inviteJob
	if err := job.DecodePayload(&payload); err != nil || payload.RoomID == "" || payload.Owner == "" || payload.SpaceID == "" || payload.UserID == "" {
		return inviteJob{}, false
	}
	return payload, true
}

func (f *Feature) processInvites(ctx context.Context) {
	jobs, err := f.inviteJobs().Due(ctx, f.now().UTC(), 50)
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
	alreadyInvited := false
	if roomKnown {
		switch roomState.Membership {
		case event.MembershipJoin:
			f.finishInvite(ctx, job, payload, framework.JobDone, "", "already-joined")
			return
		case event.MembershipBan, event.MembershipLeave, event.MembershipKnock:
			f.finishInvite(ctx, job, payload, framework.JobSkipped, "user is not eligible: "+string(roomState.Membership), "")
			return
		case event.MembershipInvite:
			alreadyInvited = true
		}
	}
	if !f.inviteActorLimit.Allow(payload.Owner) || !f.inviteGlobalLimit.Allow("global") {
		f.deferInvite(ctx, job, 2*time.Second)
		return
	}
	if !forced.checked {
		forced.checked = true
		forced.available, _ = f.host.Members().ForcedJoinAvailable(ctx)
	}
	if f.isLocalUser(userID) && forced.available {
		err := f.host.Members().JoinLocalUser(ctx, roomID, userID)
		if err == nil {
			after, joinedKnown, checkErr := f.host.Rooms().RefreshMember(ctx, roomID, userID)
			if checkErr != nil {
				f.retryInvite(ctx, job, payload, checkErr)
				return
			}
			if joinedKnown && after.Membership == event.MembershipJoin {
				f.finishInvite(ctx, job, payload, framework.JobDone, "", "forced")
				return
			}
			f.retryInvite(ctx, job, payload, fmt.Errorf("forced join did not add %s to %s", userID, f.roomLabel(roomID)))
			return
		}
		if f.host.Members().IsCapabilityError(err) {
			f.host.Members().InvalidateForcedJoin()
			forced.available = false
		} else {
			f.retryInvite(ctx, job, payload, err)
			return
		}
	}
	if alreadyInvited {
		f.finishInvite(ctx, job, payload, framework.JobSkipped, "user already has an invitation", "invite")
		return
	}
	if err := f.host.Actions().Invite(ctx, roomID, userID, "Temporary voice room invitation"); err != nil {
		f.retryInvite(ctx, job, payload, err)
		return
	}
	f.finishInvite(ctx, job, payload, framework.JobDone, "", "invite")
}

func (f *Feature) finishInvite(ctx context.Context, job framework.Job, payload inviteJob, status, reason, mode string) {
	job.Status = status
	job.LastError = reason
	if mode != "" {
		if raw, err := json.Marshal(inviteResult{Mode: mode}); err == nil {
			job.Result = raw
		}
	}
	if err := f.inviteJobs().Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to save voice-room invite result")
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
		job.Status = framework.JobSkipped
		if saveErr := f.inviteJobs().Save(ctx, job); saveErr != nil {
			f.log.Warn().Err(saveErr).Str("job_id", job.ID).Msg("failed to save terminal voice-room invite job")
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
