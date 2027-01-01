// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrix is the appservice Matrix transport and current-state reader.
// It owns sync/transactions, E2EE, disposable room projections, joins and the
// durable outbox. Product policy lives in higher-level framework modules and
// features.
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
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
)

// Sink receives live message events that may be commands.
type Sink interface {
	HandleMatrixEvent(ctx context.Context, evt *event.Event)
}

type MemberState struct {
	Membership  event.Membership
	DisplayName string
}

type pendingDecryptEvent struct {
	evt    *event.Event
	queued time.Time
}

type Bot struct {
	cfg *config.Config
	app core.App
	log zerolog.Logger

	service           *appservice.Service
	clientMu          sync.RWMutex
	cli               *mautrix.Client
	cryptoMu          sync.RWMutex
	crypto            *cryptohelper.CryptoHelper
	processor         *appserviceProcessor
	stickyDecrypt     stickyDecryptCache
	workers           sync.Once
	transactionsReady atomic.Bool

	settingsMu sync.RWMutex
	settings   pb.Settings

	protectedUsers  []id.UserID
	directMu        sync.RWMutex
	directRooms     map[id.RoomID]bool
	directPeers     map[id.RoomID]id.UserID
	roomsMu         sync.RWMutex
	rooms           map[id.RoomID]*RoomInfo
	members         map[id.RoomID]map[id.UserID]MemberState
	membersComplete map[id.RoomID]bool
	metadataFresh   map[id.RoomID]bool
	roomGen         map[id.RoomID]uint64

	quarantineMu  sync.RWMutex
	quarantined   map[id.RoomID]string
	intentionalMu sync.Mutex
	intentional   map[id.RoomID]time.Time

	pendingDecryptMu sync.Mutex
	pendingDecrypt   map[id.EventID]pendingDecryptEvent

	sink            Sink
	messageObserver MessageObserver
	bus             *events.Bus
	outbox          *Outbox
	joins           *JoinQueue

	deliveryMu sync.RWMutex
	delivery   DeliveryGuard

	onConnectedMu sync.RWMutex
	onConnected   []func(context.Context) error
	onReadyMu     sync.RWMutex
	onReady       []func(context.Context) error

	startedAt   time.Time
	lastSyncAt  atomic.Int64
	cryptoReady atomic.Bool
	cacheReady  atomic.Bool
	connErr     atomic.Value
	syncErr     atomic.Value

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	closed atomic.Bool
}

func New(cfg *config.Config, app core.App, log zerolog.Logger) (*Bot, error) {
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
	}, logger)
	if err != nil {
		return nil, fmt.Errorf("matrix appservice: %w", err)
	}
	b := &Bot{
		cfg:             cfg,
		service:         svc,
		app:             app,
		log:             logger,
		settings:        settings,
		directRooms:     make(map[id.RoomID]bool),
		directPeers:     make(map[id.RoomID]id.UserID),
		rooms:           make(map[id.RoomID]*RoomInfo),
		members:         make(map[id.RoomID]map[id.UserID]MemberState),
		membersComplete: make(map[id.RoomID]bool),
		metadataFresh:   make(map[id.RoomID]bool),
		roomGen:         make(map[id.RoomID]uint64),
		quarantined:     make(map[id.RoomID]string),
		intentional:     make(map[id.RoomID]time.Time),
	}
	b.syncErr.Store("")
	b.protectedUsers = b.buildProtectedUsers()
	b.processor = newAppserviceProcessor(b)
	if cfg.Matrix.UsesTransactions() {
		b.service.SetTransactionHandler(b.processTransaction)
	}
	b.outbox = NewOutbox(b)
	b.joins = NewJoinQueue(b)
	return b, nil
}

func (b *Bot) SetSink(s Sink) { b.sink = s }

// MessageObserver receives a live message after its durable event claim and
// before command dispatch. It must be fast and treat the event as disposable
// observation: no durable copy may be written. Initial-sync history and
// redelivered events are never delivered here.
type MessageObserver func(context.Context, *event.Event)

// SetMessageObserver installs the framework observation hook. It must be
// called before the client starts.
func (b *Bot) SetMessageObserver(observer MessageObserver) { b.messageObserver = observer }

// OnConnected registers a framework service hook invoked after a successful
// Matrix connection and before the sync/transaction loop starts.
func (b *Bot) OnConnected(fn func(context.Context) error) {
	if fn == nil {
		return
	}
	b.onConnectedMu.Lock()
	b.onConnected = append(b.onConnected, fn)
	b.onConnectedMu.Unlock()
}

