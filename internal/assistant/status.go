// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/plauderparty/butler/internal/framework/command"
)

// statusUpdateInterval bounds Matrix edits for one temporary message. Status
// changes are coalesced, so unchanged text never causes an edit.
const statusUpdateInterval = time.Second

// requestStatus owns one replaceable waiting message and renders only
// meaningful changes: queue advancement and the transition to inference.
type requestStatus struct {
	router   *command.Router
	msg      command.ChatMessage
	base     string
	interval time.Duration
	ready    chan struct{}
	stop     chan struct{}
	done     chan struct{}

	mu       sync.Mutex
	queued   bool
	ahead    int
	desired  string
	rendered string
	turn     *command.ChatTurn
	closed   bool
}

func newRequestStatus(router *command.Router, msg command.ChatMessage, base string, interval time.Duration) *requestStatus {
	s := &requestStatus{
		router: router, msg: msg, base: base, interval: interval,
		ready: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{}),
		queued: true,
	}
	s.desired = s.renderLocked()
	return s
}

// Start creates the placeholder and begins periodic, change-only updates.
func (s *requestStatus) Start() { go s.run() }

func (s *requestStatus) renderLocked() string {
	if !s.queued {
		return s.base
	}
	if s.ahead <= 0 {
		return s.base + " · next"
	}
	return fmt.Sprintf("%s · %d ahead", s.base, s.ahead)
}

// SetAhead updates the exact number of requests the scheduler will serve
// first. It is ignored once inference starts.
func (s *requestStatus) SetAhead(ahead int) {
	s.mu.Lock()
	if !s.closed && s.queued {
		s.ahead = ahead
		s.desired = s.renderLocked()
	}
	s.mu.Unlock()
}

// SetRunning moves the message from queue text to plain thinking text.
func (s *requestStatus) SetRunning() {
	s.mu.Lock()
	if !s.closed && s.queued {
		s.queued = false
		s.desired = s.renderLocked()
	}
	s.mu.Unlock()
}

// Ready closes once the placeholder has been created or creation failed, so
// inference never starts before its waiting message exists.
func (s *requestStatus) Ready() <-chan struct{} { return s.ready }

// Bind attaches the turn to ctx so the first visible response replaces it.
func (s *requestStatus) Bind(ctx context.Context) context.Context {
	s.mu.Lock()
	turn := s.turn
	s.mu.Unlock()
	if turn == nil {
		return ctx
	}
	return turn.Bind(ctx)
}

// Close stops updates and removes an unanswered temporary message.
func (s *requestStatus) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.stop)
	s.mu.Unlock()
	<-s.done
	s.mu.Lock()
	turn := s.turn
	s.turn = nil
	s.mu.Unlock()
	if turn != nil {
		turn.Close()
	}
}

func (s *requestStatus) run() {
	defer close(s.done)

	// The initial rendering uses the state at admission, so a request that
	// starts immediately never briefly displays a stale queue position.
	s.mu.Lock()
	initial := s.desired
	turn, err := s.router.NewChatTurn(context.Background(), s.msg.RoomID, s.msg.Event.ID, initial)
	if err == nil {
		s.turn = turn
		s.rendered = initial
	}
	s.mu.Unlock()
	close(s.ready)
	if turn == nil {
		<-s.stop
		return
	}

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.mu.Lock()
			desired, rendered, closed := s.desired, s.rendered, s.closed
			s.mu.Unlock()
			if closed || desired == rendered {
				continue
			}
			if err := turn.Update(context.Background(), desired); err == nil {
				s.mu.Lock()
				s.rendered = desired
				s.mu.Unlock()
			}
		}
	}
}
