// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"testing"

	"github.com/plauderparty/butler/internal/config"
)

func TestDefaultSettingsValidate(t *testing.T) {
	s := DefaultSettings(config.Defaults())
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
