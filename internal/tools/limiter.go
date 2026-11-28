// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/plauderparty/butler/internal/perms"
)

type rateConfig struct {
	PerUserPerMinute int `json:"per_user_per_minute"`
	PerRoomPerMinute int `json:"per_room_per_minute"`
}

type bucket struct {
	minute int64
	count  int
}

// Limiter enforces per-tool cooldowns and per-minute rate limits in memory.
// Limits are advisory: a restart clears them, which is acceptable for chat
// abuse protection.
type Limiter struct {
	mu      sync.Mutex
	last    map[string]time.Time
	buckets map[string]*bucket
	calls   int
}

// NewLimiter creates an empty limiter.
func NewLimiter() *Limiter {
	return &Limiter{
		last:    make(map[string]time.Time),
		buckets: make(map[string]*bucket),
	}
}

// Allow reports whether the invocation may proceed and, if not, how long to
// wait.
func (l *Limiter) Allow(toolKey, actor, room string, spec perms.ToolSpec) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.calls++
	if l.calls%256 == 0 {
		l.cleanup(now)
	}

	if spec.CooldownSeconds > 0 {
		key := "cd|" + toolKey + "|" + actor
		if last, ok := l.last[key]; ok {
			if wait := time.Duration(spec.CooldownSeconds)*time.Second - now.Sub(last); wait > 0 {
				return false, wait
			}
		}
		l.last[key] = now
	}

	var cfg rateConfig
	if len(spec.RateLimit) > 0 {
		_ = json.Unmarshal(spec.RateLimit, &cfg)
	}
	minute := now.Unix() / 60

	if cfg.PerUserPerMinute > 0 {
		key := "u|" + toolKey + "|" + actor
		if !l.bump(key, minute, cfg.PerUserPerMinute) {
			return false, nextMinute(now)
		}
	}
	if cfg.PerRoomPerMinute > 0 {
		key := "r|" + toolKey + "|" + room
		if !l.bump(key, minute, cfg.PerRoomPerMinute) {
			return false, nextMinute(now)
		}
	}
	return true, 0
}

func (l *Limiter) bump(key string, minute int64, limit int) bool {
	b, ok := l.buckets[key]
	if !ok || b.minute != minute {
		b = &bucket{minute: minute}
		l.buckets[key] = b
	}
	b.count++
	return b.count <= limit
}

func (l *Limiter) cleanup(now time.Time) {
	minute := now.Unix() / 60
	for key, b := range l.buckets {
		if b.minute < minute-2 {
			delete(l.buckets, key)
		}
	}
	for key, at := range l.last {
		if now.Sub(at) > 24*time.Hour {
			delete(l.last, key)
		}
	}
}

func nextMinute(now time.Time) time.Duration {
	return time.Duration(60-now.Second())*time.Second - time.Duration(now.Nanosecond())
}
