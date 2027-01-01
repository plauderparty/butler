// SPDX-License-Identifier: GPL-3.0-or-later

// Package config loads and validates the process configuration from the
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

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/matrixid"
)

const (
	PresenceOnline      = "online"
	PresenceOffline     = "offline"
	PresenceUnavailable = "unavailable"
)

const (
	ProfileSyncEnv  = "env"
	ProfileSyncOnce = "once"
	ProfileSyncOff  = "off"
)

const (
	EventModeSync         = "sync"
	EventModeTransactions = "transactions"
)

const (
	defaultDataDir            = "./pb_data"
	defaultAvatarSyncInterval = 30 * time.Second
)

type Runtime struct {
	Env         string
	LogLevel    string
	DataDir     string
	HTTPAddr    string
	SettingsKey string
}

type Retention struct {
	Hours int
}

type Matrix struct {
	HomeserverURL string
	ServerName    string
	// BotLocalpart and the appservice ID/URL are only used while generating a
	// registration. At runtime the registration is the identity source.
	BotLocalpart           string
	AppserviceID           string
	AppserviceRegistration string
	AppserviceURL          string
	AppserviceSocketMode   os.FileMode
	AppserviceEventMode    string

	DeviceName string
	// ProtectedUsers are exact MXIDs whose presence makes a room unusable by
	// every framework feature. The homeserver's @conduit account is always
	// protected in addition to this list.
	ProtectedUsers []string

	DisplayName        string
	AvatarSyncInterval time.Duration

	Presence        string
	StatusMsg       string
	ProfileSyncMode string

	E2EE        bool
	RequireE2EE bool
	PickleKey   []byte

	SpaceMaxDepth     int
	JoinRatePerSecond float64
	SyncTimeout       time.Duration
}

type Bot struct {
	// OwnerMXIDs are global bot operators. They may open a direct chat with the
	// bot, but they never receive authority over somebody else's Space or room.
	OwnerMXIDs []string
}

// VoiceRooms controls server-wide limits for the temporary voice-room feature.
type VoiceRooms struct {
	// MaxInvites is the maximum number of users a temporary voice room may
	// have invited or force-joined through bot commands. Manual Matrix client
	// invitations are unaffected.
	MaxInvites int
}

// Directory controls the optional public frontend. The master switch defaults
// to off; a Space owner must additionally opt their Space in.
type Directory struct {
	Enabled        bool
	RefreshSeconds int
	StaleSeconds   int
	MaxEntries     int
}

type Config struct {
	Runtime    Runtime
	Retention  Retention
	Matrix     Matrix
	Bot        Bot
	VoiceRooms VoiceRooms
	Directory  Directory
	Assistant  Assistant
}

// Assistant controls the optional local language-model chat bridge. It is
// disabled by default; explicit !butler commands never depend on it.
type Assistant struct {
	Enabled       bool
	BaseURL       string
	Timeout       time.Duration
	MaxTokens     int
	ContextTokens int
}

// Defaults is the single source of truth for environment defaults and
// PocketBase seed values. Every user-facing feature defaults to disabled.
func Defaults() *Config {
	return &Config{
		Runtime: Runtime{
			Env:      "production",
			LogLevel: "info",
			DataDir:  defaultDataDir,
			HTTPAddr: "127.0.0.1:8090",
		},
		Retention: Retention{Hours: 24},
		Matrix: Matrix{
			BotLocalpart:         "butler",
			AppserviceID:         "butler",
			AppserviceURL:        "unix:///run/butler/appservice.sock",
			AppserviceSocketMode: appservice.DefaultSocketMode,
			AppserviceEventMode:  EventModeSync,
			DeviceName:           "Butler",
			DisplayName:          "Butler",
			AvatarSyncInterval:   defaultAvatarSyncInterval,
			Presence:             PresenceOnline,
			ProfileSyncMode:      ProfileSyncEnv,
			E2EE:                 true,
			RequireE2EE:          true,
			SpaceMaxDepth:        12,
			JoinRatePerSecond:    1.0,
			SyncTimeout:          90 * time.Second,
		},
		VoiceRooms: VoiceRooms{
			MaxInvites: 12,
		},
		Directory: Directory{
			Enabled:        false,
			RefreshSeconds: 60,
			StaleSeconds:   60,
			MaxEntries:     500,
		},
		Assistant: Assistant{
			Enabled:       false,
			BaseURL:       "http://ai:8080",
			Timeout:       60 * time.Second,
			MaxTokens:     128,
			ContextTokens: 16384,
		},
	}
}

