// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

// Job is one durable framework job. Payload and Result are feature-defined
// JSON values; the framework owns identity, deduplication, retry timing and
// lifecycle transitions.
type Job struct {
	ID            string
	Feature       string
	Queue         string
	Key           string
	Payload       json.RawMessage
	Result        json.RawMessage
	Status        string
	Attempts      int
	LastError     string
	NextAttemptAt time.Time
}

func (j Job) DecodePayload(out any) error {
	if len(j.Payload) == 0 {
		return nil
	}
	return json.Unmarshal(j.Payload, out)
}

func (j Job) DecodeResult(out any) error {
	if len(j.Result) == 0 {
		return nil
	}
	return json.Unmarshal(j.Result, out)
}

// JobQueue is a feature-scoped view of one durable queue.
type JobQueue struct {
	store   *Store
	feature string
	queue   string
}

func (s *Store) Jobs(feature, queue string) *JobQueue {
	return &JobQueue{store: s, feature: feature, queue: queue}
}

var jobFilter = pb.And(
	pb.Eq(pb.FieldJobFeature, "f"),
	pb.Eq(pb.FieldJobQueue, "q"),
	pb.Eq(pb.FieldJobKey, "k"),
)

var jobScopedFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldJobQueue, "q"),
)

// Enqueue creates an active obligation if no active job with the same
// (feature, queue, key) exists. It returns true only when a row was created.
// Legacy terminal rows are replaced so they cannot block future work.
func (q *JobQueue) Enqueue(ctx context.Context, key string, payload any, delay time.Duration) (bool, error) {
	created := false
	txApp := q.store.app.WithContext(ctx)
	err := txApp.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionFrameworkJobs, jobFilter,
			dbx.Params{"f": q.feature, "q": q.queue, "k": key})
		if err == nil {
			switch rec.GetString(pb.FieldStatus) {
			case pb.JobDone, pb.JobSkipped:
				if err := tx.Delete(rec); err != nil {
					return err
				}
			default:
				return nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		coll, err := tx.FindCollectionByNameOrId(pb.CollectionFrameworkJobs)
		if err != nil {
			return err
		}
		rec = core.NewRecord(coll)
		rec.Set(pb.FieldJobFeature, q.feature)
		rec.Set(pb.FieldJobQueue, q.queue)
		rec.Set(pb.FieldJobKey, key)
		if err := recordutil.SetJSON(rec, pb.FieldJobPayload, payload); err != nil {
			return err
		}
		rec.Set(pb.FieldJobResult, nil)
		rec.Set(pb.FieldStatus, pb.JobPending)
		rec.Set(pb.FieldAttempts, 0)
		rec.Set(pb.FieldNextAttemptAt, time.Now().UTC().Add(delay))
		if err := tx.Save(rec); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

func (q *JobQueue) List(ctx context.Context) ([]Job, error) {
	records, err := listAllRecords(ctx, q.store.app, pb.CollectionFrameworkJobs,
		jobScopedFilter, pb.FieldNextAttemptAt, dbx.Params{"f": q.feature, "q": q.queue})
	if err != nil {
		return nil, err
	}
	return jobsFromRecords(records), nil
}

func (q *JobQueue) ListByStatus(ctx context.Context, statuses ...string) ([]Job, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	filter := jobScopedFilter
	params := dbx.Params{"f": q.feature, "q": q.queue}
	for i, status := range statuses {
		name := "s" + string(rune('a'+i))
		filter += " && " + pb.Eq(pb.FieldStatus, name)
		params[name] = status
	}
	records, err := listAllRecords(ctx, q.store.app, pb.CollectionFrameworkJobs,
		filter, pb.FieldNextAttemptAt, params)
	if err != nil {
		return nil, err
	}
	return jobsFromRecords(records), nil
}

// Due returns due jobs without claiming them. Callers that process work should
// normally use ClaimDue so overlapping workers cannot execute the same row.
func (q *JobQueue) Due(ctx context.Context, now time.Time, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 500
	}
	records, err := q.store.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionFrameworkJobs,
		pb.And(jobScopedFilter,
			"("+pb.Eq(pb.FieldStatus, "s1")+" || "+pb.Eq(pb.FieldStatus, "s2")+")"),
		pb.FieldNextAttemptAt+",id", limit, 0,
		dbx.Params{"f": q.feature, "q": q.queue, "s1": pb.JobPending, "s2": pb.JobFailed})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Job, 0, len(records))
	for _, rec := range records {
		job := jobFromRecord(rec)
		if job.NextAttemptAt.IsZero() || !job.NextAttemptAt.After(now) {
			out = append(out, job)
		}
	}
	return out, nil
}