func (b *Bot) runConnectedHooks(ctx context.Context) {
	b.onConnectedMu.RLock()
	hooks := append([]func(context.Context) error(nil), b.onConnected...)
	b.onConnectedMu.RUnlock()
	for _, fn := range hooks {
		if err := fn(ctx); err != nil {
			b.log.Warn().Err(err).Msg("connected service hook failed")
		}
	}
}

// OnReady registers a hook invoked after the room and member caches have been
// loaded and reconciled for a connection. It runs before sync/transactions are
// served and again after every reconnect.
func (b *Bot) OnReady(fn func(context.Context) error) {
	if fn == nil {
		return
	}
	b.onReadyMu.Lock()
	b.onReady = append(b.onReady, fn)
	b.onReadyMu.Unlock()
}

func (b *Bot) runReadyHooks(ctx context.Context) {
	b.onReadyMu.RLock()
	hooks := append([]func(context.Context) error(nil), b.onReady...)
	b.onReadyMu.RUnlock()
	for _, fn := range hooks {
		if err := fn(ctx); err != nil {
			b.log.Warn().Err(err).Msg("ready service hook failed")
		}
	}
}
func (b *Bot) SetEventBus(bus *events.Bus) { b.bus = bus }

func (b *Bot) Client() *mautrix.Client {
	b.clientMu.RLock()
	defer b.clientMu.RUnlock()
	return b.cli
}

func (b *Bot) Appservice() *appservice.Service     { return b.service }
func (b *Bot) AppserviceStatus() appservice.Status { return b.service.Status() }
func (b *Bot) Connected() bool                     { return b.service.Status().Connected }
func (b *Bot) E2EEEnabled() bool                   { return b.cfg.Matrix.E2EE }
func (b *Bot) setClient(cli *mautrix.Client) {
	b.clientMu.Lock()
	b.cli = cli
	b.clientMu.Unlock()
}

func (b *Bot) Crypto() *cryptohelper.CryptoHelper {
	b.cryptoMu.RLock()
	defer b.cryptoMu.RUnlock()
	return b.crypto
}

func (b *Bot) setCrypto(helper *cryptohelper.CryptoHelper) {
	b.cryptoMu.Lock()
	b.crypto = helper
	b.cryptoMu.Unlock()
	b.cryptoReady.Store(helper != nil)
}

func (b *Bot) closeCrypto() {
	b.cryptoMu.Lock()
	helper := b.crypto
	b.crypto = nil
	b.cryptoReady.Store(false)
	b.cryptoMu.Unlock()
	if helper != nil {
		// The crypto store is unmanaged and shares PocketBase's connection
		// pool, so closing the helper does not close the database itself.
		if err := helper.Close(); err != nil {
			b.log.Warn().Err(err).Msg("closing crypto helper")
		}
	}
}

func (b *Bot) App() core.App          { return b.app }
func (b *Bot) Config() *config.Config { return b.cfg }
func (b *Bot) Log() zerolog.Logger    { return b.log }

func (b *Bot) Settings() pb.Settings {
	b.settingsMu.RLock()
	defer b.settingsMu.RUnlock()
	return b.settings
}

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

func (b *Bot) UserID() id.UserID {
	if cli := b.Client(); cli != nil && cli.UserID != "" {
		return cli.UserID
	}
	if b.service != nil {
		return b.service.BotUserID()
	}
	return ""
}

func (b *Bot) StartedAt() time.Time { return b.startedAt }
func (b *Bot) LastSync() time.Time {
	ms := b.lastSyncAt.Load()
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
func (b *Bot) CryptoReady() bool { return b.cryptoReady.Load() }

// TransactionsReady reports whether transaction mode has completed catch-up
// sync and can process pushed transactions.
func (b *Bot) TransactionsReady() bool { return b.transactionsReady.Load() }

func (b *Bot) AuthError() string {
	if v, _ := b.connErr.Load().(string); v != "" {
		return v
	}
	if st := b.service.Status(); st.LastError != "" {
		return st.LastError
	}
	return ""
}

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
	b.outbox.Recover(ctx)
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.connectionLoop(ctx)
	}()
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
		b.cacheReady.Store(false)
		connectedAt := time.Now()
		err := b.connect(ctx)
		b.cacheReady.Store(false)
		wasConnected := b.Connected()
		b.transactionsReady.Store(false)
		b.service.SetConnected(false)
		b.setClient(nil)
		b.closeCrypto()
		if ctx.Err() != nil {
			return
		}
		if wasConnected && time.Since(connectedAt) > 5*time.Second {
			backoff = time.Second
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
	cli.Store = newPersistentSyncStore(b.app)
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
	b.runConnectedHooks(ctx)
	b.loadDirectChats(ctx)
	if err := b.reconcileJoinedRooms(ctx); err != nil {
		return err
	}
	if err := b.reconcileMemberCache(ctx); err != nil {
		return err
	}
	b.cacheReady.Store(true)
	b.refreshStartupCallPresence(ctx)
	b.runReadyHooks(ctx)

	b.workers.Do(func() {
		startWorker := func(run func(context.Context)) {
			b.wg.Add(1)
			go func() {
				defer b.wg.Done()
				run(ctx)
			}()
		}
		startWorker(b.outbox.Run)
		startWorker(b.joins.Run)
		startWorker(b.retryStaleRoomMetadata)
	})
	b.log.Info().
		Str("user_id", string(cli.UserID)).
		Str("device_id", string(cli.DeviceID)).
		Bool("e2ee", b.Crypto() != nil).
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
	if b.service != nil {
		b.service.Stop()
	}
	b.closeCrypto()
	b.log.Info().Msg("matrix client stopped")
}

