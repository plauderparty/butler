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

// Enqueue inserts a job if no job with the same (feature, queue, key) exists.
// The unique collection index is the final arbiter under concurrency.
func (q *JobQueue) Enqueue(ctx context.Context, key string, payload any, delay time.Duration) error {
	txApp := q.store.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		_, err := tx.FindFirstRecordByFilter(pb.CollectionFrameworkJobs, jobFilter,
			dbx.Params{"f": q.feature, "q": q.queue, "k": key})
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		coll, err := tx.FindCollectionByNameOrId(pb.CollectionFrameworkJobs)
		if err != nil {
			return err
		}
		rec := core.NewRecord(coll)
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
		return tx.Save(rec)
	})
}

func (q *JobQueue) List(ctx context.Context) ([]Job, error) {
	records, err := q.store.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionFrameworkJobs,
		pb.And(pb.Eq(pb.FieldJobFeature, "f"), pb.Eq(pb.FieldJobQueue, "q")),
		pb.FieldNextAttemptAt, 10000, 0, dbx.Params{"f": q.feature, "q": q.queue})
	if err != nil {
		return nil, err
	}
	return jobsFromRecords(records), nil
}

func (q *JobQueue) Due(ctx context.Context, now time.Time, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 500
	}
	records, err := q.store.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionFrameworkJobs,
		pb.And(pb.Eq(pb.FieldJobFeature, "f"), pb.Eq(pb.FieldJobQueue, "q"),
			"("+pb.Eq(pb.FieldStatus, "s1")+" || "+pb.Eq(pb.FieldStatus, "s2")+")"),
		pb.FieldNextAttemptAt, limit, 0,
		dbx.Params{"f": q.feature, "q": q.queue, "s1": pb.JobPending, "s2": pb.JobFailed})
	if err != nil {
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

func (q *JobQueue) Save(ctx context.Context, job Job) error {
	rec, err := q.store.app.WithContext(ctx).FindRecordById(pb.CollectionFrameworkJobs, job.ID)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldStatus, job.Status)
	rec.Set(pb.FieldAttempts, job.Attempts)
	rec.Set(pb.FieldLastError, job.LastError)
	rec.Set(pb.FieldNextAttemptAt, job.NextAttemptAt.UTC())
	if err := recordutil.SetJSON(rec, pb.FieldJobResult, json.RawMessage(job.Result)); err != nil {
		return err
	}
	return q.store.app.WithContext(ctx).Save(rec)
}

func (q *JobQueue) Delete(ctx context.Context, jobID string) error {
	rec, err := q.store.app.WithContext(ctx).FindRecordById(pb.CollectionFrameworkJobs, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return q.store.app.WithContext(ctx).Delete(rec)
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
