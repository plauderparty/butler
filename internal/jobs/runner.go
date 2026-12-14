// SPDX-License-Identifier: GPL-3.0-or-later

// Package jobs runs scheduled work stored in bot_jobs. Jobs are pure data:
// they reference a tool key, a payload and a target, so new tools can schedule
// work without touching this package.
package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/perms"
	"github.com/plauderparty/butler/internal/schedule"
)

// SpecProvider supplies tool authorisation data.
type SpecProvider interface {
	ToolSpecFor(key string, req perms.Request) (perms.ToolSpec, error)
}

// Runner executes due jobs.
type Runner struct {
	bot      *matrix.Bot
	resolver *perms.Resolver
	specs    SpecProvider
	log      zerolog.Logger
	mu       sync.Mutex
}

// New creates a job runner.
func New(bot *matrix.Bot, resolver *perms.Resolver, specs SpecProvider, log zerolog.Logger) *Runner {
	return &Runner{
		bot:      bot,
		resolver: resolver,
		specs:    specs,
		log:      log.With().Str("component", "jobs").Logger(),
	}
}

// Tick processes all due jobs. It is registered as a PocketBase cron handler
// that runs once per minute.
func (r *Runner) Tick(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now().UTC()
	records, err := r.bot.App().FindRecordsByFilter(pb.CollectionJobs,
		"status = {:status} && enabled = true && next_run_at <= {:now}",
		"next_run_at", 50, 0,
		map[string]any{"status": pb.JobActive, "now": pb.FilterDate(now)})
	if err != nil {
		r.log.Warn().Err(err).Msg("failed to load due jobs")
		return
	}

	for _, rec := range records {
		if ctx.Err() != nil {
			return
		}
		lease := pb.TimeOf(rec, pb.FieldLeaseUntil)
		if !lease.IsZero() && lease.After(now) {
			continue
		}
		rec.Set(pb.FieldLeaseUntil, now.Add(2*time.Minute))
		if err := r.bot.App().Save(rec); err != nil {
			continue
		}
		r.execute(ctx, rec, now)
	}
}

func (r *Runner) execute(ctx context.Context, rec *core.Record, now time.Time) {
	roomID := id.RoomID(rec.GetString(pb.FieldTargetRoomID))
	creator := rec.GetString(pb.FieldCreatedBy)
	toolKey := rec.GetString(pb.FieldJobTool)
	text := payloadText(rec)
	mention := payloadString(rec, "mention")

	if roomID == "" || text == "" {
		r.finish(rec, pb.JobDead, "job is missing target room or text", now)
		return
	}

	policy := rec.GetString(pb.FieldPermissionPolicy)
	if policy == "" {
		policy = "notify"
	}
	denyReason := ""

	if creator != "" {
		member, err := r.bot.App().FindFirstRecordByFilter(pb.CollectionRoomMembers,
			"room_id = {:room} && user_id = {:user}",
			map[string]any{"room": string(roomID), "user": creator})
		switch {
		case err != nil:
			denyReason = "creator membership is unknown"
		case member.GetString(pb.FieldMembership) != "join":
			denyReason = "creator is no longer joined to the room"
		}
	}

	if denyReason == "" && r.specs != nil {
		env := r.bot.ContextForRoom(id.UserID(creator), roomID)
		req := perms.Request{
			Actor:       creator,
			RoomID:      string(roomID),
			Spaces:      spacesToStrings(env.Spaces),
			RoomType:    env.Kind,
			IsDM:        env.IsDM,
			IsCall:      env.IsCall,
			ActorPL:     env.ActorPL,
			ActorJoined: memberIsJoined(r.bot, roomID, creator),
			BotPL:       env.BotPL,
			Encrypted:   env.Encrypted,
		}
		spec, err := r.specs.ToolSpecFor(toolKey, req)
		if err != nil {
			denyReason = "tool permission data is unavailable"
		} else {
			decision := r.resolver.Resolve(ctx, req, spec)
			if !decision.Allowed {
				denyReason = decision.Reason
			}
		}
	}

	if denyReason != "" && policy != "run_as_bot" {
		r.log.Info().Str("job_id", rec.Id).Str("reason", denyReason).Msg("job permission lost")
		if policy == "notify" {
			r.bot.Alert(ctx, fmt.Sprintf("Job %s (%s) skipped: %s", rec.Id, rec.GetString(pb.FieldName), denyReason))
		}
		r.advance(rec, now, "skipped: "+denyReason)
		return
	}
	if denyReason != "" {
		r.log.Warn().Str("job_id", rec.Id).Str("reason", denyReason).Msg("running job as bot despite lost permission")
	}

	opts := matrix.SendOptions{JobID: rec.Id, Origin: "job"}
	if mention != "" {
		opts.Mentions = []id.UserID{id.UserID(mention)}
	}
	if _, err := r.bot.SendText(ctx, roomID, text, opts); err != nil {
		r.fail(rec, now, err)
		return
	}
	rec.Set(pb.FieldLastRunAt, now)
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldLastError, "")
	r.bot.Publish(ctx, events.Event{
		Kind:      events.KindJob,
		RoomID:    roomID,
		Actor:     id.UserID(creator),
		Timestamp: now,
		Command:   toolKey,
	})
	r.advance(rec, now, "")
}

