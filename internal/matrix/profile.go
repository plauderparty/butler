// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

const (
	stateProfileApplied = "matrix.profile.applied"
	maxAvatarBytes      = 4 << 20 // 4 MiB is the practical media repo limit for avatars
)

// applyProfile pushes display name, avatar, device name and presence to the
// homeserver according to MATRIX_PROFILE_SYNC_MODE.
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

	if err := b.cli.SetDeviceInfo(ctx, b.cli.DeviceID, &mautrix.ReqDeviceInfo{DisplayName: b.cfg.Matrix.DeviceName}); err != nil {
		b.log.Warn().Err(err).Msg("failed to set device display name")
	}

	if name := b.cfg.Matrix.DisplayName; name != "" {
		if err := b.cli.SetDisplayName(ctx, name); err != nil {
			b.log.Warn().Err(err).Msg("failed to set display name")
		}
	}

	avatar := b.cfg.Matrix.AvatarMXC
	if avatar == "" && b.cfg.Matrix.AvatarFile != "" {
		uploaded, err := b.uploadAvatar(ctx, b.cfg.Matrix.AvatarFile)
		if err != nil {
			b.log.Warn().Err(err).Msg("failed to upload avatar")
		} else {
			avatar = uploaded
		}
	}
	if avatar != "" {
		uri, err := id.ContentURIString(avatar).Parse()
		if err != nil {
			b.log.Warn().Err(err).Str("avatar", avatar).Msg("invalid avatar mxc URI")
		} else if err := b.cli.SetAvatarURL(ctx, uri); err != nil {
			b.log.Warn().Err(err).Msg("failed to set avatar")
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

func (b *Bot) uploadAvatar(ctx context.Context, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat avatar: %w", err)
	}
	if info.Size() > maxAvatarBytes {
		return "", fmt.Errorf("avatar is %d bytes, limit is %d", info.Size(), maxAvatarBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read avatar: %w", err)
	}
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	resp, err := b.cli.UploadBytesWithName(ctx, data, contentType, filepath.Base(path))
	if err != nil {
		return "", fmt.Errorf("upload avatar: %w", err)
	}
	return resp.ContentURI.String(), nil
}

func (b *Bot) profileHash() string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s|%s|%s", b.cfg.Matrix.DisplayName, b.cfg.Matrix.AvatarFile, b.cfg.Matrix.AvatarMXC, b.cfg.Matrix.DeviceName)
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
