// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

// crossSigningSecretsName stores the account-level cross-signing private seeds
// encrypted with MATRIX_CRYPTO_PICKLE_KEY. It is deliberately preserved across
// local device rotations.
const crossSigningSecretsName id.Secret = "org.plauderparty.butler.cross_signing"

var errCrossSigningIdentityMissing = errors.New(
	"homeserver already has cross-signing keys but local private seeds are missing; restore the data backup to reuse the existing owner identity",
)

type crossSigningManager struct {
	bot  *Bot
	mach *crypto.OlmMachine
}

func newCrossSigningManager(bot *Bot, mach *crypto.OlmMachine) *crossSigningManager {
	return &crossSigningManager{bot: bot, mach: mach}
}

// Ensure bootstraps or restores Butler's own cross-signing identity and signs
// the active device with the owner self-signing key. Other Matrix clients then
// see the device as cross-signed instead of reporting it as unverified by its
// owner.
func (m *crossSigningManager) Ensure(ctx context.Context) error {
	seeds, err := m.loadSeeds(ctx)
	if err != nil {
		return fmt.Errorf("load stored cross-signing seeds: %w", err)
	}
	remote, err := m.remotePublicKeys(ctx)
	if err != nil {
		return fmt.Errorf("query homeserver cross-signing keys: %w", err)
	}
	if seeds == nil {
		if remote != nil {
			return errCrossSigningIdentityMissing
		}
		seeds, err = m.mach.GenerateCrossSigningKeys()
		if err != nil {
			return fmt.Errorf("generate cross-signing keys: %w", err)
		}
		if err := m.saveSeeds(ctx, seeds); err != nil {
			return fmt.Errorf("persist cross-signing seeds: %w", err)
		}
		m.bot.log.Info().Msg("generated E2EE cross-signing keys for Butler")
	} else if remote != nil && *seeds.PublicKeys() != *remote {
		return fmt.Errorf("stored cross-signing keys do not match homeserver keys for %s; refusing to overwrite", m.mach.Client.UserID)
	}

	if err := m.mach.ImportCrossSigningKeys(seeds.Seeds()); err != nil {
		return fmt.Errorf("import cross-signing seeds: %w", err)
	}
	if remote == nil {
		if err := m.mach.PublishCrossSigningKeys(ctx, seeds, crossSigningUIACallback); err != nil {
			return fmt.Errorf("publish cross-signing keys: %w", err)
		}
	}

	public, err := m.mach.GetOwnCrossSigningPublicKeys(ctx)
	if err != nil {
		return fmt.Errorf("load own cross-signing public keys: %w", err)
	}
	if public == nil {
		return errors.New("own cross-signing public keys are unavailable")
	}
	_, deviceVerified, err := m.mach.GetOwnVerificationStatus(ctx)
	if err != nil {
		return fmt.Errorf("check own device verification status: %w", err)
	}
	if !deviceVerified {
		if err := m.mach.SignOwnDevice(ctx, m.mach.OwnIdentity()); err != nil {
			return fmt.Errorf("sign own device with cross-signing key: %w", err)
		}
		m.bot.log.Info().Str("device_id", m.mach.Client.DeviceID.String()).Msg("self-signed E2EE device with cross-signing key")
	}
	masterSigned, err := m.mach.CryptoStore.IsKeySignedBy(
		ctx,
		m.mach.Client.UserID,
		public.MasterKey,
		m.mach.Client.UserID,
		m.mach.GetAccount().SigningKey(),
	)
	if err != nil {
		return fmt.Errorf("check own master key signature: %w", err)
	}
	if !masterSigned {
		if err := m.mach.SignOwnMasterKey(ctx); err != nil {
			return fmt.Errorf("sign own master key with device key: %w", err)
		}
	}
	if deviceVerified && masterSigned {
		m.bot.log.Debug().Str("device_id", m.mach.Client.DeviceID.String()).Msg("E2EE device is already cross-signed")
	}
	return nil
}

func (m *crossSigningManager) loadSeeds(ctx context.Context) (*crypto.CrossSigningKeysCache, error) {
	encoded, err := m.mach.CryptoStore.GetSecret(ctx, crossSigningSecretsName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(encoded) == "" {
		return nil, nil
	}
	var seeds crypto.CrossSigningSeeds
	if err := json.Unmarshal([]byte(encoded), &seeds); err != nil {
		return nil, fmt.Errorf("decode stored seeds: %w", err)
	}
	cache, err := seeds.Decode()
	if err != nil {
		return nil, fmt.Errorf("derive cross-signing keys from stored seeds: %w", err)
	}
	return &cache, nil
}

func (m *crossSigningManager) saveSeeds(ctx context.Context, keys *crypto.CrossSigningKeysCache) error {
	encoded, err := json.Marshal(keys.Seeds())
	if err != nil {
		return fmt.Errorf("encode cross-signing seeds: %w", err)
	}
	return m.mach.CryptoStore.PutSecret(ctx, crossSigningSecretsName, string(encoded))
}

func (m *crossSigningManager) remotePublicKeys(ctx context.Context) (*crypto.CrossSigningPublicKeysCache, error) {
	cli := m.mach.Client
	resp, err := cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{
		DeviceKeys: map[id.UserID]mautrix.DeviceIDList{
			cli.UserID: {cli.DeviceID},
		},
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("homeserver returned an empty key query response")
	}
	masterKeys := resp.MasterKeys[cli.UserID]
	selfSigningKeys := resp.SelfSigningKeys[cli.UserID]
	userSigningKeys := resp.UserSigningKeys[cli.UserID]
	master := masterKeys.FirstKey()
	selfSigning := selfSigningKeys.FirstKey()
	userSigning := userSigningKeys.FirstKey()
	if master == "" && selfSigning == "" && userSigning == "" {
		return nil, nil
	}
	if master == "" || selfSigning == "" || userSigning == "" {
		return nil, errors.New("homeserver returned incomplete cross-signing keys")
	}
	return &crypto.CrossSigningPublicKeysCache{
		MasterKey:      master,
		SelfSigningKey: selfSigning,
		UserSigningKey: userSigning,
	}, nil
}

// crossSigningUIACallback handles the simple UIA flows available to an
// appservice user account. Password/SSO flows cannot be completed by a bot.
func crossSigningUIACallback(resp *mautrix.RespUserInteractive) any {
	if resp == nil {
		return nil
	}
	for _, flow := range resp.Flows {
		if len(flow.Stages) != 1 {
			continue
		}
		switch flow.Stages[0] {
		case mautrix.AuthTypeDummy, mautrix.AuthTypeAppservice:
			return mautrix.BaseAuthData{
				Type:    flow.Stages[0],
				Session: resp.Session,
			}
		}
	}
	return nil
}
