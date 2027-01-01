// SPDX-License-Identifier: GPL-3.0-or-later

package work

import (
	"context"
	"sync"
)

// Ticket is one queued value. Its identifier is stable for the lifetime of the
// queue and can be used to look up its current service position without
// exposing the queue's scheduling order as mutable state.
type Ticket[T any] struct {
	id   uint64
	key  string
	item T
}

// ID returns the queue-local ticket identifier.
func (t *Ticket[T]) ID() uint64 {
	if t == nil {
		return 0
	}
	return t.id
}

// Item returns the queued value.
func (t *Ticket[T]) Item() T {
	var zero T
	if t == nil {
		return zero
	}
	return t.item
}

// FairQueue is a bounded in-memory queue with per-key fairness. Each key has
// its own FIFO capped at maxPerKey and keys are served round-robin, so one
// room or user cannot starve everyone else. The zero value is not usable.
type FairQueue[T any] struct {
	mu        sync.Mutex
	queues    map[string][]*Ticket[T]
	order     []string
	total     int
	maxTotal  int
	maxPerKey int
	nextID    uint64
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
		queues:    make(map[string][]*Ticket[T]),
		maxTotal:  maxTotal,
		maxPerKey: maxPerKey,
		wake:      make(chan struct{}, 1),
	}
}

// Offer enqueues item without blocking. It returns false when the global or
// per-key bound is reached.
func (q *FairQueue[T]) Offer(key string, item T) bool {
	_, ok := q.OfferTicket(key, item)
	return ok
}

// OfferTicket is Offer with a stable handle for position queries.
func (q *FairQueue[T]) OfferTicket(key string, item T) (*Ticket[T], bool) {
	if key == "" {
		key = "_"
	}
	q.mu.Lock()
	if q.total >= q.maxTotal || len(q.queues[key]) >= q.maxPerKey {
		q.mu.Unlock()
		return nil, false
	}
	if len(q.queues[key]) == 0 {
		q.order = append(q.order, key)
	}
	q.nextID++
	ticket := &Ticket[T]{id: q.nextID, key: key, item: item}
	q.queues[key] = append(q.queues[key], ticket)
	q.total++
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return ticket, true
}

// Take blocks until an item is available or ctx is cancelled. Keys are
// rotated after each pop, providing fair service across conversations.
func (q *FairQueue[T]) Take(ctx context.Context) (T, bool) {
	var zero T
	ticket, ok := q.TakeTicket(ctx)
	if !ok {
		return zero, false
	}
	return ticket.item, true
}

// TakeTicket is Take with the queue handle removed from the waiting set. The
// returned ticket is no longer included in position calculations.
func (q *FairQueue[T]) TakeTicket(ctx context.Context) (*Ticket[T], bool) {
	for {
		q.mu.Lock()
		if len(q.order) > 0 {
			key := q.order[0]
			items := q.queues[key]
			ticket := items[0]
			items = items[1:]
			q.total--
			if len(items) == 0 {
				delete(q.queues, key)
				q.order = q.order[1:]
			} else {
				q.queues[key] = items
				q.order = append(q.order[1:], key)
			}
			hasMore := q.total > 0
			q.mu.Unlock()
			if hasMore {
				select {
				case q.wake <- struct{}{}:
				default:
				}
			}
			return ticket, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false
		case <-q.wake:
		}
	}
}

// Ahead returns how many tickets the scheduler will take before ticket. Zero
// means next. Removed or unknown tickets return -1.
func (q *FairQueue[T]) Ahead(ticket *Ticket[T]) int {
	if ticket == nil {
		return -1
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	ordered := q.snapshotLocked()
	for i, queued := range ordered {
		if queued.id == ticket.id {
			return i
		}
	}
	return -1
}

// Snapshot returns the waiting tickets in their exact future service order.
// It is a point-in-time view; concurrent Offer or Take calls may change it.
func (q *FairQueue[T]) Snapshot() []*Ticket[T] {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.snapshotLocked()
}

// snapshotLocked flattens the round-robin key rotation without mutating the
// queue. Each pass takes the next ticket from every key, matching TakeTicket.
func (q *FairQueue[T]) snapshotLocked() []*Ticket[T] {
	if q.total == 0 {
		return nil
	}
	ordered := make([]*Ticket[T], 0, q.total)
	offset := make(map[string]int, len(q.order))
	for {
		added := false
		for _, key := range q.order {
			items := q.queues[key]
			index := offset[key]
			if index >= len(items) {
				continue
			}
			ordered = append(ordered, items[index])
			offset[key]++
			added = true
		}
		if !added {
			return ordered
		}
	}
}

// Drain removes and returns every waiting ticket in service order. It is used
// during shutdown so accepted work can release resources deterministically.
func (q *FairQueue[T]) Drain() []*Ticket[T] {
	q.mu.Lock()
	defer q.mu.Unlock()
	ordered := q.snapshotLocked()
	q.queues = make(map[string][]*Ticket[T])
	q.order = nil
	q.total = 0
	return ordered
}

// Len returns the number of queued items.
func (q *FairQueue[T]) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.total
}
