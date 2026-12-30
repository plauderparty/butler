// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"maps"
	"slices"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

const (
	cryptoDeviceIDRandomBytes = 10
	cryptoDeviceIDAttempts    = 8
)

// generateCryptoDeviceID returns a random 80-bit base32 device ID (16
// uppercase alphanumeric characters). Matrix device IDs are opaque, and a
// fresh value guarantees other clients never see changed keys for an ID they
// already cached.
func generateCryptoDeviceID(occupied map[id.DeviceID]struct{}) (id.DeviceID, error) {
	for range cryptoDeviceIDAttempts {
		var raw [cryptoDeviceIDRandomBytes]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", fmt.Errorf("generate random crypto device ID: %w", err)
		}
		candidate := id.DeviceID(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:]))
		if _, exists := occupied[candidate]; !exists {
			return candidate, nil
		}
	}
	return "", errors.New("could not generate a unique crypto device ID")
}

// prepareCryptoDevice resolves the active E2EE device identity. The
// bot_crypto_status row is authoritative: when it is missing or does not match
// a complete local crypto store, Butler generates a brand-new device ID,
// deletes stale homeserver devices, clears local crypto state and creates the
// replacement device with MSC4190.
//
// A device ID is never reused with new keys because Matrix clients treat
// changed identity/signing keys for an existing device ID as a key mismatch
// and continue encrypting to the old key.
func (b *Bot) prepareCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	store *crypto.SQLCryptoStore,
) (deviceID id.DeviceID, reset bool, err error) {
	activeID, hasActive, err := b.storedCryptoDeviceID()
	if err != nil {
		return "", false, err
	}
	storedID, err := store.FindDeviceID(ctx)
	if err != nil {
		return "", false, fmt.Errorf("read stored crypto device: %w", err)
	}
	account, err := store.GetAccount(ctx)
	if err != nil {
		return "", false, fmt.Errorf("read stored Olm account: %w", err)
	}

	if hasActive && activeID != legacyCryptoDeviceID && storedID == activeID && account != nil && account.Shared {
		published, err := b.cryptoDevicePublished(ctx, cli, activeID, account)
		if err != nil {
			return "", false, err
		}
		if published {
			store.DeviceID = activeID
			b.log.Debug().Str("device_id", activeID.String()).Msg("using stored E2EE device identity")
			return activeID, false, nil
		}
		b.log.Warn().
			Str("device_id", activeID.String()).
			Msg("homeserver E2EE device keys are missing or do not match local state; generating a new device identity")
	} else if hasActive && activeID == legacyCryptoDeviceID {
		b.log.Info().
			Str("device_id", activeID.String()).
			Msg("replacing legacy fixed E2EE device identity with a generated device")
	} else {
		b.log.Warn().
			Str("stored_device_id", storedID.String()).
			Str("status_device_id", activeID.String()).
			Msg("local E2EE state is missing or incomplete; old encrypted messages cannot be decrypted, generating a new device identity")
	}

	occupied := b.cryptoDevicesToRetire(ctx, cli, storedID, activeID)
	newID, err := generateCryptoDeviceID(occupied)
	if err != nil {
		return "", true, err
	}
	if err := b.resetCryptoStore(ctx, store, newID); err != nil {
		return "", true, fmt.Errorf("clear local crypto state: %w", err)
	}
	if err := b.deleteCryptoDevices(ctx, cli, occupied); err != nil {
		return "", true, err
	}
	if err := b.createCryptoDevice(ctx, cli, newID); err != nil {
		return "", true, err
	}
	if err := b.persistCryptoDeviceID(ctx, newID); err != nil {
		_ = b.deleteCryptoDevice(ctx, cli, newID)
		return "", true, err
	}
	b.log.Info().Str("device_id", newID.String()).Msg("created new E2EE device identity")
	return newID, true, nil
}

// legacyCryptoDeviceID was the fixed identifier used by older releases before
// device identities became persisted random values. It is no longer accepted:
// startup replaces it when active and removes it from the homeserver otherwise.
const legacyCryptoDeviceID id.DeviceID = "BUTLER"

func (b *Bot) removeLegacyCryptoDevice(ctx context.Context, cli *mautrix.Client, active id.DeviceID) {
	if b.legacyCryptoCleanupDone.Load() || cli == nil {
		return
	}
	if active == legacyCryptoDeviceID {
		return
	}
	existing, ok := b.listCryptoDevices(ctx, cli)
	if !ok {
		return
	}
	if _, exists := existing[legacyCryptoDeviceID]; exists {
		if err := b.deleteCryptoDevice(ctx, cli, legacyCryptoDeviceID); err != nil {
			b.log.Warn().Err(err).Str("device_id", string(legacyCryptoDeviceID)).Msg("failed to remove legacy E2EE device")
			return
		}
		b.log.Info().Str("device_id", string(legacyCryptoDeviceID)).Msg("removed legacy E2EE device identity")
	}
	b.legacyCryptoCleanupDone.Store(true)
}