// advance computes the next run or completes a one-shot job.
func (r *Runner) advance(rec *core.Record, now time.Time, note string) {
	rec.Set(pb.FieldLeaseUntil, time.Time{})
	rec.Set(pb.FieldLastError, note)

	switch rec.GetString(pb.FieldKind) {
	case "once":
		rec.Set(pb.FieldStatus, pb.JobDone)
		rec.Set(pb.FieldEnabled, false)
	case "interval":
		d, err := time.ParseDuration(rec.GetString(pb.FieldSchedule))
		if err != nil || d <= 0 {
			r.finish(rec, pb.JobDead, "invalid interval: "+rec.GetString(pb.FieldSchedule), now)
			return
		}
		rec.Set(pb.FieldNextRunAt, now.Add(d))
	case "cron":
		base := now
		if tz := rec.GetString(pb.FieldTimezone); tz != "" && tz != "UTC" {
			if loc, err := time.LoadLocation(tz); err == nil {
				base = now.In(loc)
			} else {
				r.log.Warn().Err(err).Str("timezone", tz).Msg("unknown job timezone, using UTC")
			}
		}
		next, err := schedule.Next(rec.GetString(pb.FieldSchedule), base)
		if err != nil {
			r.finish(rec, pb.JobDead, err.Error(), now)
			return
		}
		rec.Set(pb.FieldNextRunAt, next.UTC())
	default:
		r.finish(rec, pb.JobDead, "unknown job kind", now)
		return
	}
	if err := r.bot.App().Save(rec); err != nil {
		r.log.Warn().Err(err).Str("job_id", rec.Id).Msg("failed to save job state")
	}
}

func (r *Runner) fail(rec *core.Record, now time.Time, err error) {
	attempts := rec.GetInt(pb.FieldAttempts) + 1
	maxAttempts := rec.GetInt(pb.FieldMaxAttempts)
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	rec.Set(pb.FieldAttempts, attempts)
	rec.Set(pb.FieldLastError, err.Error())
	rec.Set(pb.FieldLeaseUntil, time.Time{})
	if attempts >= maxAttempts {
		r.finish(rec, pb.JobDead, err.Error(), now)
		r.bot.Alert(context.Background(), fmt.Sprintf("Job %s (%s) failed permanently: %s", rec.Id, rec.GetString(pb.FieldName), err.Error()))
		return
	}
	backoff := time.Duration(attempts*attempts) * time.Minute
	rec.Set(pb.FieldNextRunAt, now.Add(backoff))
	if saveErr := r.bot.App().Save(rec); saveErr != nil {
		r.log.Warn().Err(saveErr).Str("job_id", rec.Id).Msg("failed to save job failure state")
	}
}

func (r *Runner) finish(rec *core.Record, status, detail string, now time.Time) {
	rec.Set(pb.FieldStatus, status)
	rec.Set(pb.FieldEnabled, false)
	rec.Set(pb.FieldLastError, detail)
	rec.Set(pb.FieldLastRunAt, now)
	rec.Set(pb.FieldLeaseUntil, time.Time{})
	if err := r.bot.App().Save(rec); err != nil {
		r.log.Warn().Err(err).Str("job_id", rec.Id).Msg("failed to finalise job")
	}
}

func payloadText(rec *core.Record) string {
	return payloadString(rec, "text")
}

func payloadString(rec *core.Record, key string) string {
	raw := rec.Get(pb.FieldPayload)
	if raw == nil {
		return ""
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	value, _ := m[key].(string)
	return value
}

func memberIsJoined(bot *matrix.Bot, roomID id.RoomID, userID string) bool {
	member, err := bot.App().FindFirstRecordByFilter(pb.CollectionRoomMembers,
		"room_id = {:room} && user_id = {:user}",
		map[string]any{"room": string(roomID), "user": userID})
	return err == nil && member.GetString(pb.FieldMembership) == "join"
}

func spacesToStrings(spaces []id.RoomID) []string {
	out := make([]string, len(spaces))
	for i, s := range spaces {
		out[i] = string(s)
	}
	return out
}
