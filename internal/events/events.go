// SPDX-License-Identifier: GPL-3.0-or-later

// Package events is the internal event bus. Matrix events are normalised into
// small, stable events and dispatched to plugins without blocking /sync.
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

// Kind is the stable event category plugins subscribe to.
type Kind string

const (
	KindMessage       Kind = "message"
	KindState         Kind = "room.state"
	KindMember        Kind = "room.member"
	KindInvite        Kind = "room.invite"
	KindSpaceChild    Kind = "space.child"
	KindRoomUpgrade   Kind = "room.upgrade"
	KindCommand       Kind = "command"
	KindJob           Kind = "job"
	KindPluginConfig  Kind = "plugin.config"
	KindDirectorySync Kind = "directory.sync"
)

// Event is a normalised Matrix or internal event.
type Event struct {
	ID        string
	Kind      Kind
	RoomID    id.RoomID
	SpaceIDs  []id.RoomID
	Actor     id.UserID
	Type      event.Type
	StateKey  *string
	Timestamp time.Time
	RoomType  string
	IsDM      bool
	IsCall    bool
	IsThread  bool
	Encrypted bool
	Command   string
	Plugin    string
	Content   json.RawMessage
}

// Handler consumes one event. Delivery is best-effort and in-memory: a crash
// loses queued deliveries, and a retried Matrix batch can publish the same
// event again. Handlers must be idempotent and reconcile from current state.
type Handler func(context.Context, Event) error

// Subscription filters events before they are queued for a plugin.
type Subscription struct {
	Plugin string
	Kinds  []Kind
	Rooms  []id.RoomID
	Spaces []id.RoomID
	Users  []id.UserID
	// System subscriptions bypass the plugin enable/scope filter. They are
	// reserved for core services such as the public directory.
	System  bool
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
	if len(s.Spaces) > 0 && !intersectsRoom(s.Spaces, evt.SpaceIDs) {
		return false
	}
	return true
}

type delivery struct {
	sub Subscription
	evt Event
}

// Bus is a bounded in-memory event bus. A full queue drops events with a log
// line rather than blocking the Matrix sync loop.
type Bus struct {
	log     zerolog.Logger
	queue   chan delivery
	filter  func(Subscription, Event) bool
	mu      sync.RWMutex
	subs    []Subscription
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
}

// New creates a bus with a bounded queue. Start launches the workers.
func New(log zerolog.Logger, capacity int) *Bus {
	if capacity < 1 {
		capacity = 256
	}
	return &Bus{
		log:   log.With().Str("component", "events").Logger(),
		queue: make(chan delivery, capacity),
	}
}

// Start launches the workers. It is safe to call once.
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

// Stop drains workers.
func (b *Bus) Stop() {
	b.mu.Lock()
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	b.wg.Wait()
}

// SetFilter installs the plugin enable/scope gate.
func (b *Bus) SetFilter(fn func(Subscription, Event) bool) {
	b.mu.Lock()
	b.filter = fn
	b.mu.Unlock()
}

// Subscribe registers a handler. The caller must keep the returned function
// and call it when the subscription is removed.
func (b *Bus) Subscribe(sub Subscription) func() {
	b.mu.Lock()
	b.subs = append(b.subs, sub)
	id := len(b.subs) - 1
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if id >= 0 && id < len(b.subs) {
			b.subs[id].Handler = nil
		}
	}
}

// Publish filters and enqueues an event. It never blocks on a plugin.
func (b *Bus) Publish(ctx context.Context, evt Event) {
	b.mu.RLock()
	subs := make([]Subscription, len(b.subs))
	copy(subs, b.subs)
	filter := b.filter
	b.mu.RUnlock()

	for _, sub := range subs {
		if sub.Handler == nil || !sub.matches(evt) {
			continue
		}
		if !sub.System && filter != nil && !filter(sub, evt) {
			continue
		}
		d := delivery{sub: sub, evt: evt}
		select {
		case b.queue <- d:
		default:
			b.log.Warn().
				Str("plugin", sub.Plugin).
				Str("kind", string(evt.Kind)).
				Str("event_id", evt.ID).
				Msg("event queue full; dropping delivery")
		}
	}
}

func (b *Bus) deliver(parent context.Context, d delivery) {
	defer func() {
		if rec := recover(); rec != nil {
			b.log.Error().Interface("panic", rec).
				Str("plugin", d.sub.Plugin).
				Str("kind", string(d.evt.Kind)).
				Msg("event handler panicked")
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := d.sub.Handler(ctx, d.evt); err != nil {
		b.log.Warn().Err(err).
			Str("plugin", d.sub.Plugin).
			Str("kind", string(d.evt.Kind)).
			Str("event_id", d.evt.ID).
			Msg("event handler failed")
	}
}

func containsKind(list []Kind, value Kind) bool {
	for _, v := range list {
		if v == value || v == "*" {
			return true
		}
	}
	return false
}

func containsRoom(list []id.RoomID, value id.RoomID) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}

func containsUser(list []id.UserID, value id.UserID) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}

func intersectsRoom(a, b []id.RoomID) bool {
	for _, value := range a {
		if containsRoom(b, value) {
			return true
		}
	}
	return false
}
