// SPDX-License-Identifier: GPL-3.0-or-later

// Package voicerooms implements Space-scoped temporary MatrixRTC voice rooms.
// Space owners configure destination Spaces and request channels; members
// request temporary rooms owned by them, with optional bot-managed invitations.
// Rooms are cleaned up one minute after their last call participant leaves or
// when closed explicitly. All Matrix operations go through framework APIs.
package voicerooms

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key = "voice-rooms"

	invitesQueue = "invites"

	defaultPrefix  = "voice-"
	emptyGrace     = time.Minute
	maxPrefixRunes = 32
	maxNameRunes   = 100

	maxActiveRoomsTotal    = 200
	maxActiveRoomsPerSpace = 100
	maxJobAttempts         = 5
)

type Feature struct {
	host       *framework.Host
	log        zerolog.Logger
	maxInvites int
	wake       chan struct{}
	now        func() time.Time

	// Operation-specific bounded token buckets. They are created by the
	// framework and protect Matrix invitations, cleanup actions and command
	// replies from bursts.
	createUserLimit   *framework.RateLimiter
	createSpaceLimit  *framework.RateLimiter
	createGlobalLimit *framework.RateLimiter
	inviteGlobalLimit *framework.RateLimiter
	inviteActorLimit  *framework.RateLimiter
	moveLimit         *framework.RateLimiter
	kickLimit         *framework.RateLimiter
	replyLimit        *framework.RateLimiter

	mu        sync.Mutex
	recordMu  sync.Mutex
	records   map[string]RoomRecord
	creating  map[id.UserID]bool
	closing   map[id.RoomID]bool
	refreshed map[id.RoomID]bool
	scanned   bool

	configMu sync.Mutex
}

func New(maxInvites int) *Feature {
	if maxInvites < 0 {
		maxInvites = 0
	}
	return &Feature{
		maxInvites:        maxInvites,
		now:               time.Now,
		records:           make(map[string]RoomRecord),
		creating:          make(map[id.UserID]bool),
		closing:           make(map[id.RoomID]bool),
		refreshed:         make(map[id.RoomID]bool),
		createUserLimit:   framework.NewRateLimiter(1, 1.0/60.0, 4096),
		createSpaceLimit:  framework.NewRateLimiter(10, 10.0/60.0, 1024),
		createGlobalLimit: framework.NewRateLimiter(20, 0.5, 1),
		inviteGlobalLimit: framework.NewRateLimiter(5, 1.0, 1),
		inviteActorLimit:  framework.NewRateLimiter(3, 0.2, 4096),
		moveLimit:         framework.NewRateLimiter(3, 0.2, 4096),
		kickLimit:         framework.NewRateLimiter(5, 1.0, 1),
		replyLimit:        framework.NewRateLimiter(20, 2.0, 4096),
	}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:            Key,
		Name:           "Temporary voice rooms",
		Description:    "Let Space members request temporary voice rooms owned by them, with optional bot-managed invitations, destination Space placement and automatic cleanup after calls end.",
		Role:           framework.Owner,
		Chat:           true,
		RequiresEnable: true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	if host == nil {
		return nil
	}
	f.host = host
	f.log = host.Log()
	f.wake = make(chan struct{}, 1)
	if err := host.ChatContext(f.chatContext); err != nil {
		return err
	}
	host.Subscribe(framework.Subscription{
		Name:    Key,
		Kinds:   framework.PresentationKinds(),
		Handler: func(context.Context, framework.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	for _, group := range []framework.CommandGroupSpec{
		{Path: []string{"space", "voice"}, Summary: "Configure temporary voice rooms", Order: 60},
		{Path: []string{"voice"}, Summary: "Use temporary voice rooms", Order: 20},
		{Path: []string{"voice", "room"}, Summary: "Create and manage your temporary voice room", Order: 10},
	} {
		if err := host.CommandGroup(group); err != nil {
			return err
		}
	}
	for _, spec := range f.commands() {
		if err := host.Command(spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) run(ctx context.Context) {
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: 10 * time.Second,
		Initial:  time.Second,
		Debounce: 500 * time.Millisecond,
	}, func(cycleCtx context.Context) {
		if !f.host.Ready() {
			// Force a fresh state and MatrixRTC presence bootstrap for every
			// record after a reconnect before timers can expire rooms again.
			f.mu.Lock()
			f.refreshed = make(map[id.RoomID]bool)
			f.mu.Unlock()
			return
		}
		f.reconcile(cycleCtx)
		f.processInvites(cycleCtx)
	})
}

func (f *Feature) allowReply(actor id.UserID) bool {
	return f.replyLimit.Allow(string(actor))
}
