// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// filterCryptoLogger removes the duplicate warning that the protocol crypto
// helper emits before invoking DecryptErrorCallback. Butler's callback is the
// single reporting path and applies the reset timestamp rule for
// undecryptable history.
func filterCryptoLogger(log zerolog.Logger) zerolog.Logger {
	return log.Hook(zerolog.HookFunc(func(evt *zerolog.Event, _ zerolog.Level, message string) {
		if message == "Failed to decrypt event" {
			evt.Discard()
		}
	}))
}

// initCrypto wires the protocol crypto helper to PocketBase's data.db. The
// helper creates its key tables inside that database, so a normal PocketBase
// backup includes the Olm account and all Megolm sessions.
func (b *Bot) initCrypto(ctx context.Context, cli *mautrix.Client) error {
	if !b.cfg.Matrix.E2EE {
		if b.cfg.Matrix.RequireE2EE {
			return fmt.Errorf("E2EE is required but disabled")
		}
		b.log.Warn().Msg("E2EE disabled by configuration")
		b.setCrypto(nil)
		_ = b.saveCryptoStatus(ctx, nil, "")
		return nil
	}

	store, err := b.openCryptoStore(ctx)
	if err != nil {
		return b.cryptoFailure(ctx, cli, fmt.Errorf("open crypto state store: %w", err))
	}
	deviceID, reset, err := b.prepareCryptoDevice(ctx, cli, store)
	if err != nil {
		return b.cryptoFailure(ctx, cli, err)
	}
	cli.DeviceID = deviceID
	cli.SetAppServiceDeviceID = true
	var resetAt time.Time
	if reset {
		resetAt = time.Now()
	}
	// Pass the concrete crypto store instead of the shared dbutil.Database.
	// cryptohelper then treats the store as unmanaged and its Close method
	// never closes PocketBase's underlying database pool.
	cli.Log = filterCryptoLogger(cli.Log)
	helper, err := cryptohelper.NewCryptoHelper(cli, b.cfg.Matrix.PickleKey, store)
	if err != nil {
		return b.cryptoFailure(ctx, cli, fmt.Errorf("create crypto helper: %w", err))
	}
	helper.DecryptErrorCallback = func(evt *event.Event, err error) {
		b.handleDecryptError(evt, err, resetAt)
	}
	if err := helper.Init(ctx); err != nil {
		_ = helper.Close()
		return b.cryptoFailure(ctx, cli, fmt.Errorf("initialise crypto as appservice device: %w", err))
	}
	if cli.DeviceID != deviceID {
		_ = helper.Close()
		return b.cryptoFailure(ctx, cli, fmt.Errorf(
			"crypto initialization changed active device %q to %q", deviceID, cli.DeviceID))
	}
	if err := newCrossSigningManager(b, helper.Machine()).Ensure(ctx); err != nil {
		b.log.Warn().Err(err).Msg("failed to self-sign E2EE device; Matrix clients may mark it as unverified")
	}
	helper.CustomPostDecrypt = func(ctx context.Context, evt *event.Event) {
		b.stickyDecrypt.restore(evt)
		if b.cfg.Matrix.UsesTransactions() {
			b.processor.Dispatch(ctx, evt)
			return
		}
		if syncer, ok := cli.Syncer.(mautrix.DispatchableSyncer); ok {
			syncer.Dispatch(ctx, evt)
		}
	}
	if b.cfg.Matrix.UsesTransactions() {
		b.processor.Reset()
		mach := helper.Machine()
		mach.AddAppserviceListener(b.processor)
		b.processor.On(event.StateMember, mach.HandleMemberEvent)
		b.processor.On(event.StateHistoryVisibility, mach.HandleHistoryVisibility)
		b.processor.On(event.EventEncrypted, helper.HandleEncrypted)
	}
	b.setCrypto(helper)
	cli.Crypto = helper

	if err := b.saveCryptoStatus(ctx, helper, ""); err != nil {
		b.log.Warn().Err(err).Msg("failed to persist crypto status")
	}
	if b.cfg.Matrix.RequireE2EE {
		b.log.Info().Str("fingerprint", helper.Machine().Fingerprint()).Msg("E2EE ready")
	}
	return nil
}

