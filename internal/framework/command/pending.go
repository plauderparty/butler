// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"time"
)

const (
	pendingTTL      = 5 * time.Minute
	maxPendingItems = 1024
)

func (r *Router) prunePendingLocked(now time.Time) {
	for k, p := range r.pending {
		if now.After(p.expires) {
			delete(r.pending, k)
		}
	}
	for k, p := range r.pendingTarget {
		if now.After(p.expires) {
			delete(r.pendingTarget, k)
		}
	}
	for k, p := range r.pendingConfirm {
		if now.After(p.expires) {
			delete(r.pendingConfirm, k)
		}
	}
}

func (r *Router) setPending(key pendingKey, p pendingCommand) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if _, exists := r.pending[key]; !exists && len(r.pending)+len(r.pendingTarget)+len(r.pendingConfirm) >= maxPendingItems {
		return false
	}
	r.pending[key] = p
	return true
}

func (r *Router) takePending(key pendingKey) (pendingCommand, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	p, ok := r.pending[key]
	if !ok {
		return pendingCommand{}, false
	}
	delete(r.pending, key)
	if r.now().After(p.expires) {
		return pendingCommand{}, false
	}
	return p, true
}

func (r *Router) clearPending(key pendingKey) {
	r.mu.Lock()
	delete(r.pending, key)
	delete(r.pendingTarget, key)
	delete(r.pendingConfirm, key)
	r.mu.Unlock()
}

func (r *Router) setChatTarget(key pendingKey, p pendingChatTarget) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if _, exists := r.pendingTarget[key]; !exists && len(r.pending)+len(r.pendingTarget)+len(r.pendingConfirm) >= maxPendingItems {
		return false
	}
	delete(r.pendingConfirm, key)
	r.pendingTarget[key] = p
	return true
}

func (r *Router) takeChatTarget(key pendingKey) (pendingChatTarget, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	p, ok := r.pendingTarget[key]
	if !ok {
		return pendingChatTarget{}, false
	}
	delete(r.pendingTarget, key)
	if r.now().After(p.expires) {
		return pendingChatTarget{}, false
	}
	return p, true
}

func (r *Router) setChatConfirm(key pendingKey, p pendingChatConfirm) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if _, exists := r.pendingConfirm[key]; !exists && len(r.pending)+len(r.pendingTarget)+len(r.pendingConfirm) >= maxPendingItems {
		return false
	}
	delete(r.pendingTarget, key)
	r.pendingConfirm[key] = p
	return true
}

func (r *Router) takeChatConfirm(key pendingKey) (pendingChatConfirm, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	p, ok := r.pendingConfirm[key]
	if !ok {
		return pendingChatConfirm{}, false
	}
	delete(r.pendingConfirm, key)
	if r.now().After(p.expires) {
		return pendingChatConfirm{}, false
	}
	return p, true
}

// hasChatFollowUp peeks without consuming. The router uses it to route a
// plain "yes" or target number in a group before normal mention/trigger
// parsing, because the actor is answering a prompt Butler itself sent.
func (r *Router) hasChatFollowUp(key pendingKey) (pendingChatTarget, pendingChatConfirm, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if p, ok := r.pendingTarget[key]; ok {
		return p, pendingChatConfirm{}, true
	}
	if p, ok := r.pendingConfirm[key]; ok {
		return pendingChatTarget{}, p, true
	}
	return pendingChatTarget{}, pendingChatConfirm{}, false
}
