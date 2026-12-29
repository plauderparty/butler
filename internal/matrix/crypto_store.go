// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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
	if err := b.resetCryptoDevice(ctx, cli, store, configured); err != nil {
		return true, err
	}
	return true, nil
}

// activateCryptoDevice selects how the appservice client identifies as its
// device. MSC3202 device masquerading is preferred because homeservers with
// MSC4190 device management reject appservice login; older homeservers fall
// back to an appservice login for the same device.
func (b *Bot) activateCryptoDevice(ctx context.Context, cli *mautrix.Client, deviceID id.DeviceID) error {
	cli.DeviceID = deviceID
	cli.SetAppServiceDeviceID = true
	resp, err := cli.Whoami(ctx)
	if err == nil && resp != nil && resp.UserID == b.service.BotUserID() && resp.DeviceID == deviceID {
		return nil
	}
	cli.SetAppServiceDeviceID = false
	return b.service.LoginDevice(ctx, cli, deviceID, b.cfg.Matrix.DeviceName)
}

// resetCryptoDevice replaces the configured E2EE device. Homeservers with
// MSC4190 device management allow deleting and recreating the device directly
// with the appservice token. Older homeservers fall back to appservice login
// and uploading replacement device keys in place.
func (b *Bot) resetCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	store *crypto.SQLCryptoStore,
	deviceID id.DeviceID,
) error {
	cli.SetAppServiceDeviceID = false
	deleteErr := cli.DeleteDevice(ctx, deviceID, &mautrix.ReqDeleteDevice[any]{})
	if deleteErr == nil || errors.Is(deleteErr, mautrix.MNotFound) {
		if err := cli.CreateDeviceMSC4190(ctx, deviceID, b.cfg.Matrix.DeviceName); err != nil {
			return fmt.Errorf("create replacement E2EE device %q: %w", deviceID, err)
		}
		if err := b.activateCryptoDevice(ctx, cli, deviceID); err != nil {
			return fmt.Errorf("activate replacement E2EE device %q: %w", deviceID, err)
		}
		return nil
	}
	if !deviceManagementUnavailable(deleteErr) {
		return fmt.Errorf("delete stale E2EE device %q: %w", deviceID, deleteErr)
	}

	if err := b.service.LoginDevice(ctx, cli, deviceID, b.cfg.Matrix.DeviceName); err != nil {
		return fmt.Errorf("replace E2EE device %q: %v; appservice login fallback failed: %w", deviceID, deleteErr, err)
	}
	cli.SetAppServiceDeviceID = false
	b.drainStaleOneTimeKeys(ctx, cli, deviceID)
	return b.uploadReplacementCryptoKeys(ctx, cli, store)
}

func deviceManagementUnavailable(err error) bool {
	if errors.Is(err, mautrix.MUnrecognized) {
		return true
	}
	var httpErr mautrix.HTTPError
	if errors.As(err, &httpErr) && httpErr.Response != nil {
		switch httpErr.Response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed:
			return true
		}
	}
	var ptrErr *mautrix.HTTPError
	if errors.As(err, &ptrErr) && ptrErr.Response != nil {
		switch ptrErr.Response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed:
			return true
		}
	}
	return false
}

// drainStaleOneTimeKeys consumes old one-time keys so peers cannot claim keys
// whose private halves disappeared with the previous local crypto store.
func (b *Bot) drainStaleOneTimeKeys(ctx context.Context, cli *mautrix.Client, deviceID id.DeviceID) {
	const maxDrain = 1000
	userID := b.service.BotUserID()
	req := &mautrix.ReqClaimKeys{
		OneTimeKeys: mautrix.OneTimeKeysRequest{
			userID: {deviceID: id.KeyAlgorithmSignedCurve25519},
		},
	}
	for range maxDrain {
		if ctx.Err() != nil {
			return
		}
		resp, err := cli.ClaimKeys(ctx, req)
		if err != nil {
			b.log.Warn().Err(err).Str("device_id", deviceID.String()).Msg("failed to clear stale E2EE one-time keys")
			return
		}
		if resp == nil || len(resp.OneTimeKeys[userID][deviceID]) == 0 {
			return
		}
	}
	b.log.Warn().Str("device_id", deviceID.String()).Msg("stopped clearing stale E2EE one-time keys at limit")
}

// uploadReplacementCryptoKeys replaces the device keys stored on the
// homeserver when the server does not support MSC4190 device recreation.
func (b *Bot) uploadReplacementCryptoKeys(
	ctx context.Context,
	cli *mautrix.Client,
	store *crypto.SQLCryptoStore,
) error {
	stateStore, ok := cli.StateStore.(crypto.StateStore)
	if !ok || stateStore == nil {
		return errors.New("client state store does not support crypto")
	}
	machine := crypto.NewOlmMachine(cli, &b.log, store, stateStore)
	defer machine.Destroy()
	if err := machine.Load(ctx); err != nil {
		return fmt.Errorf("load replacement Olm account: %w", err)
	}
	if err := machine.ShareKeys(ctx, -1); err != nil {
		return fmt.Errorf("upload replacement E2EE device keys: %w", err)
	}
	return nil
}
