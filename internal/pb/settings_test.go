// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"testing"

	"github.com/plauderparty/butler/internal/config"
)

func TestDefaultSettingsValidate(t *testing.T) {
	cfg := &config.Config{}
	cfg.Bot.CommandUserPerMinute = 30
	cfg.Bot.CommandRoomPerMinute = 60
	cfg.Bot.MaxPendingInvites = 25
	cfg.Bot.RequireAdminInvites = true
	cfg.Directory.Enabled = true
	cfg.Directory.RefreshSeconds = 120
	cfg.Directory.StaleSeconds = 600
	cfg.Directory.MaxEntries = 500
	s := DefaultSettings(cfg)
	if err := s.Validate(); err != nil {
		t.Fatalf("defaults are invalid: %v", err)
	}
}

func TestSettingsValidationRejectsUnsafeValues(t *testing.T) {
	s := DefaultSettings(nil)
	s.InviteRoomMode = "anything"
	if err := s.Validate(); err == nil {
		t.Fatal("invalid invite mode accepted")
	}
	s = DefaultSettings(nil)
	s.DirectoryStaleSeconds = 1
	if err := s.Validate(); err == nil {
		t.Fatal("stale threshold below refresh accepted")
	}
}
