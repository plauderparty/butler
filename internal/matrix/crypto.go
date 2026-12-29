// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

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

	helper, err := cryptohelper.NewCryptoHelper(cli, b.cfg.Matrix.PickleKey, b.mdb.Database())
	if err != nil {
		return b.cryptoFailure(ctx, cli, fmt.Errorf("create crypto helper: %w", err))
	}
	helper.LoginAs = b.service.AppserviceLoginRequest(id.DeviceID(b.cfg.Matrix.DeviceID), b.cfg.Matrix.DeviceName)
	helper.DecryptErrorCallback = func(evt *event.Event, err error) {
		b.log.Warn().
			Err(err).
			Str("room_id", string(evt.RoomID)).
			Str("event_id", string(evt.ID)).
			Str("sender", string(evt.Sender)).
			Msg("failed to decrypt event")
	}
	if err := helper.Init(ctx); err != nil {
		_ = helper.Close()
		return b.cryptoFailure(ctx, cli, fmt.Errorf(
			"initialise crypto as appservice device: %w (hint: if this device was logged out or deleted on the homeserver, "+
				"set a new MATRIX_DEVICE_ID and MATRIX_CRYPTO_PICKLE_KEY; old encrypted history stays unreadable)", err))
	}
	if cli.DeviceID != id.DeviceID(b.cfg.Matrix.DeviceID) {
		_ = helper.Close()
		return b.cryptoFailure(ctx, cli, fmt.Errorf(
			"crypto store device %q does not match configured MATRIX_DEVICE_ID %q; never change the device ID of an existing E2EE store",
			cli.DeviceID, b.cfg.Matrix.DeviceID))
	}
	if b.cfg.Matrix.UsesTransactions() {
		helper.CustomPostDecrypt = func(ctx context.Context, evt *event.Event) {
			b.processor.Dispatch(ctx, evt)
		}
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