// handleDecryptError ignores undecryptable events from before a local E2EE
// state reset: their Megolm keys are gone with the deleted database and they
// must not spam warnings or block live traffic.
func (b *Bot) handleDecryptError(evt *event.Event, err error, resetAt time.Time) {
	if evt == nil {
		b.log.Warn().Err(err).Msg("failed to decrypt event")
		return
	}
	logger := b.log.With().
		Err(err).
		Str("room_id", string(evt.RoomID)).
		Str("event_id", string(evt.ID)).
		Str("sender", string(evt.Sender)).
		Logger()
	if !resetAt.IsZero() && evt.Timestamp > 0 && evt.Timestamp <= resetAt.UnixMilli() {
		logger.Debug().Msg("ignoring undecryptable event from before local E2EE state reset")
		return
	}
	if b.cfg != nil && b.cfg.Matrix.UsesTransactions() && evt.ID != "" {
		b.queuePendingDecrypt(evt)
	}
	// Keep the warning for events that should be decryptable with the current
	// crypto state.
	logger.Warn().Msg("failed to decrypt event")
}

func (b *Bot) cryptoFailure(ctx context.Context, cli *mautrix.Client, err error) error {
	if cli != nil {
		cli.Crypto = nil
	}
	b.setCrypto(nil)
	_ = b.saveCryptoStatus(ctx, nil, err.Error())
	if b.cfg.Matrix.RequireE2EE {
		return err
	}
	b.log.Error().Err(err).Msg("continuing without E2EE because MATRIX_E2EE_REQUIRED is false")
	return nil
}

// IsEncrypted reports whether messages to the room must be encrypted. It is
// driven by the crypto state store so it stays correct after restarts.
func (b *Bot) IsEncrypted(roomID id.RoomID) bool {
	b.roomsMu.RLock()
	info, known := b.rooms[roomID]
	fresh := b.metadataFresh[roomID]
	encrypted := known && info != nil && (info.Encrypted || IsHydrationBlocked(*info))
	b.roomsMu.RUnlock()
	if encrypted {
		return true
	}
	if !known || !fresh || !b.Ready() {
		// Unknown, stale or not-yet-hydrated rooms must never be treated as
		// plaintext-safe. A reconnect can change encryption state at any time.
		return true
	}
	crypto := b.Crypto()
	if crypto == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	enc, err := crypto.Machine().StateStore.IsEncrypted(ctx, roomID)
	if err != nil {
		return true
	}
	return enc
}

func (b *Bot) queuePendingDecrypt(evt *event.Event) {
	if evt == nil || evt.ID == "" {
		return
	}
	b.pendingDecryptMu.Lock()
	defer b.pendingDecryptMu.Unlock()
	if b.pendingDecrypt == nil {
		b.pendingDecrypt = make(map[id.EventID]pendingDecryptEvent)
	}
	if len(b.pendingDecrypt) >= 512 {
		// Drop the oldest queued event to keep memory bounded.
		var oldestID id.EventID
		var oldest time.Time
		for id, item := range b.pendingDecrypt {
			if oldestID == "" || item.queued.Before(oldest) {
				oldestID, oldest = id, item.queued
			}
		}
		if oldestID != "" {
			delete(b.pendingDecrypt, oldestID)
		}
	}
	b.pendingDecrypt[evt.ID] = pendingDecryptEvent{evt: evt, queued: time.Now()}
}

func (b *Bot) retryPendingDecrypts(ctx context.Context) {
	helper := b.Crypto()
	if helper == nil {
		return
	}
	var retry []*event.Event
	b.pendingDecryptMu.Lock()
	if len(b.pendingDecrypt) > 0 {
		now := time.Now()
		for id, item := range b.pendingDecrypt {
			delete(b.pendingDecrypt, id)
			if now.Sub(item.queued) <= 5*time.Minute {
				retry = append(retry, item.evt)
			}
		}
	}
	b.pendingDecryptMu.Unlock()
	for _, evt := range retry {
		if ctx.Err() != nil {
			return
		}
		helper.HandleEncrypted(ctx, evt)
	}
}
