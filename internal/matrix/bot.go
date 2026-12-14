// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrix implements the single Matrix client the butler runs as:
// login, E2EE, sync processing, state mirroring, invites, spaces and a
// durable outbox. It deliberately uses no appservice and no double puppeting.
package matrix

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/pbutil"
)

// Sink receives every room event that should be interpreted. The tools
// registry implements it; keeping it an interface avoids a package cycle.
type Sink interface {
	HandleMatrixEvent(ctx context.Context, evt *event.Event)
}

// MemberState is the cached membership of a single user in a room.
type MemberState struct {
	Membership  event.Membership
	DisplayName string
}

// Bot owns the Matrix connection and all state derived from it.
type Bot struct {
	cfg *config.Config
	app core.App
	log zerolog.Logger
	mdb *pbutil.DB

	cli    *mautrix.Client
	crypto *cryptohelper.CryptoHelper

	settingsMu sync.RWMutex
	settings   pb.Settings

	roomsMu        sync.RWMutex
	rooms          map[id.RoomID]*RoomInfo
	members        map[id.RoomID]map[id.UserID]MemberState
	spaces         map[id.RoomID][]id.RoomID
	roomIDs        map[id.RoomID]string
	counted        map[id.RoomID]struct{}
	lastCountWrite map[id.RoomID]time.Time

	memberCh chan MemberUpdate

	usersMu  sync.Mutex
	userSeen map[string]string

	rejoinMu      sync.Mutex
	rejoinAt      map[id.RoomID]time.Time
	intentionalAt map[id.RoomID]time.Time

	walkMu        sync.Mutex
	walking       map[id.RoomID]struct{}
	onRoomUpgrade func()

	sink Sink
	bus  *events.Bus

	inviteClaimer func(id.RoomID, string, event.JoinRule, id.UserID) (string, bool)

	outbox *Outbox
	joins  *JoinQueue

	version     string
	startedAt   time.Time
	lastSyncAt  atomic.Int64
	cryptoReady atomic.Bool
	authErr     atomic.Value
	syncErr     atomic.Value

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed atomic.Bool
}

// New constructs the bot without connecting. Call Start to connect.
func New(cfg *config.Config, app core.App, mdb *pbutil.DB, log zerolog.Logger) (*Bot, error) {
	settings, err := pb.LoadSettings(app, cfg)
	if err != nil {
		return nil, err
	}
	b := &Bot{
		cfg:            cfg,
		app:            app,
		log:            log.With().Str("component", "matrix").Logger(),
		mdb:            mdb,
		settings:       settings,
		rooms:          make(map[id.RoomID]*RoomInfo),
		members:        make(map[id.RoomID]map[id.UserID]MemberState),
		spaces:         make(map[id.RoomID][]id.RoomID),
		roomIDs:        make(map[id.RoomID]string),
		counted:        make(map[id.RoomID]struct{}),
		lastCountWrite: make(map[id.RoomID]time.Time),
		memberCh:       make(chan MemberUpdate, 4096),
		userSeen:       make(map[string]string),
		rejoinAt:       make(map[id.RoomID]time.Time),
		intentionalAt:  make(map[id.RoomID]time.Time),
		walking:        make(map[id.RoomID]struct{}),
	}
	b.authErr.Store("")
	b.syncErr.Store("")
	b.outbox = NewOutbox(b)
	b.joins = NewJoinQueue(b)
	return b, nil
}

// SetVersion records the build version for !status.
func (b *Bot) SetVersion(v string) { b.version = v }

// Version returns the build version.
func (b *Bot) Version() string { return b.version }

// ApplyProfile pushes the configured profile to the homeserver.
func (b *Bot) ApplyProfile(ctx context.Context) error { return b.applyProfile(ctx) }

// SetRoomUpgradeHook runs after a room-upgrade reference migration, e.g. to
// invalidate the permission resolver cache.
func (b *Bot) SetRoomUpgradeHook(fn func()) { b.onRoomUpgrade = fn }

// SetSink wires the command dispatcher.
func (b *Bot) SetSink(s Sink) { b.sink = s }

// SetEventBus wires the internal plugin event bus.
func (b *Bot) SetEventBus(bus *events.Bus) { b.bus = bus }

