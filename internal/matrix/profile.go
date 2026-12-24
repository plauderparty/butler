// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

const stateProfileApplied = "matrix.profile.applied"

// applyProfile pushes display name, device name and presence to the
// homeserver according to MATRIX_PROFILE_SYNC_MODE. The avatar has its own
// reconciler because it follows a changing file rather than a static value.
func (b *Bot) applyProfile(ctx context.Context) error {
	mode := b.cfg.Matrix.ProfileSyncMode
	if mode == config.ProfileSyncOff {
		return b.setPresence(ctx)
	}

	if mode == config.ProfileSyncOnce {
		if !b.profileChanged() {
			return b.setPresence(ctx)
		}
	}

	if b.cli.DeviceID != "" {
		if err := b.cli.SetDeviceInfo(ctx, b.cli.DeviceID, &mautrix.ReqDeviceInfo{DisplayName: b.cfg.Matrix.DeviceName}); err != nil {
			b.log.Warn().Err(err).Msg("failed to set device display name")
		}
	}

	if name := b.cfg.Matrix.DisplayName; name != "" {
		if err := b.cli.SetDisplayName(ctx, name); err != nil {
			b.log.Warn().Err(err).Msg("failed to set display name")
		}
	}

	if mode == config.ProfileSyncOnce {
		_ = pb.SetState(b.app, stateProfileApplied, b.profileHash())
	}
	return b.setPresence(ctx)
}

func (b *Bot) setPresence(ctx context.Context) error {
	presence := event.PresenceOnline
	switch b.cfg.Matrix.Presence {
	case config.PresenceOffline:
		presence = event.PresenceOffline
	case config.PresenceUnavailable:
		presence = event.PresenceUnavailable
	}
	err := b.cli.SetPresence(ctx, mautrix.ReqPresence{
		Presence:  presence,
		StatusMsg: b.cfg.Matrix.StatusMsg,
	})
	if err != nil {
		return fmt.Errorf("set presence: %w", err)
	}
	return nil
}

func (b *Bot) profileHash() string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s", b.cfg.Matrix.DisplayName, b.cfg.Matrix.DeviceName)
	return hex.EncodeToString(h.Sum(nil))
}

func (b *Bot) profileChanged() bool {
	var applied string
	ok, err := pb.GetState(b.app, stateProfileApplied, &applied)
	if err != nil || !ok {
		return true
	}
	return applied != b.profileHash()
}
