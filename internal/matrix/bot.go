// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrix implements the single Matrix appservice bot the butler runs
// as: E2EE, sync processing, state mirroring, invites, spaces and a durable
// outbox. It uses mautrix's appservice authentication without a puppet bridge.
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

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/avatar"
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

	service           *appservice.Service
	clientMu          sync.RWMutex
	cli               *mautrix.Client
	crypto            *cryptohelper.CryptoHelper
	processor         *appserviceProcessor
	workers           sync.Once
	authMu            sync.Mutex
	transactionsReady atomic.Bool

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
	inviteGuard   *InviteGuard
	enrollment    *SpaceEnrollment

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
	svc, err := appservice.NewService(appservice.Config{
		RegistrationPath: cfg.Matrix.AppserviceRegistration,
		HomeserverURL:    cfg.Matrix.HomeserverURL,
		ServerName:       cfg.Matrix.ServerName,
		SocketMode:       cfg.Matrix.AppserviceSocketMode,
		Transactions:     cfg.Matrix.UsesTransactions(),
		E2EE:             cfg.Matrix.E2EE,
	}, mdb.Database(), logger)
	if err != nil {
		return nil, fmt.Errorf("matrix appservice: %w", err)
	}

	b := &Bot{
		cfg:            cfg,
		service:        svc,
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
	b.processor = newAppserviceProcessor(b)
	if cfg.Matrix.UsesTransactions() {
		b.service.SetTransactionHandler(b.processTransaction)
	}
	b.outbox = NewOutbox(b)
	b.joins = NewJoinQueue(b)
	b.inviteGuard = newInviteGuard()
	b.enrollment = newSpaceEnrollment(b)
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

// Appservice exposes the appservice service for diagnostics and tests.
func (b *Bot) Appservice() *appservice.Service { return b.service }

// AppserviceStatus returns a safe snapshot of appservice listener and
// connection state.
func (b *Bot) AppserviceStatus() appservice.Status { return b.service.Status() }

// Connected reports whether the appservice Matrix client is connected.
func (b *Bot) Connected() bool { return b.service.Status().Connected }

// UsesTransactions reports whether live events come from appservice
// transactions instead of the long-polling /sync loop.
func (b *Bot) UsesTransactions() bool { return b.cfg.Matrix.UsesTransactions() }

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

// UserID returns the bot's MXID, even before the client connects.
func (b *Bot) UserID() id.UserID {
	if cli := b.Client(); cli != nil && cli.UserID != "" {
		return cli.UserID
	}
	if b.service != nil {
		return b.service.BotUserID()
	}
	return ""
}

// DeviceID returns the bot's device ID.
func (b *Bot) DeviceID() id.DeviceID {
	if cli := b.Client(); cli != nil && cli.DeviceID != "" {
		return cli.DeviceID
	}
	return id.DeviceID(b.cfg.Matrix.DeviceID)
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

// AuthError derives the current appservice/connection problem from the
// listener status and the last connection attempt.
func (b *Bot) AuthError() string {
	if v, _ := b.connErr.Load().(string); v != "" {
		return v
	}
	if st := b.service.Status(); st.LastError != "" {
		return st.LastError
	}
	return ""
}

// RoomCount returns the number of mirrored rooms.
func (b *Bot) RoomCount() int {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	return len(b.rooms)
}

// Start starts the appservice listener and the connection supervisor. The
// bot identity is an appservice virtual user, so there is no interactive
// login to wait for.
func (b *Bot) Start(parent context.Context) error {
	if b.closed.Load() {
		return errors.New("bot has already been stopped")
	}
	ctx, cancel := context.WithCancel(parent)
	b.ctx = ctx
	b.cancel = cancel
	b.startedAt = time.Now()

	if err := b.service.Start(ctx); err != nil {
		cancel()
		return err
	}
	b.wg.Add(1)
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
			b.service.SetConnected(false)
			return
		}
		b.connErr.Store("")
		err := b.connect(ctx)
		b.transactionsReady.Store(false)
		b.service.SetConnected(false)
		b.setClient(nil)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("matrix sync stopped unexpectedly")
		}
		b.log.Warn().Err(err).Msg("matrix connection failed")
		b.connErr.Store(err.Error())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

func (b *Bot) connect(ctx context.Context) error {
	b.transactionsReady.Store(false)
	if err := b.service.EnsureBotRegistered(ctx); err != nil {
		return err
	}
	cli := b.service.NewClient(b.cfg.Matrix.SyncTimeout)
	cli.DeviceID = id.DeviceID(b.cfg.Matrix.DeviceID)
	if err := b.initCrypto(ctx, cli); err != nil {
		return err
	}
	if err := b.authenticate(ctx, cli); err != nil {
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
	syncer.OnEvent(cli.StateStoreSyncHandler)
	syncer.OnEvent(b.handleEvent)
	syncer.OnSync(func(ctx context.Context, resp *mautrix.RespSync, since string) bool {
		b.lastSyncAt.Store(time.Now().UnixMilli())
		return true
	})

	b.setClient(cli)
	b.service.SetConnected(true)
	b.connErr.Store("")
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

	b.workers.Do(func() {
		b.wg.Add(5)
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
		go func() {
			defer b.wg.Done()
			b.runInviteGuard(ctx)
		}()
		go func() {
			defer b.wg.Done()
			b.ensureEnrollment().Run(ctx)
		}()
		b.resumePendingJoins(ctx)
		b.recoverPendingInvites(ctx)
		b.WakeSpaceEnrollment()
	})
	b.log.Info().
		Str("user_id", string(cli.UserID)).
		Str("device_id", string(cli.DeviceID)).
		Bool("e2ee", b.crypto != nil).
		Str("event_mode", b.cfg.Matrix.AppserviceEventMode).
		Msg("matrix client started")
	if b.cfg.Matrix.UsesTransactions() {
		if err := b.catchUpSync(ctx, cli); err != nil {
			return err
		}
		b.transactionsReady.Store(true)
		<-ctx.Done()
		return ctx.Err()
	}
	return b.runSync(ctx, cli)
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
	// Stop accepting/processing transaction pushes before closing the shared
	// database handle that transaction handlers may still be using.
	if b.service != nil {
		b.service.Stop()
	}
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
		return fmt.Errorf("appservice token belongs to %s but configured bot is %s", who.UserID, cli.UserID)
	}
	if b.cfg.Matrix.E2EE {
		if who.DeviceID == "" {
			return errors.New("homeserver returned an empty device ID; a dedicated device is required for E2EE")
		}
		expected := id.DeviceID(b.cfg.Matrix.DeviceID)
		if who.DeviceID != expected {
			return fmt.Errorf("appservice device login returned device %q instead of configured MATRIX_DEVICE_ID %q; using the wrong device corrupts E2EE", who.DeviceID, expected)
		}
		cli.DeviceID = who.DeviceID
	}
	return nil
}

// recoverAuth re-establishes the bot's device-scoped appservice session when
// the homeserver rejects its token. It uses the static as_token and the same
// device ID, so E2EE state is preserved without operator action.
func (b *Bot) recoverAuth(ctx context.Context, cli *mautrix.Client) error {
	b.authMu.Lock()
	defer b.authMu.Unlock()
	if !b.cfg.Matrix.E2EE {
		return errors.New("appservice as_token was rejected; update the registration and restart")
	}
	if err := b.service.ReloginDevice(ctx, cli, id.DeviceID(b.cfg.Matrix.DeviceID), b.cfg.Matrix.DeviceName); err != nil {
		return err
	}
	return b.authenticate(ctx, cli)
}

func isAuthError(err error) bool {
	return errors.Is(err, mautrix.MUnknownToken) || errors.Is(err, mautrix.MMissingToken)
}

func (b *Bot) runSync(ctx context.Context, cli *mautrix.Client) error {
	// This is a deliberate replacement for mautrix's SyncWithContext, which
	// saves the next_batch token *before* dispatching events. Saving after a
	// successful pass makes the inbox ledger at-least-once: a crash replays the
	// batch and event_id de-duplication prevents double execution.
	filterID, err := b.prepareSyncFilter(ctx, cli)
	if err != nil {
		return err
	}

	since, err := cli.Store.LoadNextBatch(ctx, cli.UserID)
	if err != nil {
		b.log.Error().Err(err).Msg("cannot load sync token")
		return err
	}

	backoff := time.Second
	failures := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		timeout := 30000
		if since == "" || failures > 0 {
			timeout = 0
		}
		resp, err := cli.SyncRequest(ctx, timeout, since, filterID, false, cli.SyncPresence)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failures++
			if isAuthError(err) {
				b.log.Warn().Err(err).Msg("appservice authentication rejected; re-authenticating device")
				if rerr := b.recoverAuth(ctx, cli); rerr != nil {
					return fmt.Errorf("sync authentication: %w", rerr)
				}
				b.syncErr.Store("")
				failures = 0
				backoff = time.Second
				continue
			}
			wait, fatal := b.failedSyncWait(cli, resp, err)
			if fatal != nil {
				b.log.Error().Err(fatal).Msg("fatal sync error")
				return fatal
			}
			if wait <= 0 {
				wait = backoff
			}
			jitter := time.Duration(rand.Int63n(int64(wait/2 + 1)))
			b.log.Warn().Err(err).Dur("retry_in", wait+jitter).Msg("sync failed")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait + jitter):
			}
			if backoff < 2*time.Minute {
				backoff *= 2
			}
			continue
		}
		failures = 0
		backoff = time.Second

		if err := b.processSyncBatch(ctx, cli, resp, since); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.log.Error().Err(err).Msg("sync batch could not be processed after retries and was skipped")
			b.Alert(ctx, "A sync batch could not be processed after retries and was skipped. Check the logs.")
		}

		if err := cli.Store.SaveNextBatch(ctx, cli.UserID, resp.NextBatch); err != nil {
			b.log.Error().Err(err).Msg("cannot persist sync token; will retry the same batch")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			continue
		}
		since = resp.NextBatch
		b.lastSyncAt.Store(time.Now().UnixMilli())
	}
}

// processSyncBatch dispatches one /sync response with bounded retries.
func (b *Bot) processSyncBatch(ctx context.Context, cli *mautrix.Client, resp *mautrix.RespSync, since string) error {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		lastErr = cli.Syncer.ProcessResponse(ctx, resp, since)
		if lastErr == nil {
			lastErr = b.takeSyncErr()
		}
		if lastErr == nil {
			return nil
		}
		b.log.Error().Err(lastErr).Int("attempt", attempt).Msg("sync processing failed; retrying batch")
		if attempt == 3 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 2 * time.Second):
		}
	}
	return lastErr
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

func (b *Bot) ensureInviteGuard() *InviteGuard {
	if b.inviteGuard == nil {
		b.inviteGuard = newInviteGuard()
	}
	return b.inviteGuard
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
