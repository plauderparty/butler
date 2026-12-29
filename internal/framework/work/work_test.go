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