// SetInviteClaimer wires plugin/core invite ownership. An invite that is not
// claimed falls back to manual approval and is never auto-joined.
func (b *Bot) SetInviteClaimer(fn func(id.RoomID, string, event.JoinRule, id.UserID) (string, bool)) {
	b.inviteClaimer = fn
}

// Publish sends an internal event if a bus is configured.
func (b *Bot) Publish(ctx context.Context, evt events.Event) {
	if b.bus != nil {
		b.bus.Publish(ctx, evt)
	}
}

// Client exposes the underlying client for tools that need raw API access.
func (b *Bot) Client() *mautrix.Client { return b.cli }

// Crypto exposes the crypto helper (nil when E2EE is disabled).
func (b *Bot) Crypto() *cryptohelper.CryptoHelper { return b.crypto }

// App exposes PocketBase for tools.
func (b *Bot) App() core.App { return b.app }

// Config returns the immutable runtime configuration.
func (b *Bot) Config() *config.Config { return b.cfg }

// Log returns the component logger.
func (b *Bot) Log() zerolog.Logger { return b.log }

// Settings returns a copy of the current settings.
func (b *Bot) Settings() pb.Settings {
	b.settingsMu.RLock()
	defer b.settingsMu.RUnlock()
	return b.settings
}

// ReloadSettings refreshes settings from PocketBase.
func (b *Bot) ReloadSettings() error {
	s, err := pb.LoadSettings(b.app, b.cfg)
	if err != nil {
		return err
	}
	b.settingsMu.Lock()
	b.settings = s
	b.settingsMu.Unlock()
	return nil
}

// UserID returns the bot's MXID.
func (b *Bot) UserID() id.UserID {
	if b.cli == nil {
		return ""
	}
	return b.cli.UserID
}

// DeviceID returns the bot's device ID.
func (b *Bot) DeviceID() id.DeviceID {
	if b.cli == nil {
		return ""
	}
	return b.cli.DeviceID
}

// StartedAt reports when Start succeeded.
func (b *Bot) StartedAt() time.Time { return b.startedAt }

// LastSync reports the last successful sync timestamp.
func (b *Bot) LastSync() time.Time {
	ms := b.lastSyncAt.Load()
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// CryptoReady reports whether the Olm machine initialised.
func (b *Bot) CryptoReady() bool { return b.cryptoReady.Load() }

// AuthError returns a fatal authentication error, if any.
func (b *Bot) AuthError() string {
	v, _ := b.authErr.Load().(string)
	return v
}

// RoomCount returns the number of mirrored rooms.
func (b *Bot) RoomCount() int {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	return len(b.rooms)
}

// Start connects to the homeserver and starts all background workers.
func (b *Bot) Start(parent context.Context) error {
	if b.closed.Load() {
		return errors.New("bot has already been stopped")
	}
	ctx, cancel := context.WithCancel(parent)

	cli, err := mautrix.NewClient(b.cfg.Matrix.HomeserverURL, id.UserID(b.cfg.Matrix.UserID), b.cfg.Matrix.AccessToken)
	if err != nil {
		cancel()
		return fmt.Errorf("create matrix client: %w", err)
	}
	cli.Log = b.log
	cli.DeviceID = id.DeviceID(b.cfg.Matrix.DeviceID)
	if b.cfg.Matrix.SyncTimeout > 0 {
		cli.Client.Timeout = b.cfg.Matrix.SyncTimeout
	}
	b.cli = cli

	syncer, ok := cli.Syncer.(*mautrix.DefaultSyncer)
	if !ok {
		cancel()
		return errors.New("unexpected default syncer type")
	}
	syncer.FilterJSON = &mautrix.Filter{
		Room: &mautrix.RoomFilter{
			Timeline: &mautrix.FilterPart{Limit: 50},
			State:    &mautrix.FilterPart{LazyLoadMembers: false},
		},
	}

	if err := b.authenticate(ctx); err != nil {
		cancel()
		return err
	}

	if err := b.initCrypto(ctx); err != nil {
		cancel()
		return err
	}

	// Invite room state arrives as separate state events; move it onto the
	// invite event so the policy can see the create/join-rules/name events.
	syncer.OnSync(cli.MoveInviteState)
	syncer.OnEvent(b.handleEvent)
	syncer.OnSync(func(ctx context.Context, resp *mautrix.RespSync, since string) bool {
		b.lastSyncAt.Store(time.Now().UnixMilli())
		return true
	})

	if err := b.applyProfile(ctx); err != nil {
		b.log.Warn().Err(err).Msg("failed to apply profile at startup")
	}

	b.ctx = ctx
	b.cancel = cancel
	b.startedAt = time.Now()

	// Hydrate and reconcile before /sync starts so a batch can never race the
	// cache rebuild or the stale-room scan.
	b.loadRoomCache(ctx)
	b.reconcileJoinedRooms(ctx)

	b.wg.Add(3)
	go func() {
		defer b.wg.Done()
		b.outbox.Run(ctx)
	}()
	go func() {
		defer b.wg.Done()
		b.joins.Run(ctx)
	}()
	go func() {
		defer b.wg.Done()
		b.flushMembers(ctx)
	}()
	b.resumePendingJoins(ctx)

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.runSync(ctx)
	}()
	b.log.Info().
		Str("user_id", string(cli.UserID)).
		Str("device_id", string(cli.DeviceID)).
		Bool("e2ee", b.crypto != nil).
		Msg("matrix client started")
	return nil
}

