// SPDX-License-Identifier: GPL-3.0-or-later

// Package work provides bounded runtime primitives shared by the framework:
// token buckets, fair queues and periodic runners. Durable state lives in
// PocketBase; these structures protect process memory and I/O budgets.
package work

import (
	"sync"
	"time"
)

// RateLimiter is a bounded token bucket map keyed by actor, room or feature.
// Keys expire when their bucket is full and unused; a hard key cap prevents
// unbounded memory growth under distributed abuse.
type RateLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*bucket
	capacity float64
	rate     float64
	maxKeys  int
	now      func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func NewRateLimiter(capacity, ratePerSecond float64, maxKeys int) *RateLimiter {
	if capacity < 1 {
		capacity = 1
	}
	if ratePerSecond <= 0 {
		ratePerSecond = 1
	}
	if maxKeys < 1 {
		maxKeys = 1024
	}
	return &RateLimiter{
		buckets:  make(map[string]*bucket),
		capacity: capacity,
		rate:     ratePerSecond,
		maxKeys:  maxKeys,
		now:      time.Now,
	}
}

// Allow consumes one token for key. It fails closed when the map is full of
// active buckets and key is new.
func (l *RateLimiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	if key == "" {
		// Missing keys must fail closed, never bypass a protected operation.
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			return false
		}
		b = &bucket{tokens: l.capacity, last: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.capacity {
			b.tokens = l.capacity
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *RateLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < l.maxKeys {
		return
	}
	for key, b := range l.buckets {
		if now.Sub(b.last).Seconds()*l.rate >= l.capacity {
			delete(l.buckets, key)
		}
	}
}

// SetNow is used by tests to control time deterministically.
func (l *RateLimiter) SetNow(fn func() time.Time) {
	l.mu.Lock()
	l.now = fn
	l.mu.Unlock()
}