// Load reads the environment and validates everything that can be validated
// without contacting the homeserver.
func Load() (*Config, error) {
	cfg := Defaults()
	var err error
	cfg.Runtime.Env = envString("BUTLER_ENV", cfg.Runtime.Env)
	cfg.Runtime.LogLevel = strings.ToLower(envString("BUTLER_LOG_LEVEL", cfg.Runtime.LogLevel))
	cfg.Runtime.DataDir = envString("PB_DATA_DIR", cfg.Runtime.DataDir)
	cfg.Runtime.HTTPAddr = envString("PB_HTTP_ADDR", cfg.Runtime.HTTPAddr)
	cfg.Runtime.SettingsKey = os.Getenv("PB_SETTINGS_ENCRYPTION_ENV")
	if cfg.Retention.Hours, err = envInt("RETENTION_HOURS", cfg.Retention.Hours); err != nil {
		return nil, err
	}

	cfg.Matrix.HomeserverURL = strings.TrimRight(envString("MATRIX_HOMESERVER_URL", cfg.Matrix.HomeserverURL), "/")
	cfg.Matrix.ServerName = strings.TrimSpace(envString("MATRIX_SERVER_NAME", cfg.Matrix.ServerName))
	cfg.Matrix.BotLocalpart = strings.ToLower(envString("MATRIX_BOT_LOCALPART", cfg.Matrix.BotLocalpart))
	cfg.Matrix.AppserviceID = envString("MATRIX_APPSERVICE_ID", cfg.Matrix.AppserviceID)
	cfg.Matrix.AppserviceRegistration = envString("MATRIX_APPSERVICE_REGISTRATION", cfg.Matrix.AppserviceRegistration)
	cfg.Matrix.AppserviceURL = envString("MATRIX_APPSERVICE_URL", cfg.Matrix.AppserviceURL)
	cfg.Matrix.AppserviceEventMode = strings.ToLower(envString("MATRIX_APPSERVICE_EVENT_MODE", cfg.Matrix.AppserviceEventMode))
	if raw := envString("MATRIX_APPSERVICE_SOCKET_MODE", ""); raw != "" {
		mode, parseErr := strconv.ParseUint(raw, 8, 32)
		if parseErr != nil || mode < 0o600 || mode > 0o777 {
			return nil, fmt.Errorf("MATRIX_APPSERVICE_SOCKET_MODE must be an octal permission mode between 0600 and 0777, got %q", raw)
		}
		cfg.Matrix.AppserviceSocketMode = os.FileMode(mode)
	}
	cfg.Matrix.DeviceName = envString("MATRIX_DEVICE_NAME", cfg.Matrix.DeviceName)
	cfg.Matrix.ProtectedUsers = normalizeMXIDs(envList("MATRIX_PROTECTED_USERS"))
	cfg.Matrix.DisplayName = envString("MATRIX_DISPLAY_NAME", cfg.Matrix.DisplayName)
	if cfg.Matrix.AvatarSyncInterval, err = envDuration("MATRIX_AVATAR_SYNC_INTERVAL", cfg.Matrix.AvatarSyncInterval); err != nil {
		return nil, err
	}
	cfg.Matrix.Presence = strings.ToLower(envString("MATRIX_PRESENCE", cfg.Matrix.Presence))
	cfg.Matrix.StatusMsg = envString("MATRIX_STATUS_MSG", cfg.Matrix.StatusMsg)
	cfg.Matrix.ProfileSyncMode = strings.ToLower(envString("MATRIX_PROFILE_SYNC_MODE", cfg.Matrix.ProfileSyncMode))
	if cfg.Matrix.E2EE, err = envBool("MATRIX_E2EE_ENABLED", cfg.Matrix.E2EE); err != nil {
		return nil, err
	}
	if cfg.Matrix.RequireE2EE, err = envBool("MATRIX_E2EE_REQUIRED", cfg.Matrix.RequireE2EE); err != nil {
		return nil, err
	}
	if cfg.Matrix.SpaceMaxDepth, err = envInt("MATRIX_SPACE_MAX_DEPTH", cfg.Matrix.SpaceMaxDepth); err != nil {
		return nil, err
	}
	if cfg.Matrix.JoinRatePerSecond, err = envFloat("MATRIX_JOIN_RATE_PER_SECOND", cfg.Matrix.JoinRatePerSecond); err != nil {
		return nil, err
	}
	if cfg.Matrix.SyncTimeout, err = envDuration("MATRIX_SYNC_TIMEOUT", cfg.Matrix.SyncTimeout); err != nil {
		return nil, err
	}

	cfg.Bot.OwnerMXIDs = normalizeMXIDs(envList("OWNER_MXIDS"))
	if cfg.VoiceRooms.MaxInvites, err = envInt("VOICE_ROOMS_MAX_INVITES", cfg.VoiceRooms.MaxInvites); err != nil {
		return nil, err
	}

	if cfg.Directory.Enabled, err = envBool("PUBLIC_DIRECTORY_ENABLED", cfg.Directory.Enabled); err != nil {
		return nil, err
	}
	if cfg.Directory.RefreshSeconds, err = envInt("PUBLIC_DIRECTORY_REFRESH_SECONDS", cfg.Directory.RefreshSeconds); err != nil {
		return nil, err
	}
	if cfg.Directory.StaleSeconds, err = envInt("PUBLIC_DIRECTORY_STALE_SECONDS", cfg.Directory.StaleSeconds); err != nil {
		return nil, err
	}
	if cfg.Directory.MaxEntries, err = envInt("PUBLIC_DIRECTORY_MAX_ENTRIES", cfg.Directory.MaxEntries); err != nil {
		return nil, err
	}

	if cfg.Assistant.Enabled, err = envBool("AI_CHAT_ENABLED", cfg.Assistant.Enabled); err != nil {
		return nil, err
	}
	cfg.Assistant.BaseURL = strings.TrimRight(envString("AI_CHAT_URL", cfg.Assistant.BaseURL), "/")
	if cfg.Assistant.Timeout, err = envDuration("AI_CHAT_TIMEOUT", cfg.Assistant.Timeout); err != nil {
		return nil, err
	}
	if cfg.Assistant.MaxTokens, err = envInt("AI_CHAT_MAX_TOKENS", cfg.Assistant.MaxTokens); err != nil {
		return nil, err
	}
	if cfg.Assistant.ContextTokens, err = envInt("AI_CHAT_CONTEXT_TOKENS", cfg.Assistant.ContextTokens); err != nil {
		return nil, err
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
	if err := cfg.VoiceRooms.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Directory.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Assistant.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Matrix.validateShape(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (m *Matrix) ValidateForServe() error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if !m.E2EE && m.RequireE2EE {
		return errors.New("MATRIX_E2EE_REQUIRED is set but MATRIX_E2EE_ENABLED is false")
	}
	return nil
}

func (m *Matrix) ValidateForRegistration() error {
	if m.ServerName == "" {
		return errors.New("MATRIX_SERVER_NAME is required")
	}
	if m.BotLocalpart == "" {
		return errors.New("MATRIX_BOT_LOCALPART must not be empty")
	}
	if err := validateMXID("@" + m.BotLocalpart + ":" + m.ServerName); err != nil {
		return fmt.Errorf("default bot identity: %w", err)
	}
	if m.AppserviceID == "" {
		return errors.New("MATRIX_APPSERVICE_ID must not be empty")
	}
	if m.AppserviceRegistration == "" {
		return errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	_, err := appservice.ParseListen(m.AppserviceURL)
	return err
}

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
		if u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return fmt.Errorf("MATRIX_HOMESERVER_URL unix URL must use unix:///absolute/path.sock, got %q", m.HomeserverURL)
		}
	case "http", "https":
		if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return fmt.Errorf("MATRIX_HOMESERVER_URL is not a valid URL: %q", m.HomeserverURL)
		}
	default:
		return fmt.Errorf("MATRIX_HOMESERVER_URL must use http, https or unix, got %q", u.Scheme)
	}
	if m.ServerName == "" {
		return errors.New("MATRIX_SERVER_NAME is required")
	}
	if m.AppserviceRegistration == "" {
		return errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	if m.E2EE && len(m.PickleKey) == 0 {
		return errors.New("MATRIX_CRYPTO_PICKLE_KEY is required when E2EE is enabled (generate one with: openssl rand -base64 32); it protects E2EE state")
	}
	return nil
}

