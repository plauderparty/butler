// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// filterCryptoLogger removes the duplicate warning that mautrix's cryptohelper
// emits before invoking DecryptErrorCallback. Butler's callback is the single
// reporting path and applies the reset timestamp rule for undecryptable
// history.
func filterCryptoLogger(log zerolog.Logger) zerolog.Logger {
	return log.Hook(zerolog.HookFunc(func(evt *zerolog.Event, _ zerolog.Level, message string) {
		if message == "Failed to decrypt event" {
			evt.Discard()
		}
	}))
}

// initCrypto wires mautrix's cryptohelper to the shared PocketBase database.
// The helper creates its own tables inside data.db, so a PocketBase backup
// snapshot includes the Olm account and all Megolm sessions.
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
	reset, err := b.prepareCryptoDevice(ctx, cli, store)
	if err != nil {
		return b.cryptoFailure(ctx, cli, err)
	}
	var resetAt time.Time
	if reset {
		resetAt = time.Now()
	}
	// Pass the concrete crypto store instead of the shared dbutil.Database.
	// cryptohelper then treats the store as unmanaged and its Close method
	// never closes the database owned by pbutil.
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
	if configured := b.configuredDeviceID(); cli.DeviceID != configured {
		_ = helper.Close()
		return b.cryptoFailure(ctx, cli, fmt.Errorf(
			"crypto store device %q does not match configured MATRIX_DEVICE_ID %q; never change the device ID of an existing E2EE store",
			cli.DeviceID, configured))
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

func (b *Bot) saveCryptoStatus(ctx context.Context, helper *cryptohelper.CryptoHelper, lastErr string) error {
	collection, err := b.app.FindCollectionByNameOrId(pb.CollectionCryptoStatus)
	if err != nil {
		return err
	}
	rec, err := b.app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID)
	if err != nil {
		rec = core.NewRecord(collection)
		rec.Id = pb.CryptoStatusRecordID
	}
	rec.Set(pb.FieldUserID, string(b.UserID()))
	rec.Set(pb.FieldDeviceID, string(b.DeviceID()))
	rec.Set(pb.FieldE2EEEnabled, helper != nil)
	rec.Set(pb.FieldLastError, lastErr)
	if helper != nil {
		ident := helper.Machine().OwnIdentity()
		rec.Set(pb.FieldFingerprint, helper.Machine().Fingerprint())
		if ident != nil {
			rec.Set(pb.FieldIdentityKey, string(ident.IdentityKey))
			rec.Set(pb.FieldSigningKey, string(ident.SigningKey))
		}
		rec.Set(pb.FieldLastKeySync, time.Now().UTC())
	}
	return b.app.Save(rec)
}

// IsEncrypted reports whether messages to the room must be encrypted. It is
// driven by the crypto state store so it stays correct after restarts.
func (b *Bot) IsEncrypted(roomID id.RoomID) bool {
	b.roomsMu.RLock()
	info, known := b.rooms[roomID]
	encrypted := known && info != nil && (info.Encrypted || IsHydrationBlocked(*info))
	b.roomsMu.RUnlock()
	if encrypted {
		return true
	}
	crypto := b.Crypto()
	if crypto == nil {
		// Without E2EE we can only trust a known unencrypted room. An unknown
		// room fails closed instead of risking a plaintext send.
		return !known
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	enc, err := crypto.Machine().StateStore.IsEncrypted(ctx, roomID)
	if err != nil {
		// Fail closed: an unreadable state store must never turn an unknown room
		// into a plaintext send.
		return true
	}
	return enc
}
