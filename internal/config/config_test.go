// SPDX-License-Identifier: GPL-3.0-or-later

package config

import "testing"

func TestDefaultsDisableOptionalFeatures(t *testing.T) {
	cfg := Defaults()
	if cfg.Directory.Enabled {
		t.Fatal("public directory must default to off")
	}
}

func TestLoadRejectsInvalidEventMode(t *testing.T) {
	t.Setenv("MATRIX_APPSERVICE_EVENT_MODE", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid event mode error")
	}
}

func TestLoadParsesDirectorySwitch(t *testing.T) {
	t.Setenv("PUBLIC_DIRECTORY_ENABLED", "true")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Directory.Enabled {
		t.Fatal("directory switch not parsed")
	}
}

func TestLoadRejectsMalformedScalarValues(t *testing.T) {
	for key, value := range map[string]string{
		"PUBLIC_DIRECTORY_ENABLED":    "sometimes",
		"RETENTION_INBOX_DAYS":        "many",
		"MATRIX_JOIN_RATE_PER_SECOND": "fast",
		"MATRIX_AVATAR_SYNC_INTERVAL": "later",
		"MATRIX_SPACE_MAX_DEPTH":      "deep",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected %s=%q to fail validation", key, value)
			}
		})
	}
}