func (r *Runtime) validate() error {
	switch r.LogLevel {
	case "trace", "debug", "info", "warn", "error", "fatal", "panic", "disabled":
	default:
		return fmt.Errorf("BUTLER_LOG_LEVEL must be one of trace|debug|info|warn|error|fatal|panic|disabled, got %q", r.LogLevel)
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
	if !ValidRetentionHours(r.Hours) {
		return errors.New("RETENTION_HOURS must be between 1 and 8760")
	}
	return nil
}

func (b *Bot) validate() error {
	for _, mxid := range b.OwnerMXIDs {
		if err := validateMXID(mxid); err != nil {
			return fmt.Errorf("OWNER_MXIDS: %w", err)
		}
	}
	return nil
}

func (m *Matrix) validateProtectedUsers() error {
	for _, mxid := range m.ProtectedUsers {
		if err := validateMXID(mxid); err != nil {
			return fmt.Errorf("MATRIX_PROTECTED_USERS: %w", err)
		}
	}
	return nil
}

func (v *VoiceRooms) validate() error {
	if !ValidVoiceRoomsMaxInvites(v.MaxInvites) {
		return fmt.Errorf("VOICE_ROOMS_MAX_INVITES must be between %d and %d", MinVoiceRoomsMaxInvites, MaxVoiceRoomsMaxInvites)
	}
	return nil
}

func (d *Directory) validate() error {
	if !ValidDirectoryRefreshSeconds(d.RefreshSeconds) {
		return fmt.Errorf("PUBLIC_DIRECTORY_REFRESH_SECONDS must be between %d and %d", MinDirectoryRefreshSeconds, MaxDirectoryRefreshSeconds)
	}
	if !ValidDirectoryStaleSeconds(d.StaleSeconds, d.RefreshSeconds) {
		return fmt.Errorf("PUBLIC_DIRECTORY_STALE_SECONDS (%d) must be between PUBLIC_DIRECTORY_REFRESH_SECONDS (%d) and %d", d.StaleSeconds, d.RefreshSeconds, MaxDirectoryRefreshSeconds)
	}
	if !ValidDirectoryMaxEntries(d.MaxEntries) {
		return fmt.Errorf("PUBLIC_DIRECTORY_MAX_ENTRIES must be between %d and %d", MinDirectoryMaxEntries, MaxDirectoryMaxEntries)
	}
	return nil
}

func (a *Assistant) validate() error {
	u, err := url.Parse(a.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("AI_CHAT_URL must be an http(s) base URL without path, query or credentials, got %q", a.BaseURL)
	}
	if a.Timeout < time.Second || a.Timeout > 2*time.Minute {
		return fmt.Errorf("AI_CHAT_TIMEOUT must be between 1s and 2m, got %s", a.Timeout)
	}
	if !ValidAssistantMaxTokens(a.MaxTokens) {
		return fmt.Errorf("AI_CHAT_MAX_TOKENS must be between %d and %d, got %d", MinAssistantMaxTokens, MaxAssistantMaxTokens, a.MaxTokens)
	}
	if !ValidAssistantContextTokens(a.ContextTokens) {
		return fmt.Errorf("AI_CHAT_CONTEXT_TOKENS must be between %d and %d, got %d", MinAssistantContextTokens, MaxAssistantContextTokens, a.ContextTokens)
	}
	minHeadroom := AssistantPromptReserveTokens + MinAssistantPromptTokens
	if a.ContextTokens <= a.MaxTokens+minHeadroom {
		return fmt.Errorf("AI_CHAT_CONTEXT_TOKENS must leave at least %d tokens for template overhead and prompt after AI_CHAT_MAX_TOKENS, got %d context and %d output", minHeadroom, a.ContextTokens, a.MaxTokens)
	}
	return nil
}

func (m *Matrix) validateShape() error {
	if err := m.validateProtectedUsers(); err != nil {
		return err
	}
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
	if !ValidSpaceMaxDepth(m.SpaceMaxDepth) {
		return fmt.Errorf("MATRIX_SPACE_MAX_DEPTH must be between %d and %d, got %d", MinSpaceMaxDepth, MaxSpaceMaxDepth, m.SpaceMaxDepth)
	}
	if !ValidJoinRate(m.JoinRatePerSecond) {
		return fmt.Errorf("MATRIX_JOIN_RATE_PER_SECOND must be > 0 and <= %d, got %v", MaxJoinRatePerSecond, m.JoinRatePerSecond)
	}
	if m.AvatarSyncInterval < time.Second {
		return fmt.Errorf("MATRIX_AVATAR_SYNC_INTERVAL must be at least 1s, got %s", m.AvatarSyncInterval)
	}
	if m.SyncTimeout < time.Second || m.SyncTimeout > 10*time.Minute {
		return fmt.Errorf("MATRIX_SYNC_TIMEOUT must be between 1s and 10m, got %s", m.SyncTimeout)
	}
	return nil
}

func (m *Matrix) UsesTransactions() bool { return m.AppserviceEventMode == EventModeTransactions }

func validateMXID(mxid string) error {
	parsed, ok := matrixid.Parse(mxid)
	if !ok || parsed.Kind != matrixid.KindUserID {
		return fmt.Errorf("must be a valid user ID like @localpart:server: %q", mxid)
	}
	return nil
}

func normalizeMXIDs(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		parsed, ok := matrixid.Parse(item)
		if !ok || parsed.Kind != matrixid.KindUserID {
			// Invalid values are kept so validation reports them clearly.
			out = append(out, item)
			continue
		}
		local, server, _ := strings.Cut(strings.TrimPrefix(parsed.Raw, "@"), ":")
		out = append(out, "@"+local+":"+strings.ToLower(server))
	}
	return out
}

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

func envBool(key string, def bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", key, err)
	}
	return b, nil
}

func envInt(key string, def int) (int, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	i, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return i, nil
}

func envFloat(key string, def float64) (float64, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number: %w", key, err)
	}
	return f, nil
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration: %w", key, err)
	}
	return d, nil
}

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
