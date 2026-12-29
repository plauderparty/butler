// SPDX-License-Identifier: GPL-3.0-or-later

package command

import "time"

const (
	pendingTTL      = 5 * time.Minute
	maxPendingItems = 1024
)

func (r *Router) prunePendingLocked(now time.Time) {
	for key, flow := range r.pending {
		if now.After(flow.expires) {
			delete(r.pending, key)
		}
	}
}

func (r *Router) setPending(key pendingKey, flow pendingFlow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if _, exists := r.pending[key]; !exists && len(r.pending) >= maxPendingItems {
		return false
	}
	r.pending[key] = flow
	return true
}

func (r *Router) takePending(key pendingKey) (pendingFlow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	flow, ok := r.pending[key]
	if !ok {
		return pendingFlow{}, false
	}
	delete(r.pending, key)
	return flow, true
}

func (r *Router) peekPending(key pendingKey) (pendingFlow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	flow, ok := r.pending[key]
	return flow, ok
}

func (r *Router) clearPending(key pendingKey) {
	r.mu.Lock()
	delete(r.pending, key)
	r.mu.Unlock()
}

// clearClarification removes only the exact accepted clarification, so a
// concurrent newer prompt for the same actor is never discarded.
func (r *Router) clearClarification(key pendingKey, want Clarification) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	flow, ok := r.pending[key]
	if ok && flow.kind == pendingClarify && flow.surface == surfaceAssistant && flow.clarification == want {
		delete(r.pending, key)
	}
}
