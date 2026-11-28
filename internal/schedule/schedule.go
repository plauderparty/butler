// SPDX-License-Identifier: GPL-3.0-or-later

// Package schedule provides cron validation and next-occurrence calculation
// using PocketBase's built-in cron parser, so no extra dependency is needed.
package schedule

import (
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/cron"
)

// Validate reports whether a cron expression is valid.
func Validate(expr string) error {
	_, err := cron.NewSchedule(expr)
	if err != nil {
		return fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	return nil
}

// Next returns the first minute strictly after `from` that matches expr.
// It scans at most one year ahead, which is plenty for announcements.
func Next(expr string, from time.Time) (time.Time, error) {
	sched, err := cron.NewSchedule(expr)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := from.AddDate(1, 0, 0)
	for t.Before(limit) {
		if sched.IsDue(cron.NewMoment(t)) {
			return t, nil
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, fmt.Errorf("cron expression %q does not fire within a year", expr)
}
