// SPDX-License-Identifier: GPL-3.0-or-later

package moderation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

type cleanupPayload struct {
	ScopeKind framework.Kind `json:"scope_kind"`
	ScopeID   id.RoomID      `json:"scope_id"`
	UserID    id.UserID      `json:"user_id"`
	Actor     id.UserID      `json:"actor"`
	StartAt   time.Time      `json:"start_at,omitempty"`
	EndAt     time.Time      `json:"end_at"`
	Reason    string         `json:"reason,omitempty"`
	Source    id.RoomID      `json:"source"`
}

type cleanupProgress struct {
	RoomIndex int    `json:"room_index"`
	RoomCount int    `json:"room_count,omitempty"`
	Token     string `json:"token,omitempty"`
	Removed   int    `json:"removed"`
	Failed    int    `json:"failed"`
}

func (f *Feature) startCleanup(ctx context.Context, kind framework.Kind, scopeID id.RoomID, userID, actor id.UserID, start, end time.Time, reason string, source id.RoomID) error {
	now := f.now()
	jobID := fmt.Sprintf("%d-%d", now.UnixNano(), len(userID))
	payload := cleanupPayload{
		ScopeKind: kind, ScopeID: scopeID, UserID: userID, Actor: actor,
		StartAt: start, EndAt: end, Reason: reason, Source: source,
	}
	_, err := f.host.Jobs(queueCleanup).Enqueue(ctx, jobID, payload, 0)
	return err
}

func (f *Feature) processCleanup(ctx context.Context) {
	if !f.host.Ready() {
		return
	}
	jobs, err := f.host.Jobs(queueCleanup).ClaimDue(ctx, f.now().UTC(), 100, 5*time.Minute)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load moderation cleanup jobs")
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		f.processCleanupJob(ctx, job)
	}
}

func (f *Feature) processCleanupJob(ctx context.Context, job framework.Job) {
	var payload cleanupPayload
	if err := job.DecodePayload(&payload); err != nil || payload.UserID == "" || payload.ScopeID == "" || payload.EndAt.IsZero() {
		_ = f.host.Jobs(queueCleanup).Delete(ctx, job.ID)
		return
	}
	if !f.host.Authorize(ctx, payload.Actor, payload.ScopeKind, payload.ScopeID, framework.Moderator) {
		_ = f.host.Jobs(queueCleanup).Delete(ctx, job.ID)
		f.log.Info().Str("job_id", job.ID).Msg("moderation cleanup obligation cancelled: actor no longer authorised")
		return
	}
	rooms, err := f.host.Moderation().CoveredRooms(ctx, payload.ScopeKind, payload.ScopeID)
	if err != nil {
		f.retryCleanup(ctx, job, cleanupProgress{}, err)
		return
	}
	live := make([]id.RoomID, 0, len(rooms))
	for _, roomID := range rooms {
		if !f.host.Rooms().Protected(roomID) {
			live = append(live, roomID)
		}
	}
	rooms = live
	var progress cleanupProgress
	if err := job.DecodeResult(&progress); err != nil {
		progress = cleanupProgress{}
	}
	progress.RoomCount = len(rooms)
	if progress.RoomIndex >= len(rooms) {
		f.finishCleanup(ctx, job, payload, progress)
		return
	}
	roomID := rooms[progress.RoomIndex]
	if f.host.Rooms().Protected(roomID) {
		progress.RoomIndex++
		progress.Token = ""
		f.saveCleanupProgress(ctx, job, progress, 0)
		return
	}
	ok, err := f.host.Moderation().BotAllows(ctx, roomID, payload.UserID, framework.ModerationRedact)
	if err != nil {
		// Transient lookup errors must not permanently skip a room.
		if job.Attempts+1 >= 12 {
			progress.Failed++
			progress.RoomIndex++
			progress.Token = ""
			f.saveCleanupProgress(ctx, job, progress, 0)
			return
		}
		f.retryCleanup(ctx, job, progress, err)
		return
	}
	if !ok {
		progress.RoomIndex++
		progress.Token = ""
		progress.Failed++
		f.saveCleanupProgress(ctx, job, progress, 0)
		return
	}
	events, next, err := f.host.Moderation().History(ctx, roomID, progress.Token, 100)
	if err != nil {
		if job.Attempts+1 >= 8 {
			progress.Failed++
			progress.RoomIndex++
			progress.Token = ""
			f.saveCleanupProgress(ctx, job, progress, 0)
			return
		}
		f.retryCleanup(ctx, job, progress, err)
		return
	}
	finishRoom := next == "" || len(events) == 0
	for _, evt := range events {
		if !payload.StartAt.IsZero() && evt.Timestamp.Before(payload.StartAt) {
			finishRoom = true
			break
		}
		if !framework.ShouldRedactModerationEvent(evt, payload.UserID, payload.StartAt, payload.EndAt) {
			continue
		}
		if err := f.host.Moderation().Redact(ctx, roomID, evt.ID, payload.Reason); err != nil {
			progress.Failed++
			f.log.Debug().Err(err).Str("room_id", string(roomID)).Str("event_id", string(evt.ID)).Msg("moderation cleanup redaction failed")
			continue
		}
		progress.Removed++
	}
	progress.Token = next
	if finishRoom {
		progress.RoomIndex++
		progress.Token = ""
	}
	f.saveCleanupProgress(ctx, job, progress, time.Second)
}

func (f *Feature) saveCleanupProgress(ctx context.Context, job framework.Job, progress cleanupProgress, delay time.Duration) {
	result, _ := json.Marshal(progress)
	job.Result = result
	job.Attempts = 0
	job.LastError = ""
	job.Status = framework.JobPending
	job.NextAttemptAt = f.now().UTC().Add(delay)
	if err := f.host.Jobs(queueCleanup).Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to save moderation cleanup progress")
	}
}

func (f *Feature) retryCleanup(ctx context.Context, job framework.Job, progress cleanupProgress, cause error) {
	result, _ := json.Marshal(progress)
	job.Result = result
	job.Attempts++
	job.LastError = cause.Error()
	job.Status = framework.JobPending
	delay := time.Duration(job.Attempts) * 5 * time.Second
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	job.NextAttemptAt = f.now().UTC().Add(delay)
	if err := f.host.Jobs(queueCleanup).Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to reschedule moderation cleanup")
	}
}

func (f *Feature) finishCleanup(ctx context.Context, job framework.Job, payload cleanupPayload, progress cleanupProgress) {
	count := progress.RoomCount
	if count == 0 {
		count = progress.RoomIndex
	}
	text := fmt.Sprintf("Message cleanup finished for %s: removed %d, failed %d, across %d room(s).", payload.UserID, progress.Removed, progress.Failed, count)
	if progress.Failed > 0 {
		text += "\nSome messages could not be removed; history or redaction permission may be incomplete."
	}
	if payload.Source != "" && !f.host.Rooms().Protected(payload.Source) {
		if err := f.host.Notify(ctx, payload.Source, strings.TrimSpace(text)); err != nil {
			f.log.Debug().Err(err).Msg("failed to notify moderation cleanup completion")
		}
	}
	if err := f.host.Jobs(queueCleanup).Delete(ctx, job.ID); err != nil {
		f.log.Warn().Err(err).Str("job_id", job.ID).Msg("failed to settle moderation cleanup job")
	}
}
