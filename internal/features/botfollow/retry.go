// SPDX-License-Identifier: GPL-3.0-or-later

package botfollow

import (
	"sync"
	"time"

	"maunium.net/go/mautrix/id"
)

const (
	defaultRetryBase = 30 * time.Second
	defaultRetryMax  = 30 * time.Minute
)

type retryKey struct {
	spaceID id.RoomID
	roomID  id.RoomID
}

type retryEntry struct {
	attempts int
	next     time.Time
}

// retryTracker applies per-Space-child exponential backoff to failed or queued
// join attempts. Its clock is injectable so backoff behaviour is testable.
type retryTracker struct {
	mu      sync.Mutex
	entries map[retryKey]retryEntry
	base    time.Duration
	max     time.Duration
	now     func() time.Time
}

func newRetryTracker() *retryTracker {
	return &retryTracker{
		entries: make(map[retryKey]retryEntry),
		base:    defaultRetryBase,
		max:     defaultRetryMax,
		now:     time.Now,
	}
}

func (r *retryTracker) Ready(key retryKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[key]
	return !ok || !r.now().Before(entry.next)
}

func (r *retryTracker) Defer(key retryKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[key]
	entry.attempts++
	delay := r.base
	for i := 1; i < entry.attempts && delay < r.max; i++ {
		delay *= 2
		if delay > r.max {
			delay = r.max
		}
	}
	entry.next = r.now().Add(delay)
	r.entries[key] = entry
}

func (r *retryTracker) Clear(key retryKey) {
	r.mu.Lock()
	delete(r.entries, key)
	r.mu.Unlock()
}

// reasonTracker logs a child decision only when its reason changes, avoiding
// a warning every reconciliation cycle for the same skipped room.
type reasonTracker struct {
	mu      sync.Mutex
	reasons map[retryKey]string
}

func newReasonTracker() *reasonTracker {
	return &reasonTracker{reasons: make(map[retryKey]string)}
}

func (r *reasonTracker) Changed(key retryKey, reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reasons[key] == reason {
		return false
	}
	r.reasons[key] = reason
	return true
}

func (r *reasonTracker) Clear(key retryKey) {
	r.mu.Lock()
	delete(r.reasons, key)
	r.mu.Unlock()
}
