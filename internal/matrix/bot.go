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

	"github.com/plauderparty/butler/internal/avatar"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrixauth"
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

	auth     *matrixauth.Manager
	clientMu sync.RWMutex
	cli      *mautrix.Client
	crypto   *cryptohelper.CryptoHelper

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

	avatar       *avatar.Reconciler
	avatarWake   chan struct{}
	avatarNotice *avatarNotifier

	version     string
	startedAt   time.Time
	lastSyncAt  atomic.Int64
	cryptoReady atomic.Bool
	connErr     atomic.Value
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
	logger := log.With().Str("component", "matrix").Logger()
	api, err := matrixauth.NewAPI(cfg.Matrix.HomeserverURL, 0)
	if err != nil {
		return nil, fmt.Errorf("matrix auth API: %w", err)
	}
	store, err := matrixauth.NewPocketBaseStore(app, cfg.Matrix.PickleKey)
	if err != nil {
		return nil, fmt.Errorf("matrix credential store: %w", err)
	}
	auth := matrixauth.NewManager(store, api, matrixauth.Identity{
		Homeserver: cfg.Matrix.HomeserverURL,
		UserID:     cfg.Matrix.UserID,
		DeviceID:   cfg.Matrix.DeviceID,
	}, logger)

	b := &Bot{
		cfg:            cfg,
		auth:           auth,
		app:            app,
		log:            logger,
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
		avatarWake:     make(chan struct{}, 1),
		avatarNotice:   &avatarNotifier{log: logger},
	}
	b.syncErr.Store("")
	b.outbox = NewOutbox(b)
	b.joins = NewJoinQueue(b)
	b.avatar = b.newAvatarReconciler()
	return b, nil
}

// SetVersion records the build version for !status.
func (b *Bot) SetVersion(v string) { b.version = v }

// Version returns the build version.
func (b *Bot) Version() string { return b.version }

// ApplyProfile pushes the configured profile and reconciles the managed avatar
// immediately. The background sync loop remains the authority between calls.
func (b *Bot) ApplyProfile(ctx context.Context) error {
	if err := b.applyProfile(ctx); err != nil {
		return err
	}
	if b.cfg.Matrix.ProfileSyncMode == config.ProfileSyncOff {
		return nil
	}
	result, err := b.syncAvatar(ctx)
	b.avatarNotice.report(result, err)
	if err != nil {
		return err
	}
	if result.Warning != "" {
		return errors.New(result.Warning)
	}
	return nil
}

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
func (b *Bot) Client() *mautrix.Client {
	b.clientMu.RLock()
	defer b.clientMu.RUnlock()
	return b.cli
}

// Auth exposes session status and refresh management to diagnostics.
func (b *Bot) Auth() *matrixauth.Manager { return b.auth }

func (b *Bot) setClient(cli *mautrix.Client) {
	b.clientMu.Lock()
	b.cli = cli
	b.clientMu.Unlock()
}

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
	cli := b.Client()
	if cli == nil {
		return ""
	}
	return cli.UserID
}

// DeviceID returns the bot's device ID.
func (b *Bot) DeviceID() id.DeviceID {
	cli := b.Client()
	if cli == nil {
		return ""
	}
	return cli.DeviceID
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

// AuthError derives the current authentication/connection problem from the
// session manager and the last connection attempt. There is no second copy of
// auth state in the bot.
func (b *Bot) AuthError() string {
	st := b.auth.Status()
	switch st.State {
	case matrixauth.StateSignedOut:
		return "Matrix sign-in required: run `make login`"
	case matrixauth.StateReauthRequired, matrixauth.StateError:
		if st.LastError != "" {
			return st.LastError
		}
	}
	if v, _ := b.connErr.Load().(string); v != "" {
		return v
	}
	return st.LastError
}

// RoomCount returns the number of mirrored rooms.
func (b *Bot) RoomCount() int {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	return len(b.rooms)
}

// Start starts the session supervisor. The HTTP service can run while no
// Matrix session exists yet; a saved or newly written login is adopted without
// restarting the process.
func (b *Bot) Start(parent context.Context) error {
	if b.closed.Load() {
		return errors.New("bot has already been stopped")
	}
	ctx, cancel := context.WithCancel(parent)
	b.ctx = ctx
	b.cancel = cancel
	b.startedAt = time.Now()

	b.wg.Add(2)
	go func() {
		defer b.wg.Done()
		b.auth.Run(ctx)
	}()
	go func() {
		defer b.wg.Done()
		b.connectionLoop(ctx)
	}()
	if b.cfg.Matrix.ProfileSyncMode == config.ProfileSyncEnv {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.runAvatarSync(ctx)
		}()
	}
	return nil
}

func (b *Bot) connectionLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if b.Client() != nil {
			return
		}
		changed := b.auth.Changed()
		if _, err := b.auth.Reload(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			if matrixauth.AuthRequired(err) || errors.Is(err, matrixauth.ErrIdentityMismatch) {
				if !b.waitForSession(ctx) {
					return
				}
				continue
			}
		}
		if !b.auth.SignedIn() {
			if !b.waitForSession(ctx) {
				return
			}
			backoff = time.Second
			continue
		}

		b.connErr.Store("")
		err := b.connect(ctx)
		if err == nil {
			b.connErr.Store("")
			return
		}
		if ctx.Err() != nil {
			return
		}
		b.log.Warn().Err(err).Msg("matrix connection failed")
		if matrixauth.AuthRequired(err) || errors.Is(err, matrixauth.ErrIdentityMismatch) {
			if !b.waitForSession(ctx) {
				return
			}
			backoff = time.Second
			continue
		}
		b.connErr.Store(err.Error())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-changed:
			timer.Stop()
			_, _ = b.auth.Reload(ctx)
		case <-timer.C:
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

