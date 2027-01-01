// SPDX-License-Identifier: GPL-3.0-or-later

// Package events provides the framework's bounded in-memory event bus.
// Features subscribe to normalised Matrix events without blocking /sync.
package events

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

type Kind string

const (
	KindMessage      Kind = "message"
	KindState        Kind = "room.state"
	KindMember       Kind = "room.member"
	KindInvite       Kind = "room.invite"
	KindSpaceChild   Kind = "space.child"
	KindRoomUpgrade  Kind = "room.upgrade"
	KindRoomMetadata Kind = "room.metadata"
	KindCallMember   Kind = "room.call_member"
)

// RoomChangeKinds returns the event kinds that can change room, member or
// Space structure and therefore require feature/directory reconciliation.
func RoomChangeKinds() []Kind {
	return []Kind{KindState, KindMember, KindSpaceChild, KindRoomUpgrade, KindRoomMetadata}
}

// PresentationKinds returns the event kinds that can alter cached public
// directory content, including transient call presence.
func PresentationKinds() []Kind {
	return append(RoomChangeKinds(), KindCallMember)
}

type Event struct {
	ID        string
	Kind      Kind
	RoomID    id.RoomID
	Actor     id.UserID
	Type      event.Type
	StateKey  *string
	Timestamp time.Time
	RoomType  string
	IsDM      bool
	Encrypted bool
	// Replayed marks state hydrated from initial sync or a room-state snapshot
	// rather than a new live transition.
	Replayed bool
	Content  json.RawMessage
	// Member transitions carry the membership before and after the event. A
	// kick, unban and leave all end in "leave"; only the transition identifies
	// what the homeserver accepted.
	PreviousMembership event.Membership
	Membership         event.Membership
	Member             id.UserID
}

type Handler func(context.Context, Event) error

type Subscription struct {
	Name    string
	Kinds   []Kind
	Handler Handler
}

func (s Subscription) matches(evt Event) bool {
	return len(s.Kinds) == 0 || containsKind(s.Kinds, evt.Kind)
}

type delivery struct {
	sub Subscription
	evt Event
}

type Bus struct {
	log     zerolog.Logger
	queue   chan delivery
	mu      sync.RWMutex
	subs    []Subscription
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
}

func New(log zerolog.Logger, capacity int) *Bus {
	if capacity < 1 {
		capacity = 256
	}
	return &Bus{log: log.With().Str("component", "events").Logger(), queue: make(chan delivery, capacity)}
}

func (b *Bus) Start(parent context.Context, workers int) {
	b.mu.Lock()
	if b.started {
		b.mu.Unlock()
		return
	}
	b.started = true
	ctx, cancel := context.WithCancel(parent)
	b.cancel = cancel
	b.mu.Unlock()
	if workers < 1 {
		workers = 4
	}
	for i := 0; i < workers; i++ {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case d := <-b.queue:
					b.deliver(ctx, d)
				}
			}
		}()
	}
}

func (b *Bus) Stop() {
	b.mu.Lock()
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	b.wg.Wait()
}

func (b *Bus) Subscribe(sub Subscription) {
	b.mu.Lock()
	b.subs = append(b.subs, sub)
	b.mu.Unlock()
}

func (b *Bus) Publish(ctx context.Context, evt Event) {
	b.mu.RLock()
	subs := make([]Subscription, len(b.subs))
	copy(subs, b.subs)
	b.mu.RUnlock()
	for _, sub := range subs {
		if sub.Handler == nil || !sub.matches(evt) {
			continue
		}
		select {
		case b.queue <- delivery{sub: sub, evt: evt}:
		default:
			b.log.Warn().Str("subscriber", sub.Name).Str("kind", string(evt.Kind)).Str("event_id", evt.ID).Msg("event queue full; dropping delivery")
		}
	}
}

func (b *Bus) deliver(parent context.Context, d delivery) {
	defer func() {
		if rec := recover(); rec != nil {
			b.log.Error().Interface("panic", rec).Str("subscriber", d.sub.Name).Str("kind", string(d.evt.Kind)).Msg("event handler panicked")
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := d.sub.Handler(ctx, d.evt); err != nil {
		b.log.Warn().Err(err).Str("subscriber", d.sub.Name).Str("kind", string(d.evt.Kind)).Str("event_id", d.evt.ID).Msg("event handler failed")
	}
}

func containsKind(list []Kind, v Kind) bool {
	for _, k := range list {
		if k == v {
			return true
		}
	}
	return false
}