// Stop shuts the bot down gracefully: presence offline first so the homeserver
// does not show the bot as online while it is gone.
func (b *Bot) Stop() {
	if !b.closed.CompareAndSwap(false, true) {
		return
	}
	if b.cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.cli.SetPresence(ctx, mautrix.ReqPresence{Presence: event.PresenceOffline, StatusMsg: "offline"})
		cancel()
	}
	if b.cancel != nil {
		b.cancel()
	}
	b.wg.Wait()
	if b.crypto != nil {
		if err := b.crypto.Close(); err != nil {
			b.log.Warn().Err(err).Msg("closing crypto helper")
		}
	}
	b.log.Info().Msg("matrix client stopped")
}

func (b *Bot) authenticate(ctx context.Context) error {
	if b.cli.AccessToken == "" {
		if b.cfg.Matrix.Password == "" {
			return errors.New("no access token and no password configured")
		}
		if err := b.loginWithPassword(ctx); err != nil {
			return err
		}
	}

	who, err := b.cli.Whoami(ctx)
	if err != nil {
		return fmt.Errorf("whoami failed (check MATRIX_ACCESS_TOKEN): %w", err)
	}
	if who.UserID != b.cli.UserID {
		return fmt.Errorf("token belongs to %s but MATRIX_USER_ID is %s", who.UserID, b.cli.UserID)
	}
	if who.DeviceID == "" {
		if b.cfg.Matrix.E2EE {
			return errors.New("homeserver returned an empty device ID; a dedicated device is required for E2EE")
		}
	} else if b.cli.DeviceID != "" && who.DeviceID != b.cli.DeviceID {
		return fmt.Errorf("token device ID %q does not match MATRIX_DEVICE_ID %q; using the wrong device corrupts E2EE", who.DeviceID, b.cli.DeviceID)
	} else {
		b.cli.DeviceID = who.DeviceID
	}
	return nil
}

func (b *Bot) loginWithPassword(ctx context.Context) error {
	req := &mautrix.ReqLogin{
		Type: mautrix.AuthTypePassword,
		Identifier: mautrix.UserIdentifier{
			Type: mautrix.IdentifierTypeUser,
			User: b.cfg.Matrix.UserID,
		},
		Password:                 b.cfg.Matrix.Password,
		DeviceID:                 id.DeviceID(b.cfg.Matrix.DeviceID),
		InitialDeviceDisplayName: b.cfg.Matrix.DeviceName,
		StoreCredentials:         true,
	}
	resp, err := b.cli.Login(ctx, req)
	if err != nil {
		return fmt.Errorf("matrix login failed: %w", err)
	}
	b.cli.AccessToken = resp.AccessToken
	b.cli.DeviceID = resp.DeviceID
	return nil
}

