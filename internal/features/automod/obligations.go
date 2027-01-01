// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	queueBan     = "ban"
	queuePurge   = "purge"
	queueLift    = "lift"
	queueLiftNow = "lift-now"
)

// banObligation is the minimum durable intent needed to finish a ban, remove
// the fixed 24-hour history window and later withdraw only Butler's own room
// bans. It deliberately stores no permissions, membership or hierarchy.
type banObligation struct {
	ID            string         `json:"id"`
	CommunityKind framework.Kind `json:"community_kind"`
	CommunityID   id.RoomID      `json:"community_id"`
	UserID        id.UserID      `json:"user_id"`
	AppliedRooms  []id.RoomID    `json:"applied_rooms,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	ExpiresAt     time.Time      `json:"expires_at"`
	PurgeStart    time.Time      `json:"purge_start"`
	PurgeEnd      time.Time      `json:"purge_end"`
	Reason        string         `json:"reason"`
	BanSettled    bool           `json:"ban_settled"`
	PurgeSettled  bool           `json:"purge_settled"`
	LiftSettled   bool           `json:"lift_settled"`
	LiftNow       bool           `json:"lift_now,omitempty"`
	PurgeFailures int            `json:"purge_failures,omitempty"`
	LastError     string         `json:"last_error,omitempty"`
}

type obligationJob struct {
	ID string `json:"id"`
}

type purgeProgress struct {
	RoomIndex int    `json:"room_index"`
	Token     string `json:"token,omitempty"`
	Removed   int    `json:"removed"`
	Failed    int    `json:"failed"`
}

func (f *Feature) obligations() *framework.FeatureDocuments {
	return f.host.Documents(obligationNS)
}

func (f *Feature) loadObligation(ctx context.Context, obligationID string) (banObligation, bool, error) {
	raw, ok, err := f.obligations().GetRaw(ctx, obligationID)
	if err != nil || !ok {
		return banObligation{}, ok, err
	}
	obligation, err := decodeObligation(raw)
	if err != nil {
		return banObligation{}, false, err
	}
	return obligation, true, nil
}

func (f *Feature) updateObligation(ctx context.Context, obligationID string, mutate func(*banObligation)) error {
	err := f.obligations().Update(ctx, obligationID, func(current json.RawMessage, exists bool) (any, bool, error) {
		if !exists {
			return nil, false, nil
		}
		var obligation banObligation
		if err := json.Unmarshal(current, &obligation); err != nil {
			return nil, false, err
		}
		if obligation.ID == "" || obligation.ID != obligationID {
			return nil, false, errors.New("automod obligation key mismatch")
		}
		mutate(&obligation)
		return obligation, true, nil
	})
	return err
}

func (f *Feature) deleteObligation(ctx context.Context, obligationID string) error {
	return f.obligations().Delete(ctx, obligationID)
}

func (f *Feature) createObligation(ctx context.Context, community communityKey, userID id.UserID, _ []id.RoomID, now time.Time, reason string) (banObligation, error) {
	obligation := banObligation{
		ID: newID(), CommunityKind: community.Kind, CommunityID: community.ID, UserID: userID,
		CreatedAt: now, ExpiresAt: now.Add(banDuration),
		PurgeStart: now.Add(-purgeWindow), PurgeEnd: now,
		Reason: strings.TrimSpace(reason),
	}
	if obligation.Reason == "" {
		obligation.Reason = "Automated moderation: continued spam or flooding"
	}
	if err := f.obligations().Put(ctx, obligation.ID, obligation); err != nil {
		return banObligation{}, err
	}
	if err := f.enqueueObligationJobs(ctx, obligation); err != nil {
		return obligation, err
	}
	return obligation, nil
}

func (f *Feature) enqueueObligationJobs(ctx context.Context, obligation banObligation) error {
	payload := obligationJob{ID: obligation.ID}
	var errs []error
	if !obligation.BanSettled {
		if _, err := f.host.Jobs(queueBan).Enqueue(ctx, obligation.ID, payload, 0); err != nil {
			errs = append(errs, err)
		}
	}
	if !obligation.PurgeSettled {
		if _, err := f.host.Jobs(queuePurge).Enqueue(ctx, obligation.ID, payload, 0); err != nil {
			errs = append(errs, err)
		}
	}
	if !obligation.LiftSettled {
		delay := obligation.ExpiresAt.Sub(f.now())
		if delay < 0 {
			delay = 0
		}
		if _, err := f.host.Jobs(queueLift).Enqueue(ctx, obligation.ID, payload, delay); err != nil {
			errs = append(errs, err)
		}
		if obligation.LiftNow {
			if _, err := f.host.Jobs(queueLiftNow).Enqueue(ctx, obligation.ID, payload, 0); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (f *Feature) ensureObligationJobs(ctx context.Context) {
	docs, err := f.obligations().List(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to list automod obligations")
		return
	}
	for _, doc := range docs {
		obligation, err := decodeObligation(doc.Value)
		if err != nil || obligation.ID != doc.Key {
			continue
		}
		if obligation.BanSettled && obligation.PurgeSettled && obligation.LiftSettled {
			_ = f.deleteObligation(ctx, obligation.ID)
			continue
		}
		if err := f.enqueueObligationJobs(ctx, obligation); err != nil {
			f.log.Warn().Err(err).Str("obligation", obligation.ID).Msg("failed to ensure automod jobs")
		}
	}
}

func (f *Feature) processJobs(ctx context.Context) {
	now := f.now().UTC()
	f.ensureObligationJobs(ctx)
	f.ensureRedactionJobs(ctx)
	f.processRedactionJobs(ctx, now)
	f.processBanJobs(ctx, now)
	f.processPurgeJobs(ctx, now)
	f.processLiftJobs(ctx, now, queueLift)
	f.processLiftJobs(ctx, now, queueLiftNow)
}

func (f *Feature) processDueJobs(ctx context.Context, now time.Time, queue string, run func(context.Context, framework.Job)) {
	jobs, err := f.host.Jobs(queue).ClaimDue(ctx, now, 20, 5*time.Minute)
	if err != nil {
		f.log.Warn().Err(err).Str("queue", queue).Msg("failed to load automod jobs")
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		run(ctx, job)
	}
}

func (f *Feature) processBanJobs(ctx context.Context, now time.Time) {
	f.processDueJobs(ctx, now, queueBan, f.processBanJob)
}

func (f *Feature) processPurgeJobs(ctx context.Context, now time.Time) {
	f.processDueJobs(ctx, now, queuePurge, f.processPurgeJob)
}

func (f *Feature) processLiftJobs(ctx context.Context, now time.Time, queue string) {
	f.processDueJobs(ctx, now, queue, f.processLiftJob)
}

func (f *Feature) processBanJob(ctx context.Context, job framework.Job) {
	var payload obligationJob
	if err := job.DecodePayload(&payload); err != nil || payload.ID == "" {
		_ = f.host.Jobs(queueBan).Delete(ctx, job.ID)
		return
	}
	obligation, found, err := f.loadObligation(ctx, payload.ID)
	if err != nil {
		f.retryJob(ctx, queueBan, job, err, 10*time.Second)
		return
	}
	if !found || obligation.BanSettled || obligation.LiftSettled {
		_ = f.host.Jobs(queueBan).Delete(ctx, job.ID)
		return
	}
	if !f.now().Before(obligation.ExpiresAt) {
		_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
			o.BanSettled = true
			if len(o.AppliedRooms) == 0 {
				o.PurgeSettled = true
				o.LiftSettled = true
			}
		})
		_ = f.host.Jobs(queueBan).Delete(ctx, job.ID)
		f.finishIfSettled(ctx, obligation.ID)
		return
	}
	checker := f.newLiveChecker(ctx, obligation.UserID)
	appliedSet := make(map[id.RoomID]bool, len(obligation.AppliedRooms))
	for _, roomID := range obligation.AppliedRooms {
		appliedSet[roomID] = true
	}
	rooms, err := f.host.Moderation().CoveredRooms(ctx, obligation.CommunityKind, obligation.CommunityID)
	if err != nil {
		f.retryJob(ctx, queueBan, job, err, retryDelay(job.Attempts+1))
		return
	}
	failures := 0
	var lastErr error
	for _, roomID := range rooms {
		if ctx.Err() != nil {
			failures++
			lastErr = ctx.Err()
			break
		}
		if appliedSet[roomID] || f.host.Rooms().Protected(roomID) {
			continue
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			continue
		}
		admin, err := checker.isAdmin(roomID)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if admin {
			continue
		}
		member, known, err := f.host.Rooms().RefreshMember(ctx, roomID, obligation.UserID)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if known && member.Membership == event.MembershipBan {
			content, err := f.host.Moderation().MemberContent(ctx, roomID, obligation.UserID)
			if err != nil {
				failures++
				lastErr = err
				continue
			}
			if framework.HasModerationMarker(content.Reason, obligation.ID) {
				appliedSet[roomID] = true
				f.persistAppliedRooms(ctx, obligation.ID, appliedSet)
			}
			// A pre-existing or human-issued ban is never adopted or replaced.
			continue
		}
		allowed, err := f.host.Moderation().BotAllows(ctx, roomID, obligation.UserID, framework.ModerationBan)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if !allowed {
			continue
		}
		reason := framework.ModerationReason(obligation.Reason, obligation.ID)
		if err := f.host.Moderation().BanRoom(ctx, roomID, obligation.UserID, reason); err != nil {
			failures++
			lastErr = err
			continue
		}
		appliedSet[roomID] = true
		// Persist each committed ban immediately. If the process dies before
		// the next room, the obligation still knows which room bans it owns
		// and must not recreate one a moderator later withdraws.
		f.persistAppliedRooms(ctx, obligation.ID, appliedSet)
	}
	applied := sortedRoomSet(appliedSet)
	_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
		o.AppliedRooms = append([]id.RoomID(nil), applied...)
		if failures == 0 {
			o.BanSettled = true
			if len(applied) == 0 {
				o.PurgeSettled = true
				o.LiftSettled = true
			}
		}
		if lastErr != nil {
			o.LastError = lastErr.Error()
		} else if failures == 0 {
			o.LastError = ""
		}
	})
	if failures > 0 {
		f.retryJob(ctx, queueBan, job, lastErr, retryDelay(job.Attempts+1))
		return
	}
	if err := f.host.Jobs(queueBan).Delete(ctx, job.ID); err != nil {
		f.log.Warn().Err(err).Msg("failed to settle automod ban job")
	}
	f.finishIfSettled(ctx, obligation.ID)
}

func (f *Feature) processPurgeJob(ctx context.Context, job framework.Job) {
	var payload obligationJob
	if err := job.DecodePayload(&payload); err != nil || payload.ID == "" {
		_ = f.host.Jobs(queuePurge).Delete(ctx, job.ID)
		return
	}
	obligation, found, err := f.loadObligation(ctx, payload.ID)
	if err != nil {
		f.retryJob(ctx, queuePurge, job, err, 10*time.Second)
		return
	}
	if !found || obligation.PurgeSettled {
		_ = f.host.Jobs(queuePurge).Delete(ctx, job.ID)
		return
	}
	if !obligation.BanSettled {
		f.rescheduleJob(ctx, queuePurge, job, 2*time.Second)
		return
	}
	if len(obligation.AppliedRooms) == 0 {
		if err := f.updateObligation(ctx, obligation.ID, func(o *banObligation) { o.PurgeSettled = true }); err != nil {
			f.log.Warn().Err(err).Str("obligation", obligation.ID).Msg("failed to settle automod purge")
		}
		_ = f.host.Jobs(queuePurge).Delete(ctx, job.ID)
		f.finishIfSettled(ctx, obligation.ID)
		return
	}
	var progress purgeProgress
	if err := job.DecodeResult(&progress); err != nil {
		progress = purgeProgress{}
	}
	if progress.RoomIndex >= len(obligation.AppliedRooms) {
		if err := f.updateObligation(ctx, obligation.ID, func(o *banObligation) { o.PurgeSettled = true }); err != nil {
			f.log.Warn().Err(err).Str("obligation", obligation.ID).Msg("failed to settle automod purge")
		}
		_ = f.host.Jobs(queuePurge).Delete(ctx, job.ID)
		f.finishIfSettled(ctx, obligation.ID)
		return
	}
	roomID := obligation.AppliedRooms[progress.RoomIndex]
	if f.host.Rooms().Protected(roomID) {
		f.advancePurgeRoom(ctx, job, progress, 0)
		return
	}
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		f.advancePurgeRoom(ctx, job, progress, 1)
		return
	}
	allowed, err := f.host.Moderation().BotAllows(ctx, roomID, obligation.UserID, framework.ModerationRedact)
	if err != nil {
		if job.Attempts+1 >= 6 {
			f.advancePurgeRoom(ctx, job, progress, 1)
			return
		}
		f.retryJob(ctx, queuePurge, job, err, retryDelay(job.Attempts+1))
		return
	}
	if !allowed {
		f.advancePurgeRoom(ctx, job, progress, 1)
		return
	}
	events, next, err := f.host.Moderation().History(ctx, roomID, progress.Token, 100)
	if err != nil {
		if job.Attempts+1 >= 6 {
			f.advancePurgeRoom(ctx, job, progress, 1)
			return
		}
		f.retryJob(ctx, queuePurge, job, err, retryDelay(job.Attempts+1))
		return
	}
	finishRoom := next == "" || len(events) == 0
	for _, evt := range events {
		if evt.Timestamp.Before(obligation.PurgeStart) {
			finishRoom = true
			break
		}
		if !framework.ShouldRedactModerationEvent(evt, obligation.UserID, obligation.PurgeStart, obligation.PurgeEnd) {
			continue
		}
		if err := f.host.Moderation().Redact(ctx, roomID, evt.ID, obligation.Reason); err != nil {
			progress.Failed++
			f.log.Debug().Err(err).Str("room_id", string(roomID)).Str("event_id", string(evt.ID)).Msg("automod history redaction failed")
			continue
		}
		progress.Removed++
	}
	if finishRoom {
		progress.RoomIndex++
		progress.Token = ""
	} else {
		progress.Token = next
	}
	result, _ := json.Marshal(progress)
	job.Result = result
	job.Attempts = 0
	job.LastError = ""
	if progress.RoomIndex >= len(obligation.AppliedRooms) {
		_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
			o.PurgeSettled = true
			o.PurgeFailures = progress.Failed
		})
		_ = f.host.Jobs(queuePurge).Delete(ctx, job.ID)
		f.finishIfSettled(ctx, obligation.ID)
		return
	}
	f.rescheduleJob(ctx, queuePurge, job, 20*time.Millisecond)
}

func (f *Feature) advancePurgeRoom(ctx context.Context, job framework.Job, progress purgeProgress, failed int) {
	progress.RoomIndex++
	progress.Token = ""
	progress.Failed += failed
	result, _ := json.Marshal(progress)
	job.Result = result
	job.Attempts = 0
	job.Status = framework.JobPending
	job.NextAttemptAt = f.now().UTC().Add(20 * time.Millisecond)
	if err := f.host.Jobs(queuePurge).Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Msg("failed to save automod purge progress")
	}
}

func (f *Feature) processLiftJob(ctx context.Context, job framework.Job) {
	var payload obligationJob
	if err := job.DecodePayload(&payload); err != nil || payload.ID == "" {
		_ = f.host.Jobs(queueLift).Delete(ctx, job.ID)
		return
	}
	obligation, found, err := f.loadObligation(ctx, payload.ID)
	if err != nil {
		f.retryJob(ctx, jobQueueForJob(job), job, err, 10*time.Second)
		return
	}
	if !found || obligation.LiftSettled {
		_ = f.host.Jobs(jobQueueForJob(job)).Delete(ctx, job.ID)
		return
	}
	if !obligation.BanSettled {
		f.rescheduleJob(ctx, jobQueueForJob(job), job, 5*time.Second)
		return
	}
	if len(obligation.AppliedRooms) == 0 {
		_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) { o.LiftSettled = true })
		_ = f.host.Jobs(jobQueueForJob(job)).Delete(ctx, job.ID)
		f.finishIfSettled(ctx, obligation.ID)
		return
	}
	if f.now().Before(obligation.ExpiresAt) {
		delay := obligation.ExpiresAt.Sub(f.now()) + time.Second
		if delay < 0 {
			delay = 0
		}
		f.rescheduleJob(ctx, jobQueueForJob(job), job, delay)
		return
	}
	failures := 0
	var lastErr error
	for _, roomID := range obligation.AppliedRooms {
		if ctx.Err() != nil {
			failures++
			lastErr = ctx.Err()
			break
		}
		if f.host.Rooms().Protected(roomID) {
			continue
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			continue
		}
		member, known, err := f.host.Rooms().RefreshMember(ctx, roomID, obligation.UserID)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if !known || member.Membership != event.MembershipBan {
			continue
		}
		content, err := f.host.Moderation().MemberContent(ctx, roomID, obligation.UserID)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if !framework.HasModerationMarker(content.Reason, obligation.ID) {
			continue
		}
		allowed, err := f.host.Moderation().BotAllows(ctx, roomID, obligation.UserID, framework.ModerationUnban)
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		if !allowed {
			failures++
			lastErr = fmt.Errorf("Butler lacks unban permission in %s", roomID)
			continue
		}
		if err := f.host.Moderation().UnbanRoom(ctx, roomID, obligation.UserID, "Automated moderation ban expired"); err != nil {
			failures++
			lastErr = err
			continue
		}
	}
	if failures > 0 {
		_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
			if lastErr != nil {
				o.LastError = lastErr.Error()
			}
		})
		f.retryJob(ctx, jobQueueForJob(job), job, lastErr, retryDelay(job.Attempts+1))
		return
	}
	_ = f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
		o.LiftSettled = true
		o.LastError = ""
	})
	_ = f.host.Jobs(jobQueueForJob(job)).Delete(ctx, job.ID)
	f.finishIfSettled(ctx, obligation.ID)
}

func jobQueueForJob(job framework.Job) string {
	if job.Queue == queueLiftNow {
		return queueLiftNow
	}
	return queueLift
}

func (f *Feature) finishIfSettled(ctx context.Context, obligationID string) {
	obligation, found, err := f.loadObligation(ctx, obligationID)
	if err != nil || !found {
		return
	}
	if obligation.BanSettled && obligation.PurgeSettled && obligation.LiftSettled {
		if err := f.deleteObligation(ctx, obligationID); err != nil {
			f.log.Warn().Err(err).Str("obligation", obligationID).Msg("failed to settle automod obligation")
			return
		}
		f.clearUserSuppression(communityKey{Kind: obligation.CommunityKind, ID: obligation.CommunityID}, obligation.UserID)
	}
}

func (f *Feature) retryJob(ctx context.Context, queue string, job framework.Job, cause error, delay time.Duration) {
	if cause == nil {
		cause = errors.New("automod operation failed")
	}
	job.Attempts++
	job.Status = framework.JobPending
	job.LastError = cause.Error()
	job.NextAttemptAt = f.now().UTC().Add(delay)
	if err := f.host.Jobs(queue).Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("queue", queue).Msg("failed to reschedule automod job")
	}
}

func (f *Feature) rescheduleJob(ctx context.Context, queue string, job framework.Job, delay time.Duration) {
	job.Status = framework.JobPending
	job.NextAttemptAt = f.now().UTC().Add(delay)
	if err := f.host.Jobs(queue).Save(ctx, job); err != nil {
		f.log.Warn().Err(err).Str("queue", queue).Msg("failed to reschedule automod job")
	}
}

func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Duration(attempt) * 5 * time.Second
	if delay > 30*time.Minute {
		delay = 30 * time.Minute
	}
	return delay
}

func sortedRoomSet(set map[id.RoomID]bool) []id.RoomID {
	rooms := make([]id.RoomID, 0, len(set))
	for roomID := range set {
		rooms = append(rooms, roomID)
	}
	for i := 1; i < len(rooms); i++ {
		for j := i; j > 0 && rooms[j] < rooms[j-1]; j-- {
			rooms[j], rooms[j-1] = rooms[j-1], rooms[j]
		}
	}
	return rooms
}

func (f *Feature) persistAppliedRooms(ctx context.Context, obligationID string, applied map[id.RoomID]bool) {
	rooms := sortedRoomSet(applied)
	if len(rooms) == 0 {
		return
	}
	if err := f.updateObligation(ctx, obligationID, func(o *banObligation) {
		o.AppliedRooms = append([]id.RoomID(nil), rooms...)
	}); err != nil {
		f.log.Warn().Err(err).Str("obligation", obligationID).Msg("failed to persist applied automod ban rooms")
	}
}
