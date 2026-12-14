// SPDX-License-Identifier: GPL-3.0-or-later

// Package config loads and validates all runtime configuration from the
// environment. Secrets are never persisted by this package.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Presence values accepted by the Matrix client-server API.
const (
	PresenceOnline      = "online"
	PresenceOffline     = "offline"
	PresenceUnavailable = "unavailable"
)

// Profile sync modes.
const (
	ProfileSyncEnv  = "env"
	ProfileSyncOnce = "once"
	ProfileSyncOff  = "off"
)

// Invite policy modes.
const (
	InviteAutoAccept = "auto_accept"
	InviteAllowlist  = "allowlist"
	InviteManual     = "manual"
	InviteDeny       = "deny"
)

// InvitePolicy controls how the bot reacts to an invitation of a given kind.
type InvitePolicy struct {
	Space string
	Room  string
	DM    string
	Call  string
}

// Runtime holds process-level settings.
type Runtime struct {
	Env         string
	LogLevel    string
	DataDir     string
	HTTPAddr    string
	PublicDir   string
	SettingsKey string
}

// Retention controls how long operational history is kept.
type Retention struct {
	InboxDays int
	AuditDays int
}

// Matrix holds every Matrix-related setting.
type Matrix struct {
	HomeserverURL string
	UserID        string
	AccessToken   string
	Password      string

	DeviceID   string
	DeviceName string

	DisplayName string
	AvatarFile  string
	AvatarMXC   string

	Presence        string
	StatusMsg       string
	ProfileSyncMode string

	E2EE        bool
	RequireE2EE bool
	PickleKey   []byte

	Invite        InvitePolicy
	Allowlist     []string
	Denylist      []string
	AdminRoomID   string
	AutoRejoin    bool
	FollowUpgrade bool
	LeaveChildren bool

	SpaceMaxDepth     int
	JoinRatePerSecond float64
	SyncTimeout       time.Duration
}

// Bot holds butler behaviour that is not Matrix-specific.
type Bot struct {
	CommandPrefixes      []string
	OwnerMXIDs           []string
	RequireAdminInvites  bool
	AllowRemoteInvites   bool
	MaxPendingInvites    int
	CommandUserPerMinute int
	CommandRoomPerMinute int
}

// Directory holds public website directory defaults.
type Directory struct {
	Enabled         bool
	IncludeRemote   bool
	RequireJoined   bool
	ShowMemberNames bool
	RefreshSeconds  int
	StaleSeconds    int
	MaxEntries      int
}

// Config is the fully resolved runtime configuration.
type Config struct {
	Runtime   Runtime
	Retention Retention
	Matrix    Matrix
	Bot       Bot
	Directory Directory
}

