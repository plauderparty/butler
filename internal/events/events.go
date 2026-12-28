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
	KindMessage     Kind = "message"
	KindState       Kind = "room.state"
	KindMember      Kind = "room.member"
	KindInvite      Kind = "room.invite"
	KindSpaceChild  Kind = "space.child"
	KindRoomUpgrade Kind = "room.upgrade"
	KindBotKicked   Kind = "bot.kicked"
)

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
	Content   json.RawMessage
}

type Handler func(context.Context, Event) error

type Subscription struct {
	Name    string
	Kinds   []Kind
	Rooms   []id.RoomID
	Users   []id.UserID
	Handler Handler
}

func (s Subscription) matches(evt Event) bool {
	if len(s.Kinds) > 0 && !containsKind(s.Kinds, evt.Kind) {
		return false
	}
	if len(s.Rooms) > 0 && !containsRoom(s.Rooms, evt.RoomID) {
		return false
	}
	if len(s.Users) > 0 && !containsUser(s.Users, evt.Actor) {
		return false
	}
	return true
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

func (b *Bus) Subscribe(sub Subscription) func() {
	b.mu.Lock()
	b.subs = append(b.subs, sub)
	idx := len(b.subs) - 1
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if idx >= 0 && idx < len(b.subs) {
			b.subs[idx].Handler = nil
		}
	}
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
func containsRoom(list []id.RoomID, v id.RoomID) bool {
	for _, r := range list {
		if r == v {
			return true
		}
	}
	return false
}
func containsUser(list []id.UserID, v id.UserID) bool {
	for _, u := range list {
		if u == v {
			return true
		}
	}
	return false
}
