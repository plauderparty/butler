// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

func (b *Bot) configuredDeviceID() id.DeviceID {
	return id.DeviceID(b.cfg.Matrix.DeviceID)
}

// openCryptoStore returns a crypto store over the shared mautrix database
// handle. The caller owns the shared handle, so only app shutdown may close it.
func (b *Bot) openCryptoStore(ctx context.Context) (*crypto.SQLCryptoStore, error) {
	db := b.mdb.Database()
	if db == nil {
		return nil, errors.New("shared mautrix database handle is closed")
	}
	store := crypto.NewSQLCryptoStore(
		db,
		dbutil.ZeroLogger(b.log.With().Str("db_section", "crypto").Logger()),
		"",
		b.configuredDeviceID(),
		b.cfg.Matrix.PickleKey,
	)
	if err := store.DB.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("upgrade crypto state store: %w", err)
	}
	return store, nil
}

// prepareCryptoDevice makes sure the local crypto store and the homeserver
// agree on the configured E2EE device. A missing or incomplete local store is
// treated as a fresh start: old encrypted history is unreadable and the
// homeserver device identity is replaced under the same configured device ID.
func (b *Bot) prepareCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	store *crypto.SQLCryptoStore,
) (reset bool, err error) {
	configured := b.configuredDeviceID()
	storedID, err := store.FindDeviceID(ctx)
	if err != nil {
		return false, fmt.Errorf("read stored crypto device: %w", err)
	}
	if storedID != "" && storedID != configured {
		return false, fmt.Errorf(
			"crypto store device %q does not match configured MATRIX_DEVICE_ID %q; never change the device ID of an existing E2EE store",
			storedID, configured,
		)
	}
	account, err := store.GetAccount(ctx)
	if err != nil {
		return false, fmt.Errorf("read stored Olm account: %w", err)
	}

	if storedID == configured && account != nil && account.Shared {
		if err := b.activateCryptoDevice(ctx, cli, configured); err != nil {
			return false, err
		}
		return false, nil
	}

	b.log.Warn().
		Str("device_id", configured.String()).
		Msg("local E2EE state is missing or incomplete; old encrypted messages cannot be decrypted, replacing device identity")
	if err := b.resetCryptoDevice(ctx, cli, configured); err != nil {
		return true, err
	}
	return true, nil
}

// activateCryptoDevice selects the configured device using MSC4326 device
// masquerading. The appservice token remains the only credential source.
func (b *Bot) activateCryptoDevice(ctx context.Context, cli *mautrix.Client, deviceID id.DeviceID) error {
	cli.DeviceID = deviceID
	cli.SetAppServiceDeviceID = true
	resp, err := cli.Whoami(ctx)
	if err != nil {
		return fmt.Errorf("MSC4326 device masquerading failed: %w", err)
	}
	if resp == nil {
		return errors.New("MSC4326 device masquerading returned an empty whoami response")
	}
	if resp.UserID != b.service.BotUserID() || resp.DeviceID != deviceID {
		return fmt.Errorf("MSC4326 device masquerading returned user %q device %q, want %q/%q",
			resp.UserID, resp.DeviceID, b.service.BotUserID(), deviceID)
	}
	return nil
}

// resetCryptoDevice replaces the configured E2EE device using MSC4190 device
// management. A failed delete or create is returned directly: there is no
// secondary login credential path to hide a homeserver incompatibility.
func (b *Bot) resetCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	deviceID id.DeviceID,
) error {
	cli.SetAppServiceDeviceID = false
	deleteErr := cli.DeleteDevice(ctx, deviceID, &mautrix.ReqDeleteDevice[any]{})
	if deleteErr != nil && !errors.Is(deleteErr, mautrix.MNotFound) {
		return fmt.Errorf("delete stale E2EE device %q with MSC4190: %w", deviceID, deleteErr)
	}
	if err := cli.CreateDeviceMSC4190(ctx, deviceID, b.cfg.Matrix.DeviceName); err != nil {
		return fmt.Errorf("create replacement E2EE device %q with MSC4190: %w", deviceID, err)
	}
	if err := b.activateCryptoDevice(ctx, cli, deviceID); err != nil {
		return fmt.Errorf("activate replacement E2EE device %q: %w", deviceID, err)
	}
	return nil
}
