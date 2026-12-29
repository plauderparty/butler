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
// treated as a fresh start: old encrypted history is unreadable, any stale
// device keys for the same device ID are removed on the homeserver, and the
// device is recreated through appservice login.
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

	reset = storedID == "" || account == nil || !account.Shared
	if reset {
		b.log.Warn().
			Str("device_id", configured.String()).
			Msg("local E2EE state is missing or incomplete; old encrypted messages cannot be decrypted, replacing device identity")
		if err := b.resetHomeserverDevice(ctx, cli, configured); err != nil {
			return true, err
		}
	}
	if err := b.service.LoginDevice(ctx, cli, configured, b.cfg.Matrix.DeviceName); err != nil {
		return reset, err
	}
	return reset, nil
}

// resetHomeserverDevice deletes the configured device on the homeserver so
// stale device keys and one-time keys cannot survive a local crypto reset.
// The Matrix application-service API forbids requiring user-interactive
// authentication for device deletion, so the appservice token can remove and
// recreate its own device identity.
func (b *Bot) resetHomeserverDevice(ctx context.Context, cli *mautrix.Client, deviceID id.DeviceID) error {
	// Identify the masqueraded appservice device for this request. Homeservers
	// such as Tuwunel require the MSC3202 device_id query parameter before they
	// allow an appservice token to delete a device.
	previousDeviceID := cli.DeviceID
	previousAppserviceDeviceID := cli.SetAppServiceDeviceID
	cli.DeviceID = deviceID
	cli.SetAppServiceDeviceID = true
	err := cli.DeleteDevice(ctx, deviceID, &mautrix.ReqDeleteDevice[any]{})
	cli.DeviceID = previousDeviceID
	cli.SetAppServiceDeviceID = previousAppserviceDeviceID
	if err != nil && !errors.Is(err, mautrix.MNotFound) {
		return fmt.Errorf("delete stale E2EE device %q: %w", deviceID, err)
	}
	return nil
}
