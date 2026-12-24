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
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/plauderparty/butler/internal/appservice"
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

// Appservice event transport modes.
const (
	EventModeSync         = "sync"
	EventModeTransactions = "transactions"
)

const (
	defaultDataDir            = "./pb_data"
	defaultAvatarSyncInterval = 30 * time.Second
)

func defaultAvatarDir(dataDir string) string {
	return filepath.Join(dataDir, "avatar")
}

// Invite policy modes.
const (
	InviteAutoAccept = "auto_accept"
	InviteAllowlist  = "allowlist"
	InviteAdmin      = "admin"
	InviteManual     = "manual"
	InviteDeny       = "deny"
)

// ValidInviteMode reports whether mode is a supported invite policy. It is
// shared by env validation and PocketBase settings validation.
func ValidInviteMode(mode string) bool {
	switch mode {
	case InviteAutoAccept, InviteAllowlist, InviteAdmin, InviteManual, InviteDeny:
		return true
	default:
		return false
	}
}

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
	ServerName    string
	UserID        string
	BotLocalpart  string

	AppserviceID           string
	AppserviceRegistration string
	AppserviceListen       string
	AppserviceSocketMode   os.FileMode
	AppserviceEventMode    string

	DeviceID   string
	DeviceName string

	DisplayName        string
	AvatarDir          string
	AvatarSyncInterval time.Duration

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

// Defaults returns the documented defaults without reading the environment.
// It is the single source of truth for both env loading and PocketBase seeds.
func Defaults() *Config {
	return &Config{
		Runtime: Runtime{
			Env:      "production",
			LogLevel: "info",
			DataDir:  defaultDataDir,
			HTTPAddr: "127.0.0.1:8090",
		},
		Retention: Retention{
			InboxDays: 14,
			AuditDays: 180,
		},
		Matrix: Matrix{
			BotLocalpart:         "butler",
			AppserviceID:         "butler",
			AppserviceListen:     "unix:///run/butler/appservice.sock",
			AppserviceSocketMode: 0o660,
			AppserviceEventMode:  EventModeSync,
			DeviceID:             "BUTLER",
			DeviceName:           "Butler",
			DisplayName:          "Butler",
			AvatarDir:            defaultAvatarDir(defaultDataDir),
			AvatarSyncInterval:   defaultAvatarSyncInterval,
			Presence:             PresenceOnline,
			ProfileSyncMode:      ProfileSyncEnv,
			E2EE:                 true,
			RequireE2EE:          true,
			Invite: InvitePolicy{
				Space: InviteAdmin,
				Room:  InviteAdmin,
				DM:    InviteAllowlist,
				Call:  InviteAdmin,
			},
			AutoRejoin:        true,
			FollowUpgrade:     true,
			SpaceMaxDepth:     12,
			JoinRatePerSecond: 1.0,
			SyncTimeout:       90 * time.Second,
		},
		Bot: Bot{
			CommandPrefixes:      []string{"!", "/"},
			RequireAdminInvites:  true,
			MaxPendingInvites:    25,
			CommandUserPerMinute: 30,
			CommandRoomPerMinute: 60,
		},
		Directory: Directory{
			Enabled:        true,
			RefreshSeconds: 120,
			StaleSeconds:   600,
			MaxEntries:     500,
		},
	}
}

