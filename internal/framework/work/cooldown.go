// SPDX-License-Identifier: GPL-3.0-or-later

package work

import (
	"sync"
	"time"
)

// CooldownGate admits one in-flight operation per key and enforces a minimum
// interval between starts for that key. It is intentionally in-memory and
// bounded: it protects inference slots and command handlers, not durable
// business state.
type CooldownGate struct {
	mu       sync.Mutex
	entries  map[string]cooldownEntry
	interval time.Duration
	maxKeys  int
	now      func() time.Time
}

type cooldownEntry struct {
	next     time.Time
	inFlight bool
}

func NewCooldownGate(interval time.Duration, maxKeys int) *CooldownGate {
	if interval < 0 {
		interval = 0
	}
	if maxKeys < 1 {
		maxKeys = 1024
	}
	return &CooldownGate{
		entries:  make(map[string]cooldownEntry),
		interval: interval,
		maxKeys:  maxKeys,
		now:      time.Now,
	}
}

// TryStart atomically reserves key. It fails while a previous operation for
// the same key is still running or before its cooldown has elapsed. Rejected
// attempts do not consume or extend the cooldown.
func (g *CooldownGate) TryStart(key string) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.pruneLocked(now)
	entry, exists := g.entries[key]
	if exists {
		if entry.inFlight || now.Before(entry.next) {
			return false
		}
	}
	if !exists && len(g.entries) >= g.maxKeys {
		return false
	}
	g.entries[key] = cooldownEntry{next: now.Add(g.interval), inFlight: true}
	return true
}

// Finish releases the in-flight reservation but retains the cooldown until
// its deadline. Finishing an unknown or already finished key is harmless.
func (g *CooldownGate) Finish(key string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, exists := g.entries[key]
	if !exists {
		return
	}
	entry.inFlight = false
	g.entries[key] = entry
}

func (g *CooldownGate) pruneLocked(now time.Time) {
	if len(g.entries) < g.maxKeys {
		return
	}
	for key, entry := range g.entries {
		if !entry.inFlight && !now.Before(entry.next) {
			delete(g.entries, key)
		}
	}
}

// SetNow is used by tests to control time deterministically.
func (g *CooldownGate) SetNow(fn func() time.Time) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.now = fn
	g.mu.Unlock()
}