// Load reads the environment and validates everything that can be validated
// without contacting the homeserver.
func Load() (*Config, error) {
	cfg := &Config{
		Runtime: Runtime{
			Env:         envString("BUTLER_ENV", "production"),
			LogLevel:    strings.ToLower(envString("BUTLER_LOG_LEVEL", "info")),
			DataDir:     envString("PB_DATA_DIR", "./pb_data"),
			HTTPAddr:    envString("PB_HTTP_ADDR", "127.0.0.1:8090"),
			PublicDir:   envString("PB_PUBLIC_DIR", ""),
			SettingsKey: os.Getenv("PB_SETTINGS_ENCRYPTION_ENV"),
		},
		Retention: Retention{
			InboxDays: envInt("RETENTION_INBOX_DAYS", 14),
			AuditDays: envInt("RETENTION_AUDIT_DAYS", 180),
		},
		Matrix: Matrix{
			HomeserverURL: strings.TrimRight(envString("MATRIX_HOMESERVER_URL", ""), "/"),
			UserID:        envString("MATRIX_USER_ID", ""),
			AccessToken:   envString("MATRIX_ACCESS_TOKEN", ""),
			Password:      os.Getenv("MATRIX_PASSWORD"),

			DeviceID:   envString("MATRIX_DEVICE_ID", "BUTLER"),
			DeviceName: envString("MATRIX_DEVICE_NAME", "Butler"),

			DisplayName: envString("MATRIX_DISPLAY_NAME", "Butler"),
			AvatarFile:  envString("MATRIX_AVATAR_FILE", ""),
			AvatarMXC:   envString("MATRIX_AVATAR_MXC", ""),

			Presence:        strings.ToLower(envString("MATRIX_PRESENCE", PresenceOnline)),
			StatusMsg:       envString("MATRIX_STATUS_MSG", ""),
			ProfileSyncMode: strings.ToLower(envString("MATRIX_PROFILE_SYNC_MODE", ProfileSyncEnv)),

			E2EE:        envBool("MATRIX_E2EE_ENABLED", true),
			RequireE2EE: envBool("MATRIX_E2EE_REQUIRED", true),

			Invite: InvitePolicy{
				Space: strings.ToLower(envString("MATRIX_INVITE_SPACE_MODE", InviteManual)),
				Room:  strings.ToLower(envString("MATRIX_INVITE_ROOM_MODE", InviteAllowlist)),
				DM:    strings.ToLower(envString("MATRIX_INVITE_DM_MODE", InviteAllowlist)),
				Call:  strings.ToLower(envString("MATRIX_INVITE_CALL_MODE", InviteAllowlist)),
			},
			Allowlist:     envList("MATRIX_AUTO_JOIN_ALLOWLIST"),
			Denylist:      envList("MATRIX_AUTO_JOIN_DENYLIST"),
			AdminRoomID:   envString("MATRIX_ADMIN_ROOM_ID", ""),
			AutoRejoin:    envBool("MATRIX_AUTO_REJOIN", true),
			FollowUpgrade: envBool("MATRIX_FOLLOW_UPGRADES", true),
			LeaveChildren: envBool("MATRIX_LEAVE_CHILDREN_ON_SPACE_LEAVE", false),

			SpaceMaxDepth:     envInt("MATRIX_SPACE_MAX_DEPTH", 12),
			JoinRatePerSecond: envFloat("MATRIX_JOIN_RATE_PER_SECOND", 1.0),
			SyncTimeout:       envDuration("MATRIX_SYNC_TIMEOUT", 90*time.Second),
		},
		Bot: Bot{
			CommandPrefixes:      envList("BOT_COMMAND_PREFIXES"),
			OwnerMXIDs:           envList("OWNER_MXIDS"),
			RequireAdminInvites:  envBool("MATRIX_REQUIRE_ADMIN_INVITES", true),
			AllowRemoteInvites:   envBool("MATRIX_ALLOW_REMOTE_INVITES", false),
			MaxPendingInvites:    envInt("MATRIX_MAX_PENDING_INVITES", 25),
			CommandUserPerMinute: envInt("BOT_COMMAND_USER_PER_MINUTE", 30),
			CommandRoomPerMinute: envInt("BOT_COMMAND_ROOM_PER_MINUTE", 60),
		},
		Directory: Directory{
			Enabled:         envBool("DIRECTORY_ENABLED", true),
			IncludeRemote:   envBool("DIRECTORY_INCLUDE_REMOTE", false),
			RequireJoined:   envBool("DIRECTORY_REQUIRE_JOINED", false),
			ShowMemberNames: envBool("DIRECTORY_SHOW_MEMBER_NAMES", false),
			RefreshSeconds:  envInt("DIRECTORY_REFRESH_SECONDS", 120),
			StaleSeconds:    envInt("DIRECTORY_STALE_SECONDS", 600),
			MaxEntries:      envInt("DIRECTORY_MAX_ENTRIES", 500),
		},
	}

	if len(cfg.Bot.CommandPrefixes) == 0 {
		cfg.Bot.CommandPrefixes = []string{"!", "/"}
	}

	if raw := os.Getenv("MATRIX_CRYPTO_PICKLE_KEY"); raw != "" {
		key, err := decodeKey(raw)
		if err != nil {
			return nil, fmt.Errorf("MATRIX_CRYPTO_PICKLE_KEY: %w", err)
		}
		cfg.Matrix.PickleKey = key
	}

	if err := cfg.Runtime.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Retention.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Bot.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Directory.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Matrix.validateShape(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ValidateForServe performs the checks that only matter when the bot actually
// connects to a homeserver.
func (m *Matrix) ValidateForServe() error {
	if m.HomeserverURL == "" {
		return errors.New("MATRIX_HOMESERVER_URL is required")
	}
	u, err := url.Parse(m.HomeserverURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("MATRIX_HOMESERVER_URL is not a valid URL: %q", m.HomeserverURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("MATRIX_HOMESERVER_URL must use http or https, got %q", u.Scheme)
	}
	if m.UserID == "" {
		return errors.New("MATRIX_USER_ID is required")
	}
	if err := validateMXID(m.UserID); err != nil {
		return fmt.Errorf("MATRIX_USER_ID: %w", err)
	}
	if m.AccessToken == "" && m.Password == "" {
		return errors.New("either MATRIX_ACCESS_TOKEN or MATRIX_PASSWORD is required (run `butler login` to create a dedicated device)")
	}
	if m.E2EE {
		if m.DeviceID == "" {
			return errors.New("MATRIX_DEVICE_ID is required when E2EE is enabled")
		}
		if len(m.PickleKey) == 0 {
			return errors.New("MATRIX_CRYPTO_PICKLE_KEY is required when E2EE is enabled (generate one with: openssl rand -base64 32)")
		}
	} else if m.RequireE2EE {
		return errors.New("MATRIX_E2EE_REQUIRED is set but MATRIX_E2EE_ENABLED is false")
	}
	return nil
}

func (r *Runtime) validate() error {
	switch r.LogLevel {
	case "trace", "debug", "info", "warn", "error", "fatal", "panic", "disabled":
	default:
		return fmt.Errorf("BUTLER_LOG_LEVEL must be one of trace|debug|info|warn|error, got %q", r.LogLevel)
	}
	if r.DataDir == "" {
		return errors.New("PB_DATA_DIR must not be empty")
	}
	if r.HTTPAddr == "" {
		return errors.New("PB_HTTP_ADDR must not be empty")
	}
	return nil
}

func (r *Retention) validate() error {
	if r.InboxDays < 0 {
		return errors.New("RETENTION_INBOX_DAYS must be >= 0")
	}
	if r.AuditDays < 0 {
		return errors.New("RETENTION_AUDIT_DAYS must be >= 0")
	}
	return nil
}

func (b *Bot) validate() error {
	for _, p := range b.CommandPrefixes {
		if p == "" {
			return errors.New("BOT_COMMAND_PREFIXES must not contain empty entries")
		}
	}
	for _, mxid := range b.OwnerMXIDs {
		if err := validateMXID(mxid); err != nil {
			return fmt.Errorf("OWNER_MXIDS: %w", err)
		}
	}
	if b.MaxPendingInvites < 1 || b.MaxPendingInvites > 1000 {
		return errors.New("MATRIX_MAX_PENDING_INVITES must be between 1 and 1000")
	}
	if b.CommandUserPerMinute < 1 || b.CommandRoomPerMinute < 1 {
		return errors.New("command rate limits must be positive")
	}
	return nil
}

func (d *Directory) validate() error {
	if d.RefreshSeconds < 10 || d.RefreshSeconds > 86400 {
		return errors.New("DIRECTORY_REFRESH_SECONDS must be between 10 and 86400")
	}
	if d.StaleSeconds < d.RefreshSeconds {
		return errors.New("DIRECTORY_STALE_SECONDS must be >= DIRECTORY_REFRESH_SECONDS")
	}
	if d.MaxEntries < 1 || d.MaxEntries > 10000 {
		return errors.New("DIRECTORY_MAX_ENTRIES must be between 1 and 10000")
	}
	return nil
}

func (m *Matrix) validateShape() error {
	switch m.Presence {
	case PresenceOnline, PresenceOffline, PresenceUnavailable:
	default:
		return fmt.Errorf("MATRIX_PRESENCE must be one of online|offline|unavailable, got %q", m.Presence)
	}
	switch m.ProfileSyncMode {
	case ProfileSyncEnv, ProfileSyncOnce, ProfileSyncOff:
	default:
		return fmt.Errorf("MATRIX_PROFILE_SYNC_MODE must be one of env|once|off, got %q", m.ProfileSyncMode)
	}
	for name, mode := range map[string]string{
		"MATRIX_INVITE_SPACE_MODE": m.Invite.Space,
		"MATRIX_INVITE_ROOM_MODE":  m.Invite.Room,
		"MATRIX_INVITE_DM_MODE":    m.Invite.DM,
		"MATRIX_INVITE_CALL_MODE":  m.Invite.Call,
	} {
		switch mode {
		case InviteAutoAccept, InviteAllowlist, InviteManual, InviteDeny:
		default:
			return fmt.Errorf("%s must be one of auto_accept|allowlist|manual|deny, got %q", name, mode)
		}
	}
	if m.SpaceMaxDepth < 1 || m.SpaceMaxDepth > 64 {
		return fmt.Errorf("MATRIX_SPACE_MAX_DEPTH must be between 1 and 64, got %d", m.SpaceMaxDepth)
	}
	if m.JoinRatePerSecond <= 0 {
		return fmt.Errorf("MATRIX_JOIN_RATE_PER_SECOND must be > 0, got %v", m.JoinRatePerSecond)
	}
	if m.AdminRoomID != "" && !strings.HasPrefix(m.AdminRoomID, "!") {
		return fmt.Errorf("MATRIX_ADMIN_ROOM_ID must be a room ID starting with '!', got %q", m.AdminRoomID)
	}
	if m.AvatarMXC != "" && !strings.HasPrefix(m.AvatarMXC, "mxc://") {
		return fmt.Errorf("MATRIX_AVATAR_MXC must start with mxc://, got %q", m.AvatarMXC)
	}
	return nil
}

// InviteModeFor returns the configured invite policy for a room kind.
func (m *Matrix) InviteModeFor(kind string) string {
	switch kind {
	case "space":
		return m.Invite.Space
	case "dm":
		return m.Invite.DM
	case "call":
		return m.Invite.Call
	default:
		return m.Invite.Room
	}
}

func validateMXID(mxid string) error {
	if !strings.HasPrefix(mxid, "@") {
		return fmt.Errorf("must start with '@': %q", mxid)
	}
	idx := strings.Index(mxid, ":")
	if idx < 2 || idx == len(mxid)-1 {
		return fmt.Errorf("must look like @localpart:server: %q", mxid)
	}
	return nil
}

// decodeKey accepts base64 (standard or raw) or hex and requires 32 bytes.
func decodeKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("must be 32 bytes encoded as base64 or hex (generate one with: openssl rand -base64 32)")
}

func envString(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(key string, def bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	i, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return i
}

func envFloat(key string, def float64) float64 {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return def
	}
	return f
}

func envDuration(key string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return d
}

// envList accepts comma or whitespace separated values and de-duplicates them
// while preserving order.
func envList(key string) []string {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == ' ' || r == '\t'
	})
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}
