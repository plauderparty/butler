// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// ErrScheduledExists reports that the feature already has a pending obligation
// with the same key. It is the concurrency-safe basis for per-user limits.
var ErrScheduledExists = errors.New("scheduled message already exists")

// ScheduledMessage is one pending recipient notification. It is intent, not a
// delivery record: the row is removed in the same transaction that hands the
// message to the durable outbox.
type ScheduledMessage struct {
	Feature   string
	Key       string
	RoomID    id.RoomID
	Recipient id.UserID
	DueAt     time.Time
	Lead      string
	Text      string
}

var scheduledFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldScheduledKey, "k"),
)

// emptyWhenNoRows normalizes "nothing found" across database drivers and
// PocketBase query helpers. Pending obligations are optional, so no rows is an
// empty work queue rather than a failed read.
func emptyWhenNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func scheduledFromRecord(rec *core.Record) ScheduledMessage {
	var m ScheduledMessage
	m.Feature = rec.GetString(pb.FieldFeature)
	m.Key = rec.GetString(pb.FieldScheduledKey)
	m.RoomID = id.RoomID(rec.GetString(pb.FieldRoomID))
	m.Recipient = id.UserID(rec.GetString(pb.FieldUserID))
	m.DueAt = rec.GetDateTime(pb.FieldDueAt).Time().UTC()
	m.Lead = rec.GetString(pb.FieldLead)
	m.Text = rec.GetString(pb.FieldText)
	return m
}

// PutScheduled creates one pending notification. Keys are unique per feature,
// so two concurrent requests cannot both create the same user's obligation.
func (s *Store) PutScheduled(ctx context.Context, m ScheduledMessage) error {
	if m.Feature == "" || m.Key == "" || m.RoomID == "" || m.Recipient == "" || m.DueAt.IsZero() {
		return errors.New("scheduled message requires feature, key, room, recipient and due time")
	}
	txApp := s.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		if _, err := tx.FindFirstRecordByFilter(pb.CollectionScheduled, scheduledFilter,
			dbx.Params{"f": m.Feature, "k": m.Key}); err == nil {
			return ErrScheduledExists
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		coll, err := tx.FindCollectionByNameOrId(pb.CollectionScheduled)
		if err != nil {
			return err
		}
		rec := core.NewRecord(coll)
		rec.Set(pb.FieldFeature, m.Feature)
		rec.Set(pb.FieldScheduledKey, m.Key)
		rec.Set(pb.FieldRoomID, string(m.RoomID))
		rec.Set(pb.FieldUserID, string(m.Recipient))
		rec.Set(pb.FieldDueAt, m.DueAt.UTC())
		rec.Set(pb.FieldLead, m.Lead)
		rec.Set(pb.FieldText, m.Text)
		return tx.Save(rec)
	})
}

// ListScheduled returns all pending notifications for one feature in due
// order.
func (s *Store) ListScheduled(ctx context.Context, feature string) ([]ScheduledMessage, error) {
	records, err := s.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionScheduled,
		pb.Eq(pb.FieldFeature, "f"), pb.FieldDueAt+","+pb.FieldScheduledKey, 10000, 0, dbx.Params{"f": feature})
	if err := emptyWhenNoRows(err); err != nil {
		return nil, err
	}
	out := make([]ScheduledMessage, 0, len(records))
	for _, rec := range records {
		out = append(out, scheduledFromRecord(rec))
	}
	return out, nil
}

// GetScheduled returns one feature obligation by key.
func (s *Store) GetScheduled(ctx context.Context, feature, key string) (ScheduledMessage, bool, error) {
	rec, err := s.app.WithContext(ctx).FindFirstRecordByFilter(pb.CollectionScheduled, scheduledFilter,
		dbx.Params{"f": feature, "k": key})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ScheduledMessage{}, false, nil
		}
		return ScheduledMessage{}, false, err
	}
	return scheduledFromRecord(rec), true, nil
}

// DeleteScheduled removes one feature obligation by key.
func (s *Store) DeleteScheduled(ctx context.Context, feature, key string) (bool, error) {
	return s.deleteScheduledWhere(ctx, feature, key, nil)
}

// DeleteScheduledExact removes an obligation only if it still names the same
// room and due time. An administrator removing a reviewed reminder cannot delete
// a replacement created afterwards for the same user.
func (s *Store) DeleteScheduledExact(ctx context.Context, m ScheduledMessage) (bool, error) {
	return s.deleteScheduledWhere(ctx, m.Feature, m.Key, func(current ScheduledMessage) bool {
		return current.RoomID == m.RoomID && current.DueAt.Equal(m.DueAt)
	})
}

func (s *Store) deleteScheduledWhere(
	ctx context.Context,
	feature, key string,
	match func(ScheduledMessage) bool,
) (bool, error) {
	deleted := false
	err := s.app.WithContext(ctx).RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionScheduled, scheduledFilter,
			dbx.Params{"f": feature, "k": key})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if match != nil && !match(scheduledFromRecord(rec)) {
			return nil
		}
		if err := tx.Delete(rec); err != nil {
			return err
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// DueScheduled returns pending notifications whose due time has passed. The
// caller claims each row in its own transaction, so overlapping scans cannot
// dispatch the same obligation twice.
func (s *Store) DueScheduled(ctx context.Context, now time.Time, limit int) ([]ScheduledMessage, error) {
	if limit <= 0 {
		limit = 200
	}
	records, err := s.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionScheduled,
		pb.FieldDueAt+" <= {:now}", pb.FieldDueAt, limit, 0,
		dbx.Params{"now": pb.FilterDate(now.UTC())})
	if err := emptyWhenNoRows(err); err != nil {
		return nil, err
	}
	out := make([]ScheduledMessage, 0, len(records))
	for _, rec := range records {
		out = append(out, scheduledFromRecord(rec))
	}
	return out, nil
}

// DispatchScheduled atomically removes one due obligation and runs deliver
// inside the same database transaction. A failed delivery leaves the pending
// notification untouched for the next scan.
func (s *Store) DispatchScheduled(
	ctx context.Context,
	m ScheduledMessage,
	now time.Time,
	deliver func(tx core.App, current ScheduledMessage) error,
) (bool, error) {
	dispatched := false
	err := s.app.WithContext(ctx).RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionScheduled, scheduledFilter,
			dbx.Params{"f": m.Feature, "k": m.Key})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		current := scheduledFromRecord(rec)
		if current.DueAt.After(now) {
			return nil
		}
		if err := tx.Delete(rec); err != nil {
			return err
		}
		if err := deliver(tx, current); err != nil {
			return err
		}
		dispatched = true
		return nil
	})
	return dispatched, err
}
