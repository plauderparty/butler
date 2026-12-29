// SPDX-License-Identifier: GPL-3.0-or-later

package work

import (
	"context"
	"sync"
)

// FairQueue is a bounded in-memory queue with per-key fairness. Each key has
// its own FIFO capped at maxPerKey and keys are served round-robin, so one
// room or user cannot starve everyone else. The zero value is not usable.
type FairQueue[T any] struct {
	mu        sync.Mutex
	queues    map[string][]T
	order     []string
	total     int
	maxTotal  int
	maxPerKey int
	wake      chan struct{}
}

func NewFairQueue[T any](maxTotal, maxPerKey int) *FairQueue[T] {
	if maxTotal < 1 {
		maxTotal = 1
	}
	if maxPerKey < 1 {
		maxPerKey = 1
	}
	return &FairQueue[T]{
		queues:    make(map[string][]T),
		maxTotal:  maxTotal,
		maxPerKey: maxPerKey,
		wake:      make(chan struct{}, 1),
	}
}

// Offer enqueues item without blocking. It returns false when the global or
// per-key bound is reached.
func (q *FairQueue[T]) Offer(key string, item T) bool {
	if key == "" {
		key = "_"
	}
	q.mu.Lock()
	if q.total >= q.maxTotal {
		q.mu.Unlock()
		return false
	}
	items := q.queues[key]
	if len(items) >= q.maxPerKey {
		q.mu.Unlock()
		return false
	}
	if len(items) == 0 {
		q.order = append(q.order, key)
	}
	q.queues[key] = append(items, item)
	q.total++
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

// Take blocks until an item is available or ctx is cancelled. Keys are
// rotated after each pop, providing fair service across conversations.
func (q *FairQueue[T]) Take(ctx context.Context) (T, bool) {
	var zero T
	for {
		q.mu.Lock()
		if len(q.order) > 0 {
			key := q.order[0]
			items := q.queues[key]
			item := items[0]
			items = items[1:]
			q.total--
			if len(items) == 0 {
				delete(q.queues, key)
				q.order = q.order[1:]
			} else {
				q.queues[key] = items
				q.order = append(q.order[1:], key)
			}
			q.mu.Unlock()
			return item, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return zero, false
		case <-q.wake:
		}
	}
}

// Len returns the number of queued items.
func (q *FairQueue[T]) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.total
}
