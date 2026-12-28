// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"encoding/base64"
	"os"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	// Load requires no Matrix credentials; only shape validation.
	t.Setenv("MATRIX_CRYPTO_PICKLE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Runtime.HTTPAddr != "127.0.0.1:8090" {
		t.Errorf("HTTPAddr = %q", cfg.Runtime.HTTPAddr)
	}
	if !cfg.Matrix.E2EE || !cfg.Matrix.RequireE2EE {
		t.Errorf("E2EE defaults should be enabled")
	}
	if cfg.Matrix.Invite.Space != InviteAdmin {
		t.Errorf("space invite default = %q", cfg.Matrix.Invite.Space)
	}
	if cfg.Matrix.Invite.Room != InviteAdmin {
		t.Errorf("room invite default = %q", cfg.Matrix.Invite.Room)
	}
	if cfg.Matrix.BotLocalpart != "butler" {
		t.Errorf("bot localpart default = %q", cfg.Matrix.BotLocalpart)
	}
	if cfg.Matrix.AppserviceID != "butler" {
		t.Errorf("appservice id default = %q", cfg.Matrix.AppserviceID)
	}
	if cfg.Matrix.AppserviceURL != "unix:///run/butler/appservice.sock" {
		t.Errorf("appservice URL default = %q", cfg.Matrix.AppserviceURL)
	}
	if cfg.Matrix.AppserviceEventMode != EventModeSync {
		t.Errorf("appservice event mode default = %q", cfg.Matrix.AppserviceEventMode)
	}
	if cfg.Matrix.SpaceMaxDepth != 12 {
		t.Errorf("SpaceMaxDepth = %d", cfg.Matrix.SpaceMaxDepth)
	}
	if cfg.Bot.AllowRemoteInvites {
		t.Errorf("invite defaults = remote:%t", cfg.Bot.AllowRemoteInvites)
	}
	if !cfg.Directory.Enabled || cfg.Directory.RefreshSeconds != 120 || cfg.Directory.StaleSeconds != 600 {
		t.Errorf("directory defaults = %+v", cfg.Directory)
	}
	if len(cfg.Bot.CommandPrefixes) != 2 {
		t.Errorf("prefixes = %v", cfg.Bot.CommandPrefixes)
	}
	if cfg.Matrix.ValidateForServe() == nil {
		t.Errorf("expected missing Matrix credentials to fail")
	}
}

func TestAvatarDefaultsFollowDataDir(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_CRYPTO_PICKLE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("PB_DATA_DIR", "/srv/butler-data")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Matrix.AvatarDir != "/srv/butler-data/avatar" {
		t.Errorf("AvatarDir = %q", cfg.Matrix.AvatarDir)
	}
	if cfg.Matrix.AvatarSyncInterval != 30*time.Second {
		t.Errorf("AvatarSyncInterval = %s", cfg.Matrix.AvatarSyncInterval)
	}

	t.Setenv("MATRIX_AVATAR_DIR", "/mnt/avatar")
	t.Setenv("MATRIX_AVATAR_SYNC_INTERVAL", "2m")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load override: %v", err)
	}
	if cfg.Matrix.AvatarDir != "/mnt/avatar" || cfg.Matrix.AvatarSyncInterval != 2*time.Minute {
		t.Errorf("avatar overrides = %q, %s", cfg.Matrix.AvatarDir, cfg.Matrix.AvatarSyncInterval)
	}
}

func TestLoadRejectsTooFrequentAvatarSync(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_CRYPTO_PICKLE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("MATRIX_AVATAR_SYNC_INTERVAL", "100ms")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for sub-second avatar sync interval")
	}
}

func TestLoadInvalidAppserviceEventMode(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_APPSERVICE_EVENT_MODE", "pushes")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid appservice event mode")
	}
}

func TestLoadInvalidInviteMode(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_INVITE_ROOM_MODE", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid invite mode")
	}
}

func TestLoadInvalidPickleKey(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_CRYPTO_PICKLE_KEY", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for short pickle key")
	}
}