// waitForSession waits until the session manager can serve credentials again.
// It reloads before and after sleeping so a login written just before the
// change notification is not missed.
func (b *Bot) waitForSession(ctx context.Context) bool {
	changed := b.auth.Changed()
	if _, err := b.auth.Reload(ctx); err == nil && b.auth.SignedIn() {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-changed:
	}
	if ctx.Err() != nil {
		return false
	}
	_, err := b.auth.Reload(ctx)
	return err == nil && b.auth.SignedIn()
}

func (b *Bot) connect(ctx context.Context) error {
	token, err := b.auth.AccessToken(ctx)
	if err != nil {
		return err
	}
	cli, err := mautrix.NewClient(b.cfg.Matrix.HomeserverURL, id.UserID(b.cfg.Matrix.UserID), token)
	if err != nil {
		return fmt.Errorf("create matrix client: %w", err)
	}
	cli.Client = matrixauth.NewHTTPClient(cli.Client, b.auth)
	cli.Log = b.log
	cli.DeviceID = id.DeviceID(b.cfg.Matrix.DeviceID)
	if b.cfg.Matrix.SyncTimeout > 0 {
		cli.Client.Timeout = b.cfg.Matrix.SyncTimeout
	}
	if err := b.authenticate(ctx, cli); err != nil {
		return err
	}
	if err := b.initCrypto(ctx, cli); err != nil {
		return err
	}

	syncer, ok := cli.Syncer.(*mautrix.DefaultSyncer)
	if !ok {
		return errors.New("unexpected default syncer type")
	}
	syncer.FilterJSON = &mautrix.Filter{
		Room: &mautrix.RoomFilter{
			Timeline: &mautrix.FilterPart{Limit: 50},
			State:    &mautrix.FilterPart{LazyLoadMembers: false},
		},
	}
	// Invite room state arrives as separate state events; move it onto the
	// invite event so the policy can see the create/join-rules/name events.
	syncer.OnSync(cli.MoveInviteState)
	syncer.OnEvent(b.handleEvent)
	syncer.OnSync(func(ctx context.Context, resp *mautrix.RespSync, since string) bool {
		b.lastSyncAt.Store(time.Now().UnixMilli())
		return true
	})

	b.setClient(cli)
	if err := b.applyProfile(ctx); err != nil {
		b.log.Warn().Err(err).Msg("failed to apply profile at startup")
	}
	switch b.cfg.Matrix.ProfileSyncMode {
	case config.ProfileSyncEnv:
		b.wakeAvatar()
	case config.ProfileSyncOnce:
		result, err := b.syncAvatar(ctx)
		b.avatarNotice.report(result, err)
	}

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
		b.runSync(ctx, cli)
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
	if cli := b.Client(); cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = cli.SetPresence(ctx, mautrix.ReqPresence{Presence: event.PresenceOffline, StatusMsg: "offline"})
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

func (b *Bot) authenticate(ctx context.Context, cli *mautrix.Client) error {
	who, err := cli.Whoami(ctx)
	if err != nil {
		return fmt.Errorf("whoami failed: %w", err)
	}
	if who.UserID != cli.UserID {
		return fmt.Errorf("token belongs to %s but MATRIX_USER_ID is %s", who.UserID, cli.UserID)
	}
	if who.DeviceID == "" {
		return errors.New("homeserver returned an empty device ID; a dedicated device is required for E2EE")
	}
	if cli.DeviceID != "" && who.DeviceID != cli.DeviceID {
		return fmt.Errorf("token device ID %q does not match MATRIX_DEVICE_ID %q; using the wrong device corrupts E2EE", who.DeviceID, cli.DeviceID)
	}
	cli.DeviceID = who.DeviceID
	return nil
}

func (b *Bot) runSync(ctx context.Context, cli *mautrix.Client) {
	// This is a deliberate replacement for mautrix's SyncWithContext, which
	// saves the next_batch token *before* dispatching events. Saving after a
	// successful pass makes the inbox ledger at-least-once: a crash replays the
	// batch and event_id de-duplication prevents double execution.
	var (
		filterID string
		err      error
	)
	for {
		filterID, err = cli.Store.LoadFilterID(ctx, cli.UserID)
		if err == nil && filterID == "" {
			var resFilter *mautrix.RespCreateFilter
			resFilter, err = cli.CreateFilter(ctx, cli.Syncer.GetFilterJSON(cli.UserID))
			if err == nil {
				filterID = resFilter.FilterID
				err = cli.Store.SaveFilterID(ctx, cli.UserID, filterID)
			}
		}
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		b.log.Warn().Err(err).Msg("cannot prepare sync filter; retrying")
		if matrixauth.AuthRequired(err) {
			if !b.waitForSession(ctx) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}

	since, err := cli.Store.LoadNextBatch(ctx, cli.UserID)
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
		resp, err := cli.SyncRequest(ctx, timeout, since, filterID, false, cli.SyncPresence)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			if matrixauth.AuthRequired(err) {
				b.log.Error().Err(err).Msg("Matrix sign-in is required; waiting for a new login")
				if !b.waitForSession(ctx) {
					return
				}
				b.syncErr.Store("")
				failures = 0
				backoff = time.Second
				continue
			}
			wait, fatal := b.failedSyncWait(cli, resp, err)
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
			perr := cli.Syncer.ProcessResponse(ctx, resp, since)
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

		if err := cli.Store.SaveNextBatch(ctx, cli.UserID, resp.NextBatch); err != nil {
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
func (b *Bot) failedSyncWait(cli *mautrix.Client, resp *mautrix.RespSync, err error) (time.Duration, error) {
	if cli.Syncer == nil {
		return time.Second, nil
	}
	wait, ferr := cli.Syncer.OnFailedSync(resp, err)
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
