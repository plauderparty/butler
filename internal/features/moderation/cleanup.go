// SPDX-License-Identifier: GPL-3.0-or-later

package moderation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

type cleanupPayload struct {
	Rooms    []id.RoomID `json:"rooms"`
	UserID   id.UserID   `json:"user_id"`
	Actor    id.UserID   `json:"actor"`
	StartAt  time.Time   `json:"start_at,omitempty"`
	EndAt    time.Time   `json:"end_at"`
	Reason   string      `json:"reason,omitempty"`
	Source   id.RoomID   `json:"source"`
	All      bool        `json:"all"`
	NoticeID string      `json:"notice_id"`
}

type cleanupProgress struct {
	RoomIndex int    `json:"room_index"`
	Token     string `json:"token,omitempty"`
	Removed   int    `json:"removed"`
	Failed    int    `json:"failed"`
}

func (f *Feature) startCleanup(ctx context.Context, rooms []id.RoomID, userID, actor id.UserID, start, end time.Time, reason string, source id.RoomID) error {
	now := f.now()
	jobID := fmt.Sprintf("%d-%d", now.UnixNano(), len(rooms))
	payload := cleanupPayload{
		Rooms: append([]id.RoomID(nil), rooms...), UserID: userID, Actor: actor,
		StartAt: start, EndAt: end, Reason: reason, Source: source, All: start.IsZero(),
		NoticeID: jobID,
	}
	return f.host.Jobs(queueCleanup).Enqueue(ctx, jobID, payload, 0)
}

func (f *Feature) processCleanup(ctx context.Context) {
	jobs, err := f.host.Jobs(queueCleanup).Due(ctx, f.now().UTC(), 100)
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
	if err := job.DecodePayload(&payload); err != nil || payload.UserID == "" || len(payload.Rooms) == 0 || payload.EndAt.IsZero() {
		_ = f.host.Jobs(queueCleanup).Delete(ctx, job.ID)
		return
	}
	var progress cleanupProgress
	if err := job.DecodeResult(&progress); err != nil {
		progress = cleanupProgress{}
	}
	if progress.RoomIndex >= len(payload.Rooms) {
		f.finishCleanup(ctx, job, payload, progress)
		return
	}
	roomID := payload.Rooms[progress.RoomIndex]
	if f.host.Rooms().Protected(roomID) {
		progress.RoomIndex++
		progress.Token = ""
		f.saveCleanupProgress(ctx, job, progress, 0)
		return
	}
	ok, err := f.host.Moderation().BotAllows(ctx, roomID, payload.UserID, framework.ModerationRedact)
	if err != nil || !ok {
		progress.RoomIndex++
		progress.Token = ""
		progress.Failed++
		f.saveCleanupProgress(ctx, job, progress, 0)
		return
	}
	events, next, err := f.host.Moderation().History(ctx, roomID, progress.Token, 100)
	if err != nil {
		f.retryCleanup(ctx, job, progress, err)
		return
	}
	finishRoom := next == "" || len(events) == 0
	for _, evt := range events {
		if payload.All {
			// all accessible history: no lower timestamp bound
		} else if evt.Timestamp.Before(payload.StartAt) {
			finishRoom = true
			break
		}
		if evt.Timestamp.After(payload.EndAt) || evt.Sender != payload.UserID || evt.State || evt.Redacted || !cleanupEventType(evt.Type) {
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

func cleanupEventType(eventType string) bool {
	switch eventType {
	case event.EventMessage.Type, event.EventEncrypted.Type, "m.sticker", "m.poll.start", "m.poll.response":
		return true
	default:
		return false
	}
}

func (f *Feature) saveCleanupProgress(ctx context.Context, job framework.Job, progress cleanupProgress, delay time.Duration) {
	result, _ := json.Marshal(progress)
	job.Result = result
	job.Attempts = 0
	job.LastError = ""
	if progress.RoomIndex >= 0 {
		var payload cleanupPayload
		if job.DecodePayload(&payload) == nil && progress.RoomIndex >= len(payload.Rooms) {
			f.finishCleanup(ctx, job, payload, progress)
			return
		}
	}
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
	text := fmt.Sprintf("Message cleanup finished for %s: removed %d, failed %d, across %d room(s).", payload.UserID, progress.Removed, progress.Failed, len(payload.Rooms))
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