func TestDecodeKeyAcceptsHexAndBase64(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	for name, encoded := range map[string]string{
		"base64": base64.StdEncoding.EncodeToString(raw),
		"hex":    hexEncode(raw),
	} {
		got, err := decodeKey(encoded)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(got) != string(raw) {
			t.Fatalf("%s: decoded value mismatch", name)
		}
	}
}

func TestInviteModeFor(t *testing.T) {
	m := Matrix{Invite: InvitePolicy{Space: "manual", Room: "allowlist", DM: "deny", Call: "auto_accept"}}
	cases := map[string]string{
		"space": "manual",
		"room":  "allowlist",
		"dm":    "deny",
		"call":  "auto_accept",
		"other": "allowlist",
	}
	for kind, want := range cases {
		if got := m.InviteModeFor(kind); got != want {
			t.Errorf("InviteModeFor(%q) = %q, want %q", kind, got, want)
		}
	}
}

func validMatrixConfig() Matrix {
	return Matrix{
		HomeserverURL:          "https://matrix.example.org",
		ServerName:             "example.org",
		BotLocalpart:           "butler",
		AppserviceID:           "butler",
		AppserviceRegistration: "/appservice/registration.yaml",
		AppserviceURL:          "unix:///run/butler/appservice.sock",
		DeviceID:               "BUTLER",
		PickleKey:              make([]byte, 32),
		E2EE:                   true,
	}
}

func TestValidateForServe(t *testing.T) {
	valid := validMatrixConfig()
	if err := valid.ValidateForServe(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}

	bad := valid
	bad.ServerName = ""
	if err := bad.ValidateForServe(); err == nil {
		t.Error("expected missing server name to fail")
	}

	noKey := valid
	noKey.PickleKey = nil
	if err := noKey.ValidateForServe(); err == nil {
		t.Error("expected missing pickle key to fail")
	}
	noKey.E2EE = false
	if err := noKey.ValidateForServe(); err == nil {
		t.Error("expected missing pickle key to fail even without E2EE")
	}

	unixHS := valid
	unixHS.HomeserverURL = "unix:///run/tuwunel/tuwunel.sock"
	if err := unixHS.ValidateForServe(); err != nil {
		t.Errorf("unix homeserver URL rejected: %v", err)
	}
	tlsURL := valid
	tlsURL.AppserviceURL = "https://0.0.0.0:29318"
	if err := tlsURL.ValidateForRegistration(); err == nil {
		t.Error("https appservice URL must be rejected when generating a registration")
	}
}

func TestValidateForRegistration(t *testing.T) {
	valid := validMatrixConfig()
	if err := valid.ValidateForRegistration(); err != nil {
		t.Fatalf("valid registration config rejected: %v", err)
	}
	noPath := valid
	noPath.AppserviceRegistration = ""
	if err := noPath.ValidateForRegistration(); err == nil {
		t.Error("expected missing registration path to fail")
	}
	noServer := valid
	noServer.ServerName = ""
	if err := noServer.ValidateForRegistration(); err == nil {
		t.Error("expected missing registration server name to fail")
	}
}

func TestDefaultBotLocalpartAndRegistrationIdentity(t *testing.T) {
	clearEnv(t)
	t.Setenv("MATRIX_SERVER_NAME", "example.org")
	t.Setenv("MATRIX_APPSERVICE_REGISTRATION", "/appservice/registration.yaml")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Matrix.BotLocalpart != "butler" || cfg.Matrix.ServerName != "example.org" {
		t.Fatalf("identity defaults = localpart:%q server:%q", cfg.Matrix.BotLocalpart, cfg.Matrix.ServerName)
	}
	if err := cfg.Matrix.ValidateForRegistration(); err != nil {
		t.Fatalf("default registration identity rejected: %v", err)
	}
	t.Setenv("MATRIX_BOT_LOCALPART", "concierge")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load custom localpart: %v", err)
	}
	if cfg.Matrix.BotLocalpart != "concierge" {
		t.Errorf("custom localpart = %q", cfg.Matrix.BotLocalpart)
	}
}

