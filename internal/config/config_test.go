// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"strings"
	"testing"
	"time"
)

func TestDefaultsDisableOptionalFeatures(t *testing.T) {
	cfg := Defaults()
	if cfg.Directory.Enabled {
		t.Fatal("public directory must default to off")
	}
}

func TestDirectoryCacheDefaultsToOneMinute(t *testing.T) {
	cfg := Defaults()
	if cfg.Directory.RefreshSeconds != 60 || cfg.Directory.StaleSeconds != 60 {
		t.Fatalf("directory cache = %ds refresh, %ds stale; want 60s each", cfg.Directory.RefreshSeconds, cfg.Directory.StaleSeconds)
	}
	if ValidDirectoryRefreshSeconds(61) || ValidDirectoryStaleSeconds(61, 60) {
		t.Fatal("directory cache accepted a lifetime above one minute")
	}
}

func TestLoadRejectsInvalidEventMode(t *testing.T) {
	t.Setenv("MATRIX_APPSERVICE_EVENT_MODE", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid event mode error")
	}
}

func TestLoadDirectoryStaleErrorReportsBothBounds(t *testing.T) {
	t.Setenv("PUBLIC_DIRECTORY_REFRESH_SECONDS", "30")
	t.Setenv("PUBLIC_DIRECTORY_STALE_SECONDS", "120")
	_, err := Load()
	if err == nil {
		t.Fatal("expected stale directory lifetime above one minute to fail")
	}
	if !strings.Contains(err.Error(), "between PUBLIC_DIRECTORY_REFRESH_SECONDS (30) and 60") {
		t.Fatalf("error = %q, want both configured lower bound and maximum", err)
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
		"RETENTION_HOURS":             "many",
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

func TestLoadParsesVoiceRoomInviteLimit(t *testing.T) {
	t.Setenv("VOICE_ROOMS_MAX_INVITES", "25")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VoiceRooms.MaxInvites != 25 {
		t.Fatalf("max invites = %d, want 25", cfg.VoiceRooms.MaxInvites)
	}
	if def := Defaults(); def.VoiceRooms.MaxInvites != 12 {
		t.Fatalf("default max invites = %d, want 12", def.VoiceRooms.MaxInvites)
	}
	for _, value := range []string{"-1", "1001", "many"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("VOICE_ROOMS_MAX_INVITES", value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected VOICE_ROOMS_MAX_INVITES=%q to fail validation", value)
			}
		})
	}
}

func TestDefaultsDisableAssistant(t *testing.T) {
	cfg := Defaults()
	if cfg.Assistant.Enabled {
		t.Fatal("assistant must default to off")
	}
	if cfg.Assistant.Timeout != 60*time.Second {
		t.Fatalf("assistant timeout = %s, want 60s", cfg.Assistant.Timeout)
	}
	if cfg.Assistant.MaxTokens != 128 {
		t.Fatalf("assistant max tokens = %d, want 128", cfg.Assistant.MaxTokens)
	}
	if cfg.Assistant.ContextTokens != 16384 {
		t.Fatalf("assistant context tokens = %d, want 16384", cfg.Assistant.ContextTokens)
	}
}

func TestLoadRejectsInvalidProtectedUsersAndAssistantContext(t *testing.T) {
	t.Setenv("MATRIX_PROTECTED_USERS", "not-an-mxid")
	if _, err := Load(); err == nil {
		t.Fatal("accepted invalid protected user MXID")
	}
	t.Setenv("MATRIX_PROTECTED_USERS", "@admin:test")
	t.Setenv("AI_CHAT_CONTEXT_TOKENS", "600")
	t.Setenv("AI_CHAT_MAX_TOKENS", "512")
	if _, err := Load(); err == nil {
		t.Fatal("accepted context without prompt headroom")
	}
}

func TestLoadParsesAssistantSettings(t *testing.T) {
	t.Setenv("AI_CHAT_ENABLED", "true")
	t.Setenv("AI_CHAT_URL", "http://model.internal:8080/")
	t.Setenv("AI_CHAT_TIMEOUT", "45s")
	t.Setenv("AI_CHAT_MAX_TOKENS", "96")
	t.Setenv("AI_CHAT_CONTEXT_TOKENS", "2048")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Assistant.Enabled || cfg.Assistant.BaseURL != "http://model.internal:8080" ||
		cfg.Assistant.Timeout != 45*time.Second || cfg.Assistant.MaxTokens != 96 ||
		cfg.Assistant.ContextTokens != 2048 {
		t.Fatalf("assistant config = %+v", cfg.Assistant)
	}
}

func TestLoadRejectsInvalidAssistantSettings(t *testing.T) {
	for key, value := range map[string]string{
		"AI_CHAT_URL":            "http://user:secret@model:8080/v1",
		"AI_CHAT_TIMEOUT":        "0s",
		"AI_CHAT_MAX_TOKENS":     "1000",
		"AI_CHAT_CONTEXT_TOKENS": "100",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected %s=%q to fail validation", key, value)
			}
		})
	}
}