func (b *Bot) authenticate(ctx context.Context, cli *mautrix.Client) error {
	cli.SetAppServiceDeviceID = b.cfg.Matrix.E2EE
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
		expected := cli.DeviceID
		if expected == "" {
			return errors.New("crypto initialisation did not select a device ID")
		}
		if who.DeviceID != expected {
			return fmt.Errorf("homeserver returned device %q instead of active E2EE device %q; using the wrong device corrupts E2EE", who.DeviceID, expected)
		}
		cli.DeviceID = who.DeviceID
	}
	return nil
}

var errAppserviceTokenRejected = errors.New("appservice as_token was rejected; update the registration and restart")

func isAuthError(err error) bool {
	return errors.Is(err, mautrix.MUnknownToken) || errors.Is(err, mautrix.MMissingToken)
}

func (b *Bot) runSync(ctx context.Context, cli *mautrix.Client) error {
	filterID, err := b.prepareSyncFilter(ctx, cli)
	if err != nil {
		return err
	}
	since, err := cli.Store.LoadNextBatch(ctx, cli.UserID)
	if err != nil {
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
				return fmt.Errorf("sync authentication: %w", errAppserviceTokenRejected)
			}
			wait, fatal := b.failedSyncWait(cli, resp, err)
			if fatal != nil {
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
		if err := b.processSyncBatch(ctx, cli, resp, since); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			wait := backoff
			jitter := time.Duration(rand.Int63n(int64(wait/2 + 1)))
			b.log.Error().Err(err).Dur("retry_in", wait+jitter).Msg("sync batch could not be processed; retrying the same batch")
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

func (b *Bot) processSyncBatch(ctx context.Context, cli *mautrix.Client, resp *mautrix.RespSync, since string) error {
	if since == "" {
		ctx = withReplayEventContext(ctx)
	}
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

func (b *Bot) failedSyncWait(cli *mautrix.Client, resp *mautrix.RespSync, err error) (time.Duration, error) {
	if cli.Syncer == nil {
		return time.Second, nil
	}
	return cli.Syncer.OnFailedSync(resp, err)
}

// QuarantineRoom suppresses command dispatch and feature automation for a room
// while invite authority is being verified.
func (b *Bot) QuarantineRoom(roomID id.RoomID, reason string) {
	b.quarantineMu.Lock()
	b.quarantined[roomID] = reason
	b.quarantineMu.Unlock()
}

func (b *Bot) ReleaseQuarantine(roomID id.RoomID) {
	b.quarantineMu.Lock()
	delete(b.quarantined, roomID)
	b.quarantineMu.Unlock()
}

func (b *Bot) IsQuarantined(roomID id.RoomID) bool {
	b.quarantineMu.RLock()
	_, ok := b.quarantined[roomID]
	b.quarantineMu.RUnlock()
	return ok
}

// MarkIntentionalLeave records a bot-initiated leave so membership guards do
// not try to rejoin the room.
func (b *Bot) MarkIntentionalLeave(roomID id.RoomID) {
	b.intentionalMu.Lock()
	b.intentional[roomID] = time.Now()
	b.intentionalMu.Unlock()
}

func (b *Bot) WasIntentionalLeave(roomID id.RoomID) bool {
	b.intentionalMu.Lock()
	defer b.intentionalMu.Unlock()
	at, ok := b.intentional[roomID]
	if !ok {
		return false
	}
	if time.Since(at) > 24*time.Hour {
		delete(b.intentional, roomID)
		return false
	}
	return true
}