func (b *Bot) runSync(ctx context.Context) {
	// This is a deliberate replacement for mautrix's SyncWithContext, which
	// saves the next_batch token *before* dispatching events. Saving after a
	// successful pass makes the inbox ledger at-least-once: a crash replays the
	// batch and event_id de-duplication prevents double execution.
	filterID, err := b.cli.Store.LoadFilterID(ctx, b.cli.UserID)
	if err != nil {
		b.log.Error().Err(err).Msg("cannot load sync filter")
		return
	}
	if filterID == "" {
		resFilter, ferr := b.cli.CreateFilter(ctx, b.cli.Syncer.GetFilterJSON(b.cli.UserID))
		if ferr != nil {
			b.log.Error().Err(ferr).Msg("cannot create sync filter")
			return
		}
		filterID = resFilter.FilterID
		if serr := b.cli.Store.SaveFilterID(ctx, b.cli.UserID, filterID); serr != nil {
			b.log.Error().Err(serr).Msg("cannot persist sync filter")
			return
		}
	}

	since, err := b.cli.Store.LoadNextBatch(ctx, b.cli.UserID)
	if err != nil {
		b.log.Error().Err(err).Msg("cannot load sync token")
		return
	}

	backoff := time.Second
	failures := 0
	for {
		if ctx.Err() != nil {
			return
		}
		timeout := 30000
		if since == "" || failures > 0 {
			timeout = 0
		}
		resp, err := b.cli.SyncRequest(ctx, timeout, since, filterID, false, b.cli.SyncPresence)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			if errors.Is(err, mautrix.MUnknownToken) {
				b.authErr.Store(err.Error())
				b.log.Error().Err(err).Msg("token rejected; trying password re-login if configured")
				if b.cfg.Matrix.Password != "" {
					if lerr := b.loginWithPassword(ctx); lerr == nil {
						b.authErr.Store("")
						b.syncErr.Store("")
						failures = 0
						continue
					}
				}
				b.Alert(ctx, "Matrix access token was rejected. Update MATRIX_ACCESS_TOKEN and restart the bot.")
				return
			}
			wait, fatal := b.failedSyncWait(resp, err)
			if fatal != nil {
				b.log.Error().Err(fatal).Msg("fatal sync error")
				return
			}
			if wait <= 0 {
				wait = backoff
			}
			jitter := time.Duration(rand.Int63n(int64(wait/2 + 1)))
			b.log.Warn().Err(err).Dur("retry_in", wait+jitter).Msg("sync failed")
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait + jitter):
			}
			if backoff < 2*time.Minute {
				backoff *= 2
			}
			continue
		}
		failures = 0
		backoff = time.Second

		processed := false
		for attempt := 0; attempt < 3; attempt++ {
			perr := b.cli.Syncer.ProcessResponse(ctx, resp, since)
			if perr == nil {
				perr = b.takeSyncErr()
			}
			if perr != nil {
				b.log.Error().Err(perr).Int("attempt", attempt+1).Msg("sync processing failed; retrying batch")
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Duration(attempt+1) * 2 * time.Second):
				}
				continue
			}
			processed = true
			break
		}
		if !processed {
			b.Alert(ctx, "A sync batch could not be processed after retries and was skipped. Check the logs.")
		}

		if err := b.cli.Store.SaveNextBatch(ctx, b.cli.UserID, resp.NextBatch); err != nil {
			b.log.Error().Err(err).Msg("cannot persist sync token; will retry the same batch")
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		since = resp.NextBatch
		b.lastSyncAt.Store(time.Now().UnixMilli())
	}
}

func (b *Bot) takeSyncErr() error {
	msg, _ := b.syncErr.Load().(string)
	if msg == "" {
		return nil
	}
	b.syncErr.Store("")
	return errors.New(msg)
}

// failedSyncWait mirrors mautrix's backoff hook and lets it veto retries.
func (b *Bot) failedSyncWait(resp *mautrix.RespSync, err error) (time.Duration, error) {
	if b.cli.Syncer == nil {
		return time.Second, nil
	}
	wait, ferr := b.cli.Syncer.OnFailedSync(resp, err)
	if ferr != nil {
		return 0, ferr
	}
	return wait, nil
}

// Alert sends an operational warning to the admin room when one is configured.
func (b *Bot) Alert(ctx context.Context, text string) {
	roomID := b.Settings().AdminRoomID
	if roomID == "" {
		b.log.Warn().Str("alert", text).Msg("no admin room configured")
		return
	}
	if _, err := b.SendText(ctx, id.RoomID(roomID), text, SendOptions{Origin: "alert", Notice: true}); err != nil {
		b.log.Warn().Err(err).Msg("failed to deliver admin alert")
	}
}

// OutboxPending reports the number of queued or retrying messages.
func (b *Bot) OutboxPending() int64 { return b.outbox.PendingCount() }