// Load reads the environment and validates everything that can be validated
// without contacting the homeserver. Defaults() is the single default source.
func Load() (*Config, error) {
	cfg := Defaults()
	cfg.Runtime.Env = envString("BUTLER_ENV", cfg.Runtime.Env)
	cfg.Runtime.LogLevel = strings.ToLower(envString("BUTLER_LOG_LEVEL", cfg.Runtime.LogLevel))
	cfg.Runtime.DataDir = envString("PB_DATA_DIR", cfg.Runtime.DataDir)
	cfg.Runtime.HTTPAddr = envString("PB_HTTP_ADDR", cfg.Runtime.HTTPAddr)
	cfg.Runtime.SettingsKey = os.Getenv("PB_SETTINGS_ENCRYPTION_ENV")
	cfg.Retention.InboxDays = envInt("RETENTION_INBOX_DAYS", cfg.Retention.InboxDays)
	cfg.Retention.AuditDays = envInt("RETENTION_AUDIT_DAYS", cfg.Retention.AuditDays)

	cfg.Matrix.HomeserverURL = strings.TrimRight(envString("MATRIX_HOMESERVER_URL", cfg.Matrix.HomeserverURL), "/")
	cfg.Matrix.ServerName = strings.TrimSpace(envString("MATRIX_SERVER_NAME", cfg.Matrix.ServerName))
	userIDOverride := envString("MATRIX_USER_ID", "")
	localpartOverride := strings.ToLower(envString("MATRIX_BOT_LOCALPART", ""))
	if localpartOverride != "" {
		cfg.Matrix.BotLocalpart = localpartOverride
	}
	if userIDOverride != "" {
		cfg.Matrix.UserID = userIDOverride
		if localpartOverride == "" {
			if localpart, _, splitErr := splitMXID(userIDOverride); splitErr == nil {
				cfg.Matrix.BotLocalpart = localpart
			}
		}
	}
	cfg.Matrix.AppserviceID = envString("MATRIX_APPSERVICE_ID", cfg.Matrix.AppserviceID)
	cfg.Matrix.AppserviceRegistration = envString("MATRIX_APPSERVICE_REGISTRATION", cfg.Matrix.AppserviceRegistration)
	cfg.Matrix.AppserviceListen = envString("MATRIX_APPSERVICE_LISTEN", cfg.Matrix.AppserviceListen)
	cfg.Matrix.AppserviceEventMode = strings.ToLower(envString("MATRIX_APPSERVICE_EVENT_MODE", cfg.Matrix.AppserviceEventMode))
	if raw := envString("MATRIX_APPSERVICE_SOCKET_MODE", ""); raw != "" {
		mode, err := strconv.ParseUint(raw, 8, 32)
		if err != nil || mode < 0o600 || mode > 0o777 {
			return nil, fmt.Errorf("MATRIX_APPSERVICE_SOCKET_MODE must be an octal permission mode between 0600 and 0777, got %q", raw)
		}
		cfg.Matrix.AppserviceSocketMode = os.FileMode(mode)
	}
	if cfg.Matrix.UserID == "" && cfg.Matrix.ServerName != "" {
		cfg.Matrix.UserID = "@" + cfg.Matrix.BotLocalpart + ":" + cfg.Matrix.ServerName
	}
	if cfg.Matrix.ServerName == "" && cfg.Matrix.UserID != "" {
		if idx := strings.LastIndex(cfg.Matrix.UserID, ":"); idx > 0 && idx < len(cfg.Matrix.UserID)-1 {
			cfg.Matrix.ServerName = cfg.Matrix.UserID[idx+1:]
		}
	}
	cfg.Matrix.DeviceID = envString("MATRIX_DEVICE_ID", cfg.Matrix.DeviceID)
	cfg.Matrix.DeviceName = envString("MATRIX_DEVICE_NAME", cfg.Matrix.DeviceName)
	cfg.Matrix.DisplayName = envString("MATRIX_DISPLAY_NAME", cfg.Matrix.DisplayName)
	cfg.Matrix.AvatarDir = defaultAvatarDir(cfg.Runtime.DataDir)
	if dir := strings.TrimSpace(os.Getenv("MATRIX_AVATAR_DIR")); dir != "" {
		cfg.Matrix.AvatarDir = dir
	}
	cfg.Matrix.AvatarSyncInterval = envDuration("MATRIX_AVATAR_SYNC_INTERVAL", cfg.Matrix.AvatarSyncInterval)
	cfg.Matrix.Presence = strings.ToLower(envString("MATRIX_PRESENCE", cfg.Matrix.Presence))
	cfg.Matrix.StatusMsg = envString("MATRIX_STATUS_MSG", cfg.Matrix.StatusMsg)
	cfg.Matrix.ProfileSyncMode = strings.ToLower(envString("MATRIX_PROFILE_SYNC_MODE", cfg.Matrix.ProfileSyncMode))
	cfg.Matrix.E2EE = envBool("MATRIX_E2EE_ENABLED", cfg.Matrix.E2EE)
	cfg.Matrix.RequireE2EE = envBool("MATRIX_E2EE_REQUIRED", cfg.Matrix.RequireE2EE)
	cfg.Matrix.Invite.Space = strings.ToLower(envString("MATRIX_INVITE_SPACE_MODE", cfg.Matrix.Invite.Space))
	cfg.Matrix.Invite.Room = strings.ToLower(envString("MATRIX_INVITE_ROOM_MODE", cfg.Matrix.Invite.Room))
	cfg.Matrix.Invite.DM = strings.ToLower(envString("MATRIX_INVITE_DM_MODE", cfg.Matrix.Invite.DM))
	cfg.Matrix.Invite.Call = strings.ToLower(envString("MATRIX_INVITE_CALL_MODE", cfg.Matrix.Invite.Call))
	cfg.Matrix.Allowlist = envList("MATRIX_AUTO_JOIN_ALLOWLIST")
	cfg.Matrix.Denylist = envList("MATRIX_AUTO_JOIN_DENYLIST")
	cfg.Matrix.AdminRoomID = envString("MATRIX_ADMIN_ROOM_ID", cfg.Matrix.AdminRoomID)
	cfg.Matrix.AutoRejoin = envBool("MATRIX_AUTO_REJOIN", cfg.Matrix.AutoRejoin)
	cfg.Matrix.FollowUpgrade = envBool("MATRIX_FOLLOW_UPGRADES", cfg.Matrix.FollowUpgrade)
	cfg.Matrix.LeaveChildren = envBool("MATRIX_LEAVE_CHILDREN_ON_SPACE_LEAVE", cfg.Matrix.LeaveChildren)
	cfg.Matrix.SpaceMaxDepth = envInt("MATRIX_SPACE_MAX_DEPTH", cfg.Matrix.SpaceMaxDepth)
	cfg.Matrix.JoinRatePerSecond = envFloat("MATRIX_JOIN_RATE_PER_SECOND", cfg.Matrix.JoinRatePerSecond)
	cfg.Matrix.SyncTimeout = envDuration("MATRIX_SYNC_TIMEOUT", cfg.Matrix.SyncTimeout)

	if prefixes := envList("BOT_COMMAND_PREFIXES"); len(prefixes) > 0 {
		cfg.Bot.CommandPrefixes = prefixes
	}
	cfg.Bot.OwnerMXIDs = envList("OWNER_MXIDS")
	cfg.Bot.RequireAdminInvites = envBool("MATRIX_REQUIRE_ADMIN_INVITES", cfg.Bot.RequireAdminInvites)
	cfg.Bot.AllowRemoteInvites = envBool("MATRIX_ALLOW_REMOTE_INVITES", cfg.Bot.AllowRemoteInvites)
	cfg.Bot.MaxPendingInvites = envInt("MATRIX_MAX_PENDING_INVITES", cfg.Bot.MaxPendingInvites)
	cfg.Bot.CommandUserPerMinute = envInt("BOT_COMMAND_USER_PER_MINUTE", cfg.Bot.CommandUserPerMinute)
	cfg.Bot.CommandRoomPerMinute = envInt("BOT_COMMAND_ROOM_PER_MINUTE", cfg.Bot.CommandRoomPerMinute)

	cfg.Directory.Enabled = envBool("DIRECTORY_ENABLED", cfg.Directory.Enabled)
	cfg.Directory.IncludeRemote = envBool("DIRECTORY_INCLUDE_REMOTE", cfg.Directory.IncludeRemote)
	cfg.Directory.RequireJoined = envBool("DIRECTORY_REQUIRE_JOINED", cfg.Directory.RequireJoined)
	cfg.Directory.ShowMemberNames = envBool("DIRECTORY_SHOW_MEMBER_NAMES", cfg.Directory.ShowMemberNames)
	cfg.Directory.RefreshSeconds = envInt("DIRECTORY_REFRESH_SECONDS", cfg.Directory.RefreshSeconds)
	cfg.Directory.StaleSeconds = envInt("DIRECTORY_STALE_SECONDS", cfg.Directory.StaleSeconds)
	cfg.Directory.MaxEntries = envInt("DIRECTORY_MAX_ENTRIES", cfg.Directory.MaxEntries)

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
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if !m.E2EE && m.RequireE2EE {
		return errors.New("MATRIX_E2EE_REQUIRED is set but MATRIX_E2EE_ENABLED is false")
	}
	return nil
}

