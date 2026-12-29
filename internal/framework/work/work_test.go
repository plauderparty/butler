// SPDX-License-Identifier: GPL-3.0-or-later

package work

import (
	"context"
	"testing"
	"time"
)

func TestRateLimiterBoundsBurstAndRefills(t *testing.T) {
	now := time.Unix(100, 0)
	limiter := NewRateLimiter(2, 1, 2)
	limiter.SetNow(func() time.Time { return now })
	if !limiter.Allow("a") || !limiter.Allow("a") {
		t.Fatal("initial burst rejected")
	}
	if limiter.Allow("a") {
		t.Fatal("burst beyond capacity accepted")
	}
	if !limiter.Allow("b") {
		t.Fatal("second key rejected")
	}
	if limiter.Allow("c") {
		t.Fatal("new key accepted while bucket map is full")
	}
	now = now.Add(time.Second)
	if !limiter.Allow("a") {
		t.Fatal("token did not refill")
	}
}

func TestFairQueueRotatesKeysAndEnforcesPerKeyBound(t *testing.T) {
	q := NewFairQueue[int](5, 2)
	if !q.Offer("a", 1) || !q.Offer("a", 2) {
		t.Fatal("failed to fill key a")
	}
	if q.Offer("a", 3) {
		t.Fatal("per-key bound exceeded")
	}
	if !q.Offer("b", 4) || !q.Offer("b", 5) || !q.Offer("c", 6) {
		t.Fatal("failed to enqueue other keys")
	}
	if q.Offer("d", 7) {
		t.Fatal("global bound exceeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []int
	for i := 0; i < 5; i++ {
		item, ok := q.Take(ctx)
		if !ok {
			t.Fatal("take cancelled")
		}
		got = append(got, item)
	}
	want := []int{1, 4, 6, 2, 5}
	if len(got) != len(want) {
		t.Fatalf("fair order = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fair order = %v, want %v", got, want)
		}
	}
	if q.Len() != 0 {
		t.Fatalf("queue not empty: %d", q.Len())
	}
	cancel()
	if _, ok := q.Take(ctx); ok {
		t.Fatal("take on closed context returned item")
	}
}

func TestCooldownGateEnforcesIntervalAndSingleFlight(t *testing.T) {
	now := time.Unix(100, 0)
	gate := NewCooldownGate(time.Second, 2)
	gate.SetNow(func() time.Time { return now })
	if !gate.TryStart("a") {
		t.Fatal("initial start rejected")
	}
	if gate.TryStart("a") {
		t.Fatal("concurrent start accepted")
	}
	now = now.Add(500 * time.Millisecond)
	gate.Finish("a")
	if gate.TryStart("a") {
		t.Fatal("cooldown interval was not respected after finish")
	}
	if !gate.TryStart("b") {
		t.Fatal("other key was blocked")
	}
	gate.Finish("b")
	now = now.Add(500 * time.Millisecond)
	if !gate.TryStart("a") {
		t.Fatal("start rejected after cooldown")
	}
	gate.Finish("a")
	now = now.Add(time.Second)
	if !gate.TryStart("c") {
		t.Fatal("freed key slot was not reusable")
	}
}

func TestCooldownGateFailsClosedWhenFull(t *testing.T) {
	now := time.Unix(100, 0)
	gate := NewCooldownGate(time.Hour, 1)
	gate.SetNow(func() time.Time { return now })
	if !gate.TryStart("a") {
		t.Fatal("initial key rejected")
	}
	if gate.TryStart("b") {
		t.Fatal("new key accepted while map was full")
	}
	gate.Finish("a")
	now = now.Add(2 * time.Hour)
	gate.Finish("b")
	if !gate.TryStart("b") {
		t.Fatal("expired key did not free capacity")
	}
}

func TestFairQueueTicketsExposeExactServiceOrder(t *testing.T) {
	q := NewFairQueue[int](5, 2)
	a1, ok := q.OfferTicket("a", 1)
	if !ok {
		t.Fatal("a1 rejected")
	}
	a2, _ := q.OfferTicket("a", 2)
	b1, _ := q.OfferTicket("b", 4)
	c1, _ := q.OfferTicket("c", 6)
	want := []int{1, 4, 6, 2}
	for i, ticket := range []*Ticket[int]{a1, b1, c1, a2} {
		if got := q.Ahead(ticket); got != i {
			t.Fatalf("ticket %d ahead = %d, want %d", ticket.Item(), got, i)
		}
	}
	snapshot := q.Snapshot()
	for i, ticket := range snapshot {
		if ticket.Item() != want[i] {
			t.Fatalf("snapshot[%d] = %d, want %d", i, ticket.Item(), want[i])
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	taken, ok := q.TakeTicket(ctx)
	if !ok || taken != a1 {
		t.Fatal("first ticket was not the first scheduled item")
	}
	if got := q.Ahead(b1); got != 0 {
		t.Fatalf("b1 after take = %d, want next", got)
	}
	if got := q.Ahead(a1); got != -1 {
		t.Fatalf("taken ticket ahead = %d, want -1", got)
	}
}

func TestFairQueuePerKeyTicketsStayFIFO(t *testing.T) {
	q := NewFairQueue[string](4, 2)
	a1, _ := q.OfferTicket("a", "a1")
	a2, _ := q.OfferTicket("a", "a2")
	b1, _ := q.OfferTicket("b", "b1")
	if got := q.Ahead(a2); got != 2 {
		t.Fatalf("a2 ahead = %d, want 2", got)
	}
	if got := q.Ahead(b1); got != 1 {
		t.Fatalf("b1 ahead = %d, want 1", got)
	}
	snapshot := q.Snapshot()
	if snapshot[0] != a1 || snapshot[2] != a2 || snapshot[1] != b1 {
		t.Fatalf("service order changed: %q, %q, %q", snapshot[0].Item(), snapshot[1].Item(), snapshot[2].Item())
	}
}
