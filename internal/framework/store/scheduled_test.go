// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestScheduledMessagesAreUniqueAtomicAndSettled(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	due := time.Date(2026, 12, 30, 12, 11, 0, 0, time.UTC)
	message := ScheduledMessage{
		Feature: "reminder", Key: "@alice:test", RoomID: "!room:test",
		Recipient: "@alice:test", DueAt: due, Lead: "Time's up!", Text: "pizza",
	}
	if err := st.PutScheduled(ctx, message); err != nil {
		t.Fatal(err)
	}
	if err := st.PutScheduled(ctx, message); !errors.Is(err, ErrScheduledExists) {
		t.Fatalf("duplicate key error = %v", err)
	}
	dueItems, err := st.DueScheduled(ctx, due.Add(-time.Second), 10)
	if err != nil || len(dueItems) != 0 {
		t.Fatalf("early due = %+v, %v", dueItems, err)
	}
	dueItems, err = st.DueScheduled(ctx, due, 10)
	if err != nil || len(dueItems) != 1 {
		t.Fatalf("due = %+v, %v", dueItems, err)
	}
	failed := errors.New("outbox unavailable")
	if dispatched, err := st.DispatchScheduled(ctx, message, due,
		func(core.App, ScheduledMessage) error { return failed }); !errors.Is(err, failed) || dispatched {
		t.Fatalf("failed dispatch = %v, %v", dispatched, err)
	}
	if items, err := st.ListScheduled(ctx, "reminder"); err != nil || len(items) != 1 {
		t.Fatalf("failed dispatch lost message: %+v, %v", items, err)
	}
	dispatched, err := st.DispatchScheduled(ctx, message, due,
		func(core.App, ScheduledMessage) error { return nil })
	if err != nil || !dispatched {
		t.Fatalf("dispatch = %v, %v", dispatched, err)
	}
	if items, err := st.ListScheduled(ctx, "reminder"); err != nil || len(items) != 0 {
		t.Fatalf("dispatched message retained: %+v, %v", items, err)
	}
}

func TestDeleteScheduledExactDoesNotRemoveReplacement(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	reviewed := ScheduledMessage{
		Feature: "reminder", Key: "@alice:test", RoomID: "!room:test",
		Recipient: "@alice:test", DueAt: time.Date(2026, 12, 30, 12, 11, 0, 0, time.UTC),
	}
	if err := st.PutScheduled(ctx, reviewed); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.DeleteScheduled(ctx, reviewed.Feature, reviewed.Key); err != nil || !ok {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	replacement := reviewed
	replacement.DueAt = reviewed.DueAt.Add(time.Minute)
	if err := st.PutScheduled(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.DeleteScheduledExact(ctx, reviewed); err != nil || ok {
		t.Fatalf("stale removal deleted replacement: %v, %v", ok, err)
	}
	if items, err := st.ListScheduled(ctx, "reminder"); err != nil || len(items) != 1 {
		t.Fatalf("replacement missing: %+v, %v", items, err)
	}
}

func TestScheduledEmptyReadsAreNotFailures(t *testing.T) {
	if err := emptyWhenNoRows(sql.ErrNoRows); err != nil {
		t.Fatalf("no rows reported as failure: %v", err)
	}
	boom := errors.New("database unavailable")
	if err := emptyWhenNoRows(boom); !errors.Is(err, boom) {
		t.Fatalf("real database error was swallowed: %v", err)
	}
	st := newTestStore(t)
	ctx := context.Background()
	items, err := st.ListScheduled(ctx, "reminder")
	if err != nil || len(items) != 0 {
		t.Fatalf("empty list = %+v, %v", items, err)
	}
	due, err := st.DueScheduled(ctx, time.Now().UTC(), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("empty due = %+v, %v", due, err)
	}
}