// ClaimDue atomically selects due jobs and marks them processing so only one
// worker owns each obligation. A stale processing claim is reclaimed after the
// lease expires.
func (q *JobQueue) ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Job, error) {
	if limit <= 0 {
		limit = 500
	}
	if lease <= 0 {
		lease = 5 * time.Minute
	}
	var claimed []Job
	txApp := q.store.app.WithContext(ctx)
	err := txApp.RunInTransaction(func(tx core.App) error {
		staleBefore := now.Add(-lease)
		filter := pb.And(jobScopedFilter,
			"("+pb.Eq(pb.FieldStatus, "s1")+" || "+pb.Eq(pb.FieldStatus, "s2")+")")
		records, err := tx.FindRecordsByFilter(pb.CollectionFrameworkJobs, filter,
			pb.FieldNextAttemptAt+",id", limit, 0,
			dbx.Params{"f": q.feature, "q": q.queue, "s1": pb.JobPending, "s2": pb.JobFailed})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		for _, rec := range records {
			job := jobFromRecord(rec)
			if !job.NextAttemptAt.IsZero() && job.NextAttemptAt.After(now) {
				continue
			}
			rec.Set(pb.FieldStatus, pb.JobProcessing)
			rec.Set(pb.FieldNextAttemptAt, now.Add(lease).UTC())
			if err := tx.Save(rec); err != nil {
				return err
			}
			job.Status = pb.JobProcessing
			job.NextAttemptAt = now.Add(lease)
			claimed = append(claimed, job)
		}
		if len(claimed) < limit {
			staleFilter := pb.And(jobScopedFilter, pb.Eq(pb.FieldStatus, "sp"),
				pb.FieldNextAttemptAt+" <= {:stale}")
			stale, err := tx.FindRecordsByFilter(pb.CollectionFrameworkJobs, staleFilter,
				pb.FieldNextAttemptAt+",id", limit-len(claimed), 0,
				dbx.Params{"f": q.feature, "q": q.queue, "sp": pb.JobProcessing, "stale": pb.FilterDate(staleBefore)})
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			for _, rec := range stale {
				job := jobFromRecord(rec)
				rec.Set(pb.FieldStatus, pb.JobProcessing)
				rec.Set(pb.FieldAttempts, job.Attempts+1)
				rec.Set(pb.FieldNextAttemptAt, now.Add(lease).UTC())
				if err := tx.Save(rec); err != nil {
					return err
				}
				job.Status = pb.JobProcessing
				job.Attempts++
				job.NextAttemptAt = now.Add(lease)
				claimed = append(claimed, job)
			}
		}
		return nil
	})
	return claimed, err
}

// Save updates an active job. Terminal statuses settle the obligation by
// deleting the row, as required by the data policy.
func (q *JobQueue) Save(ctx context.Context, job Job) error {
	if job.Status == pb.JobDone || job.Status == pb.JobSkipped {
		return q.Delete(ctx, job.ID)
	}
	txApp := q.store.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		rec, err := q.findScoped(tx, job.ID)
		if err != nil {
			return err
		}
		rec.Set(pb.FieldStatus, job.Status)
		rec.Set(pb.FieldAttempts, job.Attempts)
		rec.Set(pb.FieldLastError, truncateError(job.LastError))
		if job.NextAttemptAt.IsZero() {
			rec.Set(pb.FieldNextAttemptAt, nil)
		} else {
			rec.Set(pb.FieldNextAttemptAt, job.NextAttemptAt.UTC())
		}
		if err := recordutil.SetJSON(rec, pb.FieldJobResult, json.RawMessage(job.Result)); err != nil {
			return err
		}
		return tx.Save(rec)
	})
}

// Settle deletes a completed or skipped obligation. It is equivalent to
// Delete and exists to make terminal intent explicit at call sites.
func (q *JobQueue) Settle(ctx context.Context, jobID string) error {
	return q.Delete(ctx, jobID)
}

func (q *JobQueue) Delete(ctx context.Context, jobID string) error {
	if jobID == "" {
		return nil
	}
	return q.store.app.WithContext(ctx).RunInTransaction(func(tx core.App) error {
		rec, err := q.findScoped(tx, jobID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		return tx.Delete(rec)
	})
}

func (q *JobQueue) findScoped(tx core.App, jobID string) (*core.Record, error) {
	return tx.FindFirstRecordByFilter(pb.CollectionFrameworkJobs,
		pb.And(jobScopedFilter, pb.Eq(pb.FieldID, "id")),
		dbx.Params{"f": q.feature, "q": q.queue, "id": jobID})
}

func jobsFromRecords(records []*core.Record) []Job {
	out := make([]Job, 0, len(records))
	for _, rec := range records {
		out = append(out, jobFromRecord(rec))
	}
	return out
}

func jobFromRecord(rec *core.Record) Job {
	job := Job{
		ID:        rec.Id,
		Feature:   rec.GetString(pb.FieldJobFeature),
		Queue:     rec.GetString(pb.FieldJobQueue),
		Key:       rec.GetString(pb.FieldJobKey),
		Status:    rec.GetString(pb.FieldStatus),
		Attempts:  rec.GetInt(pb.FieldAttempts),
		LastError: rec.GetString(pb.FieldLastError),
	}
	if at := pb.TimeOf(rec, pb.FieldNextAttemptAt); !at.IsZero() {
		job.NextAttemptAt = at
	}
	if data, err := recordutil.FieldJSON(rec, pb.FieldJobPayload); err == nil {
		job.Payload = data
	}
	if data, err := recordutil.FieldJSON(rec, pb.FieldJobResult); err == nil {
		job.Result = data
	}
	return job
}

func truncateError(value string) string {
	const max = 8 << 10
	if len(value) <= max {
		return value
	}
	return value[:max]
}
