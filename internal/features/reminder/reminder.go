// SPDX-License-Identifier: GPL-3.0-or-later

// Package reminder implements user-scoped countdown notifications. A pending
// reminder is one durable scheduled notification keyed by its owner; delivery is
// performed by the framework at the next full minute, without the assistant.
package reminder

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key = "reminder"

	minDuration = time.Minute
	maxDuration = 24 * time.Hour
	cooldown    = 5 * time.Minute
)

type Feature struct {
	host *framework.Host
	now  func() time.Time
	pick func(int) int

	// setMu serializes the in-memory creation cooldown with the durable
	// one-per-user insert. Cooldowns are rate limits, not durable obligations;
	// they intentionally reset on restart, like the framework's other buckets.
	setMu     sync.Mutex
	cooldowns map[id.UserID]time.Time
}

func New() *Feature {
	return &Feature{
		now:       time.Now,
		pick:      randomIndex,
		cooldowns: make(map[id.UserID]time.Time),
	}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Reminders",
		Description: "Set one personal reminder and get notified in the same conversation when it finishes.",
		Role:        framework.Member,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	if host == nil {
		return nil
	}
	f.host = host
	if err := host.CommandGroup(framework.CommandGroupSpec{Path: []string{"reminder"}, Summary: "Reminders", Order: 30}); err != nil {
		return err
	}
	for _, spec := range f.commands() {
		if err := host.Command(spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) scheduled() *framework.ScheduledMessagesAPI {
	return f.host.ScheduledMessages()
}

func (f *Feature) reminders(ctx context.Context) ([]framework.ScheduledMessage, error) {
	items, err := f.scheduled().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("load reminders: %w", err)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].DueAt.Equal(items[j].DueAt) {
			return items[i].Key < items[j].Key
		}
		return items[i].DueAt.Before(items[j].DueAt)
	})
	return items, nil
}

func (f *Feature) ownReminder(ctx context.Context, actor id.UserID) (framework.ScheduledMessage, bool, error) {
	items, err := f.reminders(ctx)
	if err != nil {
		return framework.ScheduledMessage{}, false, err
	}
	for _, item := range items {
		if item.Key == string(actor) {
			return item, true, nil
		}
	}
	return framework.ScheduledMessage{}, false, nil
}

func (f *Feature) cooldownRemaining(actor id.UserID, now time.Time) time.Duration {
	f.setMu.Lock()
	defer f.setMu.Unlock()
	until, ok := f.cooldowns[actor]
	if !ok || !now.Before(until) {
		return 0
	}
	return until.Sub(now)
}

func (f *Feature) pruneCooldownsLocked(now time.Time) {
	for actor, until := range f.cooldowns {
		if !now.Before(until) {
			delete(f.cooldowns, actor)
		}
	}
}

// roundUpMinute returns the first whole UTC minute at or after target. The
// maximum is checked after rounding so the actual wait can never exceed 24h.
func roundUpMinute(now time.Time, duration time.Duration) (time.Time, error) {
	if duration < minDuration {
		return time.Time{}, fmt.Errorf("reminders must be at least %s long", formatDuration(minDuration))
	}
	if duration > maxDuration {
		return time.Time{}, fmt.Errorf("reminders must be at most %s long", formatDuration(maxDuration))
	}
	now = now.UTC()
	target := now.Add(duration)
	due := target.Truncate(time.Minute)
	if due.Before(target) {
		due = due.Add(time.Minute)
	}
	if due.Sub(now) > maxDuration {
		return time.Time{}, errors.New("after rounding to a full minute, the reminder would exceed 24 hours; choose a slightly shorter duration")
	}
	return due.UTC(), nil
}

func parseDuration(raw string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, errors.New("duration must look like 10m, 90s or 1h30m")
	}
	if d%time.Second != 0 {
		return 0, errors.New("duration must use whole seconds or longer units")
	}
	return d, nil
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	hours := int(d / time.Hour)
	minutes := int((d % time.Hour) / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	parts := make([]string, 0, 3)
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	if seconds > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", seconds))
	}
	return strings.Join(parts, " ")
}

func formatDue(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func (f *Feature) roomLabel(roomID id.RoomID) string {
	return f.host.Label(framework.KindRoom, roomID)
}
