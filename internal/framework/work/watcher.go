// SPDX-License-Identifier: GPL-3.0-or-later

package work

import (
	"context"
	"time"
)

// WatcherOptions configures a debounced periodic worker.
type WatcherOptions struct {
	Interval time.Duration
	Initial  time.Duration
	Debounce time.Duration
}

// RunWatcher runs work initially, on a fixed interval, and after wake signals
// coalesced by a short debounce. It returns when ctx is cancelled.
func RunWatcher(ctx context.Context, wake <-chan struct{}, opts WatcherOptions, fn func(context.Context)) {
	if opts.Interval <= 0 {
		opts.Interval = time.Minute
	}
	if opts.Initial <= 0 {
		if ctx.Err() != nil {
			return
		}
		fn(ctx)
	}
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	var initialC <-chan time.Time
	if opts.Initial > 0 {
		initial := time.NewTimer(opts.Initial)
		defer initial.Stop()
		initialC = initial.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-initialC:
			initialC = nil
		case <-ticker.C:
		case <-wake:
			if opts.Debounce > 0 {
				timer := time.NewTimer(opts.Debounce)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
		fn(ctx)
	}
}
