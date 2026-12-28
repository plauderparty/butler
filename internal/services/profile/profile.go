// SPDX-License-Identifier: GPL-3.0-or-later

// Package profile is a modular framework service that applies display name,
// device name and presence. It participates in bot connection hooks and is
// independent of Matrix transport/runtime internals.
package profile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

const stateProfileApplied = "matrix.profile.applied"

type Service struct {
	bot *matrix.Bot
}

func New(bot *matrix.Bot) *Service { return &Service{bot: bot} }

// Apply pushes the configured profile according to MATRIX_PROFILE_SYNC_MODE.
func (s *Service) Apply(ctx context.Context) error {
	cfg := s.bot.Config()
	cli := s.bot.Client()
	if cli == nil {
		return fmt.Errorf("matrix client is not connected")
	}
	mode := cfg.Matrix.ProfileSyncMode
	if mode == config.ProfileSyncOff {
		return s.setPresence(ctx, cli)
	}
	if mode == config.ProfileSyncOnce && !s.changed(cfg) {
		return s.setPresence(ctx, cli)
	}
	log := s.bot.Log()
	updated := true
	if cli.DeviceID != "" {
		if err := cli.SetDeviceInfo(ctx, cli.DeviceID, &mautrix.ReqDeviceInfo{DisplayName: cfg.Matrix.DeviceName}); err != nil {
			updated = false
			log.Warn().Err(err).Msg("failed to set device display name")
		}
	}
	if name := cfg.Matrix.DisplayName; name != "" {
		if err := cli.SetDisplayName(ctx, name); err != nil {
			updated = false
			log.Warn().Err(err).Msg("failed to set display name")
		}
	}
	if mode == config.ProfileSyncOnce && updated {
		if err := pb.SetState(s.bot.App(), stateProfileApplied, s.hash(cfg)); err != nil {
			log.Warn().Err(err).Msg("failed to persist applied profile state")
		}
	}
	return s.setPresence(ctx, cli)
}

func (s *Service) setPresence(ctx context.Context, cli *mautrix.Client) error {
	presence := event.PresenceOnline
	switch s.bot.Config().Matrix.Presence {
	case config.PresenceOffline:
		presence = event.PresenceOffline
	case config.PresenceUnavailable:
		presence = event.PresenceUnavailable
	}
	if err := cli.SetPresence(ctx, mautrix.ReqPresence{Presence: presence, StatusMsg: s.bot.Config().Matrix.StatusMsg}); err != nil {
		return fmt.Errorf("set presence: %w", err)
	}
	return nil
}

func (s *Service) hash(cfg *config.Config) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s", cfg.Matrix.DisplayName, cfg.Matrix.DeviceName)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Service) changed(cfg *config.Config) bool {
	var applied string
	ok, err := pb.GetState(s.bot.App(), stateProfileApplied, &applied)
	if err != nil || !ok {
		return true
	}
	return applied != s.hash(cfg)
}