// cryptoDevicePublished verifies that the homeserver still publishes the
// local account's signing and identity keys for deviceID. Query errors fail
// startup rather than triggering an unnecessary key rotation.
func (b *Bot) cryptoDevicePublished(
	ctx context.Context,
	cli *mautrix.Client,
	deviceID id.DeviceID,
	account *crypto.OlmAccount,
) (bool, error) {
	cli.SetAppServiceDeviceID = false
	resp, err := cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{
		DeviceKeys: map[id.UserID]mautrix.DeviceIDList{
			cli.UserID: {deviceID},
		},
	})
	if err != nil {
		return false, fmt.Errorf("query own E2EE device keys: %w", err)
	}
	if resp == nil {
		return false, errors.New("query own E2EE device keys returned an empty response")
	}
	deviceKeys, ok := resp.DeviceKeys[cli.UserID][deviceID]
	if !ok || len(deviceKeys.Keys) == 0 {
		return false, nil
	}
	signingKey, identityKey := account.Keys()
	if deviceKeys.Keys.GetEd25519(deviceID) != id.Ed25519(signingKey) {
		return false, nil
	}
	if deviceKeys.Keys.GetCurve25519(deviceID) != id.Curve25519(identityKey) {
		return false, nil
	}
	return true, nil
}

// listCryptoDevices is the single reader for the bot user's homeserver
// device list. The boolean is false when the homeserver could not be queried,
// so callers can distinguish an empty list from an unknown one.
func (b *Bot) listCryptoDevices(ctx context.Context, cli *mautrix.Client) (map[id.DeviceID]struct{}, bool) {
	cli.SetAppServiceDeviceID = false
	devices, err := cli.GetDevicesInfo(ctx)
	if err != nil {
		b.log.Debug().Err(err).Msg("failed to list homeserver devices")
		return nil, false
	}
	existing := make(map[id.DeviceID]struct{})
	if devices != nil {
		for _, device := range devices.Devices {
			if device.DeviceID != "" {
				existing[device.DeviceID] = struct{}{}
			}
		}
	}
	return existing, true
}

// cryptoDevicesToRetire returns every device currently known for the bot
// user, including locally known IDs. List failures are non-fatal: known
// local/status IDs are still removed.
func (b *Bot) cryptoDevicesToRetire(
	ctx context.Context,
	cli *mautrix.Client,
	known ...id.DeviceID,
) map[id.DeviceID]struct{} {
	occupied := make(map[id.DeviceID]struct{}, len(known))
	for _, deviceID := range known {
		if deviceID != "" {
			occupied[deviceID] = struct{}{}
		}
	}
	listed, ok := b.listCryptoDevices(ctx, cli)
	if !ok {
		return occupied
	}
	for deviceID := range listed {
		occupied[deviceID] = struct{}{}
	}
	return occupied
}

func (b *Bot) deleteCryptoDevices(
	ctx context.Context,
	cli *mautrix.Client,
	devices map[id.DeviceID]struct{},
) error {
	for _, deviceID := range slices.Sorted(maps.Keys(devices)) {
		if err := b.deleteCryptoDevice(ctx, cli, deviceID); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bot) deleteCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	deviceID id.DeviceID,
) error {
	cli.SetAppServiceDeviceID = false
	deleteErr := cli.DeleteDevice(ctx, deviceID, &mautrix.ReqDeleteDevice[any]{})
	if deleteErr != nil && !errors.Is(deleteErr, mautrix.MNotFound) {
		return fmt.Errorf("delete stale E2EE device %q with MSC4190: %w", deviceID, deleteErr)
	}
	return nil
}

// createCryptoDevice creates deviceID with MSC4190. CreateDeviceMSC4190 also
// enables MSC4326 device masquerading for subsequent client requests.
func (b *Bot) createCryptoDevice(
	ctx context.Context,
	cli *mautrix.Client,
	deviceID id.DeviceID,
) error {
	if err := cli.CreateDeviceMSC4190(ctx, deviceID, b.cfg.Matrix.DeviceName); err != nil {
		return fmt.Errorf("create E2EE device %q with MSC4190: %w", deviceID, err)
	}
	return nil
}