func TestEnvListDedupe(t *testing.T) {
	t.Setenv("MATRIX_AUTO_JOIN_ALLOWLIST", "@a:x, *:y;@a:x")
	got := envList("MATRIX_AUTO_JOIN_ALLOWLIST")
	if len(got) != 2 || got[0] != "@a:x" || got[1] != "*:y" {
		t.Fatalf("envList = %v", got)
	}
}

func TestEnvDuration(t *testing.T) {
	t.Setenv("X", "45s")
	if got := envDuration("X", time.Second); got != 45*time.Second {
		t.Fatalf("envDuration = %v", got)
	}
	t.Setenv("X", "nonsense")
	if got := envDuration("X", time.Minute); got != time.Minute {
		t.Fatalf("fallback = %v", got)
	}
}

func TestAppserviceRegistrationMode(t *testing.T) {
	clearEnv(t)
	if cfg, err := Load(); err != nil {
		t.Fatal(err)
	} else if cfg.Matrix.AppserviceRegistrationMode != 0o600 {
		t.Fatalf("default registration mode = %04o, want 0600", cfg.Matrix.AppserviceRegistrationMode)
	}
	t.Setenv("MATRIX_APPSERVICE_REGISTRATION_MODE", "0640")
	if cfg, err := Load(); err != nil {
		t.Fatal(err)
	} else if cfg.Matrix.AppserviceRegistrationMode != 0o640 {
		t.Fatalf("registration mode = %04o, want 0640", cfg.Matrix.AppserviceRegistrationMode)
	}
	t.Setenv("MATRIX_APPSERVICE_REGISTRATION_MODE", "0644")
	if _, err := Load(); err == nil {
		t.Fatal("world-readable registration mode must be rejected")
	}
}

func clearEnv(t *testing.T) {
	t.Helper()
	vars := []string{
		"MATRIX_HOMESERVER_URL", "MATRIX_SERVER_NAME", "MATRIX_BOT_LOCALPART",
		"MATRIX_APPSERVICE_ID", "MATRIX_APPSERVICE_REGISTRATION", "MATRIX_APPSERVICE_URL",
		"MATRIX_APPSERVICE_REGISTRATION_MODE", "MATRIX_APPSERVICE_SOCKET_MODE",
		"MATRIX_APPSERVICE_EVENT_MODE",
		"MATRIX_DEVICE_ID", "MATRIX_DEVICE_NAME", "MATRIX_DISPLAY_NAME", "MATRIX_PRESENCE",
		"MATRIX_PROFILE_SYNC_MODE", "MATRIX_E2EE_ENABLED", "MATRIX_E2EE_REQUIRED",
		"MATRIX_CRYPTO_PICKLE_KEY", "MATRIX_INVITE_SPACE_MODE", "MATRIX_INVITE_ROOM_MODE",
		"MATRIX_INVITE_DM_MODE", "MATRIX_INVITE_CALL_MODE", "MATRIX_AUTO_JOIN_ALLOWLIST",
		"MATRIX_AUTO_JOIN_DENYLIST", "MATRIX_ADMIN_ROOM_ID", "MATRIX_SPACE_MAX_DEPTH",
		"MATRIX_JOIN_RATE_PER_SECOND", "BOT_COMMAND_PREFIXES", "OWNER_MXIDS",
		"MATRIX_ALLOW_REMOTE_INVITES", "MATRIX_MAX_PENDING_INVITES",
		"BOT_COMMAND_USER_PER_MINUTE", "BOT_COMMAND_ROOM_PER_MINUTE",
		"DIRECTORY_ENABLED", "DIRECTORY_INCLUDE_REMOTE", "DIRECTORY_REQUIRE_JOINED",
		"DIRECTORY_SHOW_MEMBER_NAMES", "DIRECTORY_REFRESH_SECONDS", "DIRECTORY_STALE_SECONDS",
		"DIRECTORY_MAX_ENTRIES",
		"BUTLER_LOG_LEVEL", "PB_DATA_DIR", "PB_HTTP_ADDR",
	}
	for _, v := range vars {
		_ = os.Unsetenv(v)
	}
}

func hexEncode(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(data)*2)
	for _, b := range data {
		out = append(out, digits[b>>4], digits[b&0x0f])
	}
	return string(out)
}
