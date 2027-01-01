// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	queueRedact  = "redact"
	redactionNS  = "redaction-obligations"
	maxRedactTry = 6
)

// redactionObligation retains only the event references Butler has already
// decided to remove. Each successful or permanently exempt target is removed;
// the row disappears when empty.
type redactionObligation struct {
	ID            string            `json:"id"`
	CommunityKind framework.Kind    `json:"community_kind"`
	CommunityID   id.RoomID         `json:"community_id"`
	UserID        id.UserID         `json:"user_id"`
	Targets       []redactionTarget `json:"targets"`
	CreatedAt     time.Time         `json:"created_at"`
}

func (f *Feature) redactions() *framework.FeatureDocuments {
	return f.host.Documents(redactionNS)
}

func (f *Feature) runRedaction(ctx context.Context, task *actionTask) {
	if _, ok := f.policyFor(task.Key.Community); !ok || len(task.Redactions) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(task.Redactions))
	targets := make([]redactionTarget, 0, len(task.Redactions))
	for _, target := range task.Redactions {
		key := string(target.Room) + "\x00" + string(target.Event)
		if _, ok := seen[key]; ok || target.Room == "" || target.Event == "" {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		return
	}
	obligation := redactionObligation{
		ID: newID(), CommunityKind: task.Key.Community.Kind, CommunityID: task.Key.Community.ID,
		UserID: task.Key.User, Targets: targets, CreatedAt: f.now().UTC(),
	}
	if err := f.redactions().Put(ctx, obligation.ID, obligation); err != nil {
		f.log.Warn().Err(err).Msg("failed to record automod redaction obligation")
		return
	}
	if _, err := f.host.Jobs(queueRedact).Enqueue(ctx, obligation.ID, obligationJob{ID: obligation.ID}, 0); err != nil {
		f.log.Warn().Err(err).Msg("failed to enqueue automod redaction obligation")
	}
}

func (f *Feature) ensureRedactionJobs(ctx context.Context) {
	docs, err := f.redactions().List(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to list automod redaction obligations")
		return
	}
	for _, doc := range docs {
		var obligation redactionObligation
		if json.Unmarshal(doc.Value, &obligation) != nil || obligation.ID == "" || obligation.ID != doc.Key {
			continue
		}
		if _, err := f.host.Jobs(queueRedact).Enqueue(ctx, obligation.ID, obligationJob{ID: obligation.ID}, 0); err != nil {
			f.log.Warn().Err(err).Str("obligation", obligation.ID).Msg("failed to ensure automod redaction job")
		}
	}
}

func (f *Feature) processRedactionJobs(ctx context.Context, now time.Time) {
	f.processDueJobs(ctx, now, queueRedact, f.processRedactionJob)
}

func (f *Feature) processRedactionJob(ctx context.Context, job framework.Job) {
	var payload obligationJob
	if err := job.DecodePayload(&payload); err != nil || payload.ID == "" {
		_ = f.host.Jobs(queueRedact).Delete(ctx, job.ID)
		return
	}
	raw, found, err := f.redactions().GetRaw(ctx, payload.ID)
	if err != nil {
		f.retryJob(ctx, queueRedact, job, err, retryDelay(job.Attempts+1))
		return
	}
	if !found {
		_ = f.host.Jobs(queueRedact).Delete(ctx, job.ID)
		return
	}
	var obligation redactionObligation
	if err := json.Unmarshal(raw, &obligation); err != nil || obligation.ID != payload.ID {
		_ = f.host.Jobs(queueRedact).Delete(ctx, job.ID)
		return
	}
	checker := f.newLiveChecker(ctx, obligation.UserID)
	remaining := make([]redactionTarget, 0, len(obligation.Targets))
	failed := 0
	lastErr := error(nil)
	for _, target := range obligation.Targets {
		if ctx.Err() != nil {
			remaining = append(remaining, target)
			failed++
			lastErr = ctx.Err()
			continue
		}
		if f.host.Rooms().Protected(target.Room) {
			continue
		}
		info, ok := f.host.Rooms().Info(target.Room)
		if !ok || info.Membership != event.MembershipJoin {
			continue
		}
		admin, err := checker.isAdmin(target.Room)
		if err != nil {
			remaining = append(remaining, target)
			failed++
			lastErr = err
			continue
		}
		if admin {
			// The target became an administrator after the decision. Their
			// messages are now exempt and are no longer a valid target.
			continue
		}
		allowed, err := f.host.Moderation().BotAllows(ctx, target.Room, obligation.UserID, framework.ModerationRedact)
		if err != nil || !allowed {
			remaining = append(remaining, target)
			failed++
			if err != nil {
				lastErr = err
			} else {
				lastErr = errors.New("Butler lacks redaction permission")
			}
			continue
		}
		if err := f.host.Moderation().Redact(ctx, target.Room, target.Event, "Automated moderation: spam or flooding"); err != nil {
			remaining = append(remaining, target)
			failed++
			lastErr = err
			continue
		}
	}
	if len(remaining) == 0 {
		_ = f.redactions().Delete(ctx, obligation.ID)
		_ = f.host.Jobs(queueRedact).Delete(ctx, job.ID)
		return
	}
	obligation.Targets = remaining
	if failed > 0 && job.Attempts+1 >= maxRedactTry {
		f.log.Warn().Err(lastErr).Str("obligation", obligation.ID).Int("targets", len(remaining)).Msg("abandoning automod redactions that could not be completed")
		_ = f.redactions().Delete(ctx, obligation.ID)
		_ = f.host.Jobs(queueRedact).Delete(ctx, job.ID)
		return
	}
	if err := f.redactions().Put(ctx, obligation.ID, obligation); err != nil {
		f.log.Warn().Err(err).Str("obligation", obligation.ID).Msg("failed to update automod redaction obligation")
	}
	f.retryJob(ctx, queueRedact, job, lastErr, retryDelay(job.Attempts+1))
}
