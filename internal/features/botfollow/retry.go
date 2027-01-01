// SPDX-License-Identifier: GPL-3.0-or-later

package botfollow

import (
	"sort"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"
)

const (
	defaultRetryBase         = 30 * time.Second
	defaultRetryMax          = 30 * time.Minute
	defaultUnresolvableDelay = 24 * time.Hour
)

type retryKey struct {
	spaceID id.RoomID
	roomID  id.RoomID
}

type retryEntry struct {
	attempts     int
	next         time.Time
	unresolvable bool
	parentID     id.RoomID
	via          []string
}

type unresolvedChild struct {
	RoomID   id.RoomID
	ParentID id.RoomID
	Via      []string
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
	entry.unresolvable = false
	entry.parentID = ""
	entry.via = nil
	delay := r.base
	for i := 1; i < entry.attempts && delay < r.max; i++ {
		delay *= 2
		if delay > r.max {
			delay = r.max
		}
	}
	entry.next = r.now().Add(delay)
	if len(r.entries) >= 4096 {
		now := r.now()
		for existingKey, existing := range r.entries {
			if !now.Before(existing.next) {
				delete(r.entries, existingKey)
			}
		}
	}
	r.entries[key] = entry
}

// Block records an explicit unresolvable-room failure for one Space child.
// It uses a long recovery delay and remembers the parent and routing metadata
// that failed so it can be cleared automatically when the Space changes.
func (r *retryTracker) Block(key retryKey, parentID id.RoomID, via []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[key] = retryEntry{
		attempts:     1,
		next:         r.now().Add(defaultUnresolvableDelay),
		unresolvable: true,
		parentID:     parentID,
		via:          append([]string(nil), via...),
	}
}

// Unresolvable reports whether key is blocked and which routing metadata was
// observed when it failed.
func (r *retryTracker) Unresolvable(key retryKey) (parentID id.RoomID, via []string, blocked bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[key]
	if !ok || !entry.unresolvable {
		return "", nil, false
	}
	return entry.parentID, append([]string(nil), entry.via...), true
}

func (r *retryTracker) ClearBlocked(key retryKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.entries[key]; ok && entry.unresolvable {
		delete(r.entries, key)
		return true
	}
	return false
}

func (r *retryTracker) UnresolvedForSpace(spaceID id.RoomID) []unresolvedChild {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]unresolvedChild, 0)
	for key, entry := range r.entries {
		if key.spaceID != spaceID || !entry.unresolvable {
			continue
		}
		out = append(out, unresolvedChild{
			RoomID:   key.roomID,
			ParentID: entry.parentID,
			Via:      append([]string(nil), entry.via...),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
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
	if len(r.reasons) >= 8192 {
		for existing := range r.reasons {
			if existing != key {
				delete(r.reasons, existing)
				break
			}
		}
	}
	r.reasons[key] = reason
	return true
}

func (r *reasonTracker) Clear(key retryKey) {
	r.mu.Lock()
	delete(r.reasons, key)
	r.mu.Unlock()
}
