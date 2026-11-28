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

	roomsMu sync.RWMutex
	rooms   map[id.RoomID]*RoomInfo
	members map[id.RoomID]map[id.UserID]MemberState
	spaces  map[id.RoomID][]id.RoomID
	roomIDs map[id.RoomID]string

	memberCh chan MemberUpdate

	usersMu  sync.Mutex
	userSeen map[string]string

	rejoinMu      sync.Mutex
	rejoinAt      map[id.RoomID]time.Time
	intentionalAt map[id.RoomID]time.Time

	walkMu  sync.Mutex
	walking map[id.RoomID]struct{}

	sink Sink

	outbox *Outbox
	joins  *JoinQueue

	version     string
	startedAt   time.Time
	lastSyncAt  atomic.Int64
	cryptoReady atomic.Bool
	authErr     atomic.Value

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed atomic.Bool
}

// New constructs the bot without connecting. Call Start to connect.
func New(cfg *config.Config, app core.App, mdb *pbutil.DB, log zerolog.Logger) (*Bot, error) {
	settings, err := pb.LoadSettings(app, cfg.Matrix)
	if err != nil {
		return nil, err
	}
	b := &Bot{
		cfg:           cfg,
		app:           app,
		log:           log.With().Str("component", "matrix").Logger(),
		mdb:           mdb,
		settings:      settings,
		rooms:         make(map[id.RoomID]*RoomInfo),
		members:       make(map[id.RoomID]map[id.UserID]MemberState),
		spaces:        make(map[id.RoomID][]id.RoomID),
		roomIDs:       make(map[id.RoomID]string),
		memberCh:      make(chan MemberUpdate, 4096),
		userSeen:      make(map[string]string),
		rejoinAt:      make(map[id.RoomID]time.Time),
		intentionalAt: make(map[id.RoomID]time.Time),
		walking:       make(map[id.RoomID]struct{}),
	}
	b.authErr.Store("")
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

// SetSink wires the command dispatcher.
func (b *Bot) SetSink(s Sink) { b.sink = s }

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
	s, err := pb.LoadSettings(b.app, b.cfg.Matrix)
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

	b.wg.Add(4)
	go func() {
		defer b.wg.Done()
		b.runSync(ctx)
	}()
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

	b.loadRoomCache(ctx)
	b.reconcileJoinedRooms(ctx)
	b.resumePendingJoins(ctx)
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
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.cli.SyncWithContext(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			continue
		}
		if errors.Is(err, mautrix.MUnknownToken) {
			b.authErr.Store(err.Error())
			b.log.Error().Err(err).Msg("access token rejected; attempting re-login if a password is configured")
			if b.cfg.Matrix.Password != "" {
				if lerr := b.loginWithPassword(ctx); lerr == nil {
					b.authErr.Store("")
					backoff = time.Second
					continue
				}
			}
			b.Alert(ctx, "Matrix access token was rejected. Update MATRIX_ACCESS_TOKEN and restart the bot.")
			return
		}

		jitter := time.Duration(rand.Int63n(int64(backoff / 2)))
		wait := backoff + jitter
		b.log.Warn().Err(err).Dur("retry_in", wait).Msg("sync failed")
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if backoff < 2*time.Minute {
			backoff *= 2
		}
	}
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
