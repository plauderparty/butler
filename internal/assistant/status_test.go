// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
)

func outboxRoots(f *assistantFixture, t *testing.T) []*core.Record {
	t.Helper()
	records, err := f.fx.App.FindRecordsByFilter(
		pb.CollectionOutbox, "", "created", 100, 0,
	)
	if err != nil {
		t.Fatalf("find outbox records: %v", err)
	}
	roots := make([]*core.Record, 0, 3)
	for _, rec := range records {
		if rec.GetString(pb.FieldMessageOperation) == pb.MessageReplaceable {
			roots = append(roots, rec)
		}
	}
	return roots
}

func outboxBody(rec *core.Record) string {
	data, _ := json.Marshal(rec.Get(pb.FieldContent))
	var content struct{ Body string }
	_ = json.Unmarshal(data, &content)
	return content.Body
}

func waitForRoots(t *testing.T, f *assistantFixture, n int) []*core.Record {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if roots := outboxRoots(f, t); len(roots) >= n {
			return roots[:n]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("waiting messages did not reach %d; got %d", n, len(outboxRoots(f, t)))
	return nil
}

func waitForBody(t *testing.T, f *assistantFixture, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := f.fx.App.FindRecordById(pb.CollectionOutbox, id)
		if err == nil && outboxBody(rec) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec, _ := f.fx.App.FindRecordById(pb.CollectionOutbox, id)
	got := ""
	if rec != nil {
		got = outboxBody(rec)
	}
	t.Fatalf("temporary message body = %q, want %q", got, want)
}

func TestQueuedRequestsShowPositionAndOnlyEditWhenChanged(t *testing.T) {
	started1, started2, started3 := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release1, release2 := make(chan struct{}), make(chan struct{})
	r1 := reply("one")
	r1.Started, r1.Release = started1, release1
	r2 := reply("two")
	r2.Started, r2.Release = started2, release2
	r3 := reply("three")
	r3.Started = started3
	f := newAssistantFixture(t, r1, r2, r3)
	f.svc.statusInterval = 120 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	f.svc.Start(ctx)
	defer func() { cancel(); f.svc.Wait() }()

	first := f.message(t, f.room, f.owner, "first")
	second := f.message(t, f.room, f.owner, "second")
	third := f.message(t, f.room, f.owner, "third")
	if !f.svc.Offer(first) {
		t.Fatal("first request was not accepted")
	}
	select {
	case <-started1:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not start")
	}
	if !f.svc.Offer(second) || !f.svc.Offer(third) {
		t.Fatal("queued requests were not accepted")
	}
	if f.svc.Offer(f.message(t, f.room, f.owner, "overflow")) {
		t.Fatal("queue accepted a request beyond its per-scope bound")
	}
	roots := waitForRoots(t, f, 3)
	time.Sleep(20 * time.Millisecond)
	if got := len(outboxRoots(f, t)); got != 3 {
		t.Fatalf("rejected request created a waiting message: %d roots", got)
	}
	var secondRoot, thirdRoot *core.Record
	bodies := make([]string, 3)
	for i, rec := range roots {
		bodies[i] = outboxBody(rec)
		switch {
		case strings.HasSuffix(bodies[i], " (Queue #2)"):
			thirdRoot = rec
		case strings.HasSuffix(bodies[i], " (Queue #1)"):
			secondRoot = rec
		}
	}
	if secondRoot == nil || thirdRoot == nil {
		t.Fatalf("queue positions missing from initial messages: %q", bodies)
	}
	secondBase := strings.TrimSuffix(outboxBody(secondRoot), " (Queue #1)")
	thirdBase := strings.TrimSuffix(outboxBody(thirdRoot), " (Queue #2)")

	close(release1)
	select {
	case <-started2:
	case <-time.After(3 * time.Second):
		t.Fatal("second request did not start")
	}
	// The update is coalesced behind the per-message interval.
	time.Sleep(30 * time.Millisecond)
	if got := outboxBody(mustRecord(t, f, secondRoot.Id)); got != secondBase+" (Queue #1)" {
		t.Fatalf("status changed before throttle elapsed: %q", got)
	}
	waitForBody(t, f, secondRoot.Id, secondBase)
	waitForBody(t, f, thirdRoot.Id, thirdBase+" (Queue #1)")

	close(release2)
	select {
	case <-started3:
	case <-time.After(3 * time.Second):
		t.Fatal("third request did not start")
	}
}

func mustRecord(t *testing.T, f *assistantFixture, rid string) *core.Record {
	t.Helper()
	rec, err := f.fx.App.FindRecordById(pb.CollectionOutbox, rid)
	if err != nil {
		t.Fatalf("find outbox record: %v", err)
	}
	return rec
}