// ValidateForRegistration checks only the settings needed to generate an
// appservice registration file. It does not require a Matrix device or key.
func (m *Matrix) ValidateForRegistration() error {
	if m.UserID == "" {
		return errors.New("set MATRIX_SERVER_NAME (with the default localpart) or MATRIX_USER_ID")
	}
	if err := validateMXID(m.UserID); err != nil {
		return fmt.Errorf("MATRIX_USER_ID: %w", err)
	}
	if m.ServerName == "" {
		return errors.New("MATRIX_SERVER_NAME is required")
	}
	localpart, domain, err := splitMXID(m.UserID)
	if err != nil {
		return fmt.Errorf("MATRIX_USER_ID: %w", err)
	}
	if domain != m.ServerName {
		return fmt.Errorf("MATRIX_USER_ID is on %s but MATRIX_SERVER_NAME is %s; they must match", domain, m.ServerName)
	}
	if m.BotLocalpart != "" && m.BotLocalpart != localpart {
		return fmt.Errorf("MATRIX_USER_ID localpart %q does not match MATRIX_BOT_LOCALPART %q", localpart, m.BotLocalpart)
	}
	if m.AppserviceID == "" {
		return errors.New("MATRIX_APPSERVICE_ID must not be empty")
	}
	if m.AppserviceRegistration == "" {
		return errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	if _, err := appservice.ParseListen(m.AppserviceListen); err != nil {
		return err
	}
	return nil
}

// validateIdentity is the single validation path for the homeserver, bot
// identity, appservice endpoint and the key that protects E2EE state.
func (m *Matrix) validateIdentity() error {
	if m.HomeserverURL == "" {
		return errors.New("MATRIX_HOMESERVER_URL is required")
	}
	u, err := url.Parse(m.HomeserverURL)
	if err != nil || u.Host == "" && u.Scheme != "unix" {
		return fmt.Errorf("MATRIX_HOMESERVER_URL is not a valid URL: %q", m.HomeserverURL)
	}
	switch u.Scheme {
	case "unix":
		if !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return fmt.Errorf("MATRIX_HOMESERVER_URL unix URL must use unix:///absolute/path.sock, got %q", m.HomeserverURL)
		}
	case "http", "https":
		if u.Host == "" {
			return fmt.Errorf("MATRIX_HOMESERVER_URL is not a valid URL: %q", m.HomeserverURL)
		}
	default:
		return fmt.Errorf("MATRIX_HOMESERVER_URL must use http, https or unix, got %q", u.Scheme)
	}
	if m.ServerName == "" {
		return errors.New("MATRIX_SERVER_NAME is required")
	}
	if m.UserID == "" {
		return errors.New("MATRIX_USER_ID is required (set MATRIX_SERVER_NAME to derive @butler:<server>)")
	}
	if err := validateMXID(m.UserID); err != nil {
		return fmt.Errorf("MATRIX_USER_ID: %w", err)
	}
	localpart, domain, err := splitMXID(m.UserID)
	if err != nil {
		return fmt.Errorf("MATRIX_USER_ID: %w", err)
	}
	if domain != m.ServerName {
		return fmt.Errorf("MATRIX_USER_ID is on %s but MATRIX_SERVER_NAME is %s; they must match", domain, m.ServerName)
	}
	if m.BotLocalpart != "" && m.BotLocalpart != localpart {
		return fmt.Errorf("MATRIX_USER_ID localpart %q does not match MATRIX_BOT_LOCALPART %q", localpart, m.BotLocalpart)
	}
	if m.AppserviceRegistration == "" {
		return errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	if _, err := appservice.ParseListen(m.AppserviceListen); err != nil {
		return err
	}
	if m.DeviceID == "" {
		return errors.New("MATRIX_DEVICE_ID is required; it is the stable bot identity")
	}
	if len(m.PickleKey) == 0 {
		return errors.New("MATRIX_CRYPTO_PICKLE_KEY is required (generate one with: openssl rand -base64 32); it protects E2EE state")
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
	switch m.AppserviceEventMode {
	case EventModeSync, EventModeTransactions:
	default:
		return fmt.Errorf("MATRIX_APPSERVICE_EVENT_MODE must be sync or transactions, got %q", m.AppserviceEventMode)
	}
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
		if !ValidInviteMode(mode) {
			return fmt.Errorf("%s must be one of auto_accept|allowlist|admin|manual|deny, got %q", name, mode)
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
	if m.AvatarDir == "" {
		return errors.New("MATRIX_AVATAR_DIR must not be empty")
	}
	if m.AvatarSyncInterval < time.Second {
		return fmt.Errorf("MATRIX_AVATAR_SYNC_INTERVAL must be at least 1s, got %s", m.AvatarSyncInterval)
	}
	return nil
}

// UsesTransactions reports whether live events are processed from appservice
// transactions instead of the long-polling /sync loop.
func (m *Matrix) UsesTransactions() bool {
	return m.AppserviceEventMode == EventModeTransactions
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
	_, _, err := splitMXID(mxid)
	return err
}

func splitMXID(mxid string) (localpart, server string, err error) {
	if !strings.HasPrefix(mxid, "@") {
		return "", "", fmt.Errorf("must start with '@': %q", mxid)
	}
	idx := strings.LastIndex(mxid, ":")
	if idx < 2 || idx == len(mxid)-1 {
		return "", "", fmt.Errorf("must look like @localpart:server: %q", mxid)
	}
	return mxid[1:idx], mxid[idx+1:], nil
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
