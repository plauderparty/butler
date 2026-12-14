// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/plauderparty/butler/internal/config"
)

// Settings is the typed view of the bot_settings singleton.
type Settings struct {
	CommandPrefixes     []string `json:"command_prefixes"`
	DMPolicy            string   `json:"dm_policy"`
	InviteSpaceMode     string   `json:"invite_space_mode"`
	InviteRoomMode      string   `json:"invite_room_mode"`
	InviteDMMode        string   `json:"invite_dm_mode"`
	InviteCallMode      string   `json:"invite_call_mode"`
	AutoJoinAllowlist   []string `json:"auto_join_allowlist"`
	AutoJoinDenylist    []string `json:"auto_join_denylist"`
	AdminRoomID         string   `json:"admin_room_id"`
	SpaceAutoJoin       bool     `json:"space_auto_join_children"`
	SpaceLeaveChildren  bool     `json:"space_leave_children"`
	SpaceMaxDepth       int      `json:"space_max_depth"`
	JoinRate            float64  `json:"join_rate_per_second"`
	RetentionInboxDays  int      `json:"retention_inbox_days"`
	RetentionAuditDays  int      `json:"retention_audit_days"`
	AdminPowerLevel     int      `json:"admin_power_level"`
	ModeratorPowerLevel int      `json:"moderator_power_level"`
	AuditRedactArgs     bool     `json:"audit_redact_args"`

	RequireAdminInvites  bool `json:"require_admin_invites"`
	AllowRemoteInvites   bool `json:"allow_remote_invites"`
	MaxPendingInvites    int  `json:"max_pending_invites"`
	CommandUserPerMinute int  `json:"command_user_per_minute"`
	CommandRoomPerMinute int  `json:"command_room_per_minute"`

	DirectoryEnabled         bool `json:"directory_enabled"`
	DirectoryIncludeRemote   bool `json:"directory_include_remote"`
	DirectoryRequireJoined   bool `json:"directory_require_joined"`
	DirectoryShowMemberNames bool `json:"directory_show_member_names"`
	DirectoryRefreshSeconds  int  `json:"directory_refresh_seconds"`
	DirectoryStaleSeconds    int  `json:"directory_stale_seconds"`
	DirectoryMaxEntries      int  `json:"directory_max_entries"`
}

// DefaultSettings mirrors the documented defaults. Environment variables are
// used when the singleton is first seeded; afterwards the admin UI is
// authoritative so restarts never overwrite deliberate changes.
func DefaultSettings(cfg *config.Config) Settings {
	if cfg == nil {
		cfg = &config.Config{}
	}
	m := cfg.Matrix

	prefixes := cfg.Bot.CommandPrefixes
	if len(prefixes) == 0 {
		prefixes = []string{"!", "/"}
	}
	inboxDays := cfg.Retention.InboxDays
	if inboxDays <= 0 {
		inboxDays = 14
	}
	auditDays := cfg.Retention.AuditDays
	if auditDays <= 0 {
		auditDays = 180
	}
	joinRate := m.JoinRatePerSecond
	if joinRate <= 0 {
		joinRate = 1
	}
	mode := func(value, fallback string) string {
		if value == "" {
			return fallback
		}
		return value
	}
	inviteAdmin := cfg.Bot.RequireAdminInvites
	allowRemote := cfg.Bot.AllowRemoteInvites
	maxPending := cfg.Bot.MaxPendingInvites
	if maxPending <= 0 {
		// Empty config (including migration fallback) uses safe defaults.
		inviteAdmin = true
		maxPending = 25
	}
	commandUser := cfg.Bot.CommandUserPerMinute
	if commandUser <= 0 {
		commandUser = 30
	}
	commandRoom := cfg.Bot.CommandRoomPerMinute
	if commandRoom <= 0 {
		commandRoom = 60
	}
	dirEnabled := cfg.Directory.Enabled
	if cfg.Directory.RefreshSeconds == 0 {
		dirEnabled = true
	}
	dirIncludeRemote := cfg.Directory.IncludeRemote
	dirRequireJoined := cfg.Directory.RequireJoined
	dirShowMembers := cfg.Directory.ShowMemberNames
	dirRefresh := cfg.Directory.RefreshSeconds
	if dirRefresh <= 0 {
		dirRefresh = 120
	}
	dirStale := cfg.Directory.StaleSeconds
	if dirStale < dirRefresh {
		dirStale = 600
	}
	dirMax := cfg.Directory.MaxEntries
	if dirMax <= 0 {
		dirMax = 500
	}
	return Settings{
		CommandPrefixes:     prefixes,
		DMPolicy:            "allow",
		InviteSpaceMode:     mode(m.Invite.Space, "manual"),
		InviteRoomMode:      mode(m.Invite.Room, "allowlist"),
		InviteDMMode:        mode(m.Invite.DM, "allowlist"),
		InviteCallMode:      mode(m.Invite.Call, "allowlist"),
		AutoJoinAllowlist:   m.Allowlist,
		AutoJoinDenylist:    m.Denylist,
		AdminRoomID:         m.AdminRoomID,
		SpaceAutoJoin:       true,
		SpaceLeaveChildren:  m.LeaveChildren,
		SpaceMaxDepth:       m.SpaceMaxDepth,
		JoinRate:            joinRate,
		RetentionInboxDays:  inboxDays,
		RetentionAuditDays:  auditDays,
		AdminPowerLevel:     100,
		ModeratorPowerLevel: 50,
		AuditRedactArgs:     true,

		RequireAdminInvites:  inviteAdmin,
		AllowRemoteInvites:   allowRemote,
		MaxPendingInvites:    maxPending,
		CommandUserPerMinute: commandUser,
		CommandRoomPerMinute: commandRoom,

		DirectoryEnabled:         dirEnabled,
		DirectoryIncludeRemote:   dirIncludeRemote,
		DirectoryRequireJoined:   dirRequireJoined,
		DirectoryShowMemberNames: dirShowMembers,
		DirectoryRefreshSeconds:  dirRefresh,
		DirectoryStaleSeconds:    dirStale,
		DirectoryMaxEntries:      dirMax,
	}
}

// EnsureSettings creates the singleton with defaults if it does not exist.
func EnsureSettings(app core.App, cfg *config.Config) (*core.Record, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionSettings, "id = {:id}", map[string]any{"id": SettingsRecordID})
	if err == nil {
		return rec, nil
	}

	collection, err := app.FindCollectionByNameOrId(CollectionSettings)
	if err != nil {
		return nil, fmt.Errorf("load %s collection: %w", CollectionSettings, err)
	}
	rec = core.NewRecord(collection)
	rec.Id = SettingsRecordID
	applySettings(rec, DefaultSettings(cfg))
	if err := app.Save(rec); err != nil {
		return nil, fmt.Errorf("create default settings: %w", err)
	}
	return rec, nil
}

// LoadSettings returns the settings singleton, creating it when missing.
// MATRIX_ADMIN_ROOM_ID overrides the stored value when set, so a deployment
// can move its admin room without touching the database.
func LoadSettings(app core.App, cfg *config.Config) (Settings, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionSettings, "id = {:id}",
		map[string]any{"id": SettingsRecordID})
	if err != nil {
		// A deleted singleton falls back to defaults instead of being silently
		// recreated on every read.
		return DefaultSettings(cfg), nil
	}
	s := DefaultSettings(cfg)
	readSettings(rec, &s)
	// The environment bootstraps the admin room; once stored, the dashboard
	// (or !config set admin_room_id) is authoritative.
	if s.AdminRoomID == "" && cfg != nil && cfg.Matrix.AdminRoomID != "" {
		s.AdminRoomID = cfg.Matrix.AdminRoomID
	}
	if len(s.CommandPrefixes) == 0 {
		s.CommandPrefixes = []string{"!"}
	}
	if s.AdminPowerLevel <= 0 {
		s.AdminPowerLevel = 100
	}
	if s.ModeratorPowerLevel <= 0 {
		s.ModeratorPowerLevel = 50
	}
	if s.MaxPendingInvites <= 0 {
		s.MaxPendingInvites = 25
	}
	if s.CommandUserPerMinute <= 0 {
		s.CommandUserPerMinute = 30
	}
	if s.CommandRoomPerMinute <= 0 {
		s.CommandRoomPerMinute = 60
	}
	if s.DirectoryRefreshSeconds <= 0 {
		s.DirectoryRefreshSeconds = 120
	}
	if s.DirectoryStaleSeconds < s.DirectoryRefreshSeconds {
		s.DirectoryStaleSeconds = s.DirectoryRefreshSeconds * 3
	}
	if s.DirectoryMaxEntries <= 0 {
		s.DirectoryMaxEntries = 500
	}
	if cfg != nil {
		if s.SpaceMaxDepth <= 0 {
			s.SpaceMaxDepth = cfg.Matrix.SpaceMaxDepth
		}
		if s.JoinRate <= 0 {
			s.JoinRate = cfg.Matrix.JoinRatePerSecond
		}
	}
	return s, nil
}

func applySettings(rec *core.Record, s Settings) {
	rec.Set(FieldCommandPrefixes, s.CommandPrefixes)
	rec.Set(FieldDMPolicy, s.DMPolicy)
	rec.Set(FieldInviteSpaceMode, s.InviteSpaceMode)
	rec.Set(FieldInviteRoomMode, s.InviteRoomMode)
	rec.Set(FieldInviteDMMode, s.InviteDMMode)
	rec.Set(FieldInviteCallMode, s.InviteCallMode)
	rec.Set(FieldAutoJoinAllowlist, s.AutoJoinAllowlist)
	rec.Set(FieldAutoJoinDenylist, s.AutoJoinDenylist)
	rec.Set(FieldAdminRoomID, s.AdminRoomID)
	rec.Set(FieldSpaceAutoJoin, s.SpaceAutoJoin)
	rec.Set(FieldSpaceLeaveChildren, s.SpaceLeaveChildren)
	rec.Set(FieldSpaceMaxDepth, s.SpaceMaxDepth)
	rec.Set(FieldJoinRate, s.JoinRate)
	rec.Set(FieldRetentionInboxDays, s.RetentionInboxDays)
	rec.Set(FieldRetentionAuditDays, s.RetentionAuditDays)
	rec.Set(FieldAdminPowerLevel, s.AdminPowerLevel)
	rec.Set(FieldModeratorPowerLevel, s.ModeratorPowerLevel)
	rec.Set(FieldAuditRedactArgs, s.AuditRedactArgs)
	rec.Set(FieldRequireAdminInvites, s.RequireAdminInvites)
	rec.Set(FieldAllowRemoteInvites, s.AllowRemoteInvites)
	rec.Set(FieldMaxPendingInvites, s.MaxPendingInvites)
	rec.Set(FieldCommandUserPerMinute, s.CommandUserPerMinute)
	rec.Set(FieldCommandRoomPerMinute, s.CommandRoomPerMinute)
	rec.Set(FieldDirectoryEnabled, s.DirectoryEnabled)
	rec.Set(FieldDirectoryIncludeRemote, s.DirectoryIncludeRemote)
	rec.Set(FieldDirectoryRequireJoined, s.DirectoryRequireJoined)
	rec.Set(FieldDirectoryShowMemberNames, s.DirectoryShowMemberNames)
	rec.Set(FieldDirectoryRefreshSeconds, s.DirectoryRefreshSeconds)
	rec.Set(FieldDirectoryStaleSeconds, s.DirectoryStaleSeconds)
	rec.Set(FieldDirectoryMaxEntries, s.DirectoryMaxEntries)
}

func readSettings(rec *core.Record, s *Settings) {
	s.CommandPrefixes = recordStrings(rec, FieldCommandPrefixes)
	s.DMPolicy = rec.GetString(FieldDMPolicy)
	s.InviteSpaceMode = rec.GetString(FieldInviteSpaceMode)
	s.InviteRoomMode = rec.GetString(FieldInviteRoomMode)
	s.InviteDMMode = rec.GetString(FieldInviteDMMode)
	s.InviteCallMode = rec.GetString(FieldInviteCallMode)
	s.AutoJoinAllowlist = recordStrings(rec, FieldAutoJoinAllowlist)
	s.AutoJoinDenylist = recordStrings(rec, FieldAutoJoinDenylist)
	s.AdminRoomID = rec.GetString(FieldAdminRoomID)
	s.SpaceAutoJoin = rec.GetBool(FieldSpaceAutoJoin)
	s.SpaceLeaveChildren = rec.GetBool(FieldSpaceLeaveChildren)
	s.SpaceMaxDepth = rec.GetInt(FieldSpaceMaxDepth)
	s.JoinRate = rec.GetFloat(FieldJoinRate)
	s.RetentionInboxDays = rec.GetInt(FieldRetentionInboxDays)
	s.RetentionAuditDays = rec.GetInt(FieldRetentionAuditDays)
	s.AdminPowerLevel = rec.GetInt(FieldAdminPowerLevel)
	s.ModeratorPowerLevel = rec.GetInt(FieldModeratorPowerLevel)
	s.AuditRedactArgs = rec.GetBool(FieldAuditRedactArgs)
	s.RequireAdminInvites = rec.GetBool(FieldRequireAdminInvites)
	s.AllowRemoteInvites = rec.GetBool(FieldAllowRemoteInvites)
	s.MaxPendingInvites = rec.GetInt(FieldMaxPendingInvites)
	s.CommandUserPerMinute = rec.GetInt(FieldCommandUserPerMinute)
	s.CommandRoomPerMinute = rec.GetInt(FieldCommandRoomPerMinute)
	s.DirectoryEnabled = rec.GetBool(FieldDirectoryEnabled)
	s.DirectoryIncludeRemote = rec.GetBool(FieldDirectoryIncludeRemote)
	s.DirectoryRequireJoined = rec.GetBool(FieldDirectoryRequireJoined)
	s.DirectoryShowMemberNames = rec.GetBool(FieldDirectoryShowMemberNames)
	s.DirectoryRefreshSeconds = rec.GetInt(FieldDirectoryRefreshSeconds)
	s.DirectoryStaleSeconds = rec.GetInt(FieldDirectoryStaleSeconds)
	s.DirectoryMaxEntries = rec.GetInt(FieldDirectoryMaxEntries)
}

// SaveSettings persists a settings value after validation.
func SaveSettings(app core.App, cfg *config.Config, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	rec, err := EnsureSettings(app, cfg)
	if err != nil {
		return err
	}
	applySettings(rec, s)
	return app.Save(rec)
}

// Validate checks policy values that would otherwise fail silently or create
// unsafe limits. It is called before settings are persisted.
func (s Settings) Validate() error {
	modes := map[string]bool{"auto_accept": true, "allowlist": true, "manual": true, "deny": true}
	for name, mode := range map[string]string{
		"invite_space_mode": s.InviteSpaceMode,
		"invite_room_mode":  s.InviteRoomMode,
		"invite_dm_mode":    s.InviteDMMode,
		"invite_call_mode":  s.InviteCallMode,
	} {
		if !modes[mode] {
			return fmt.Errorf("%s must be auto_accept|allowlist|manual|deny", name)
		}
	}
	if s.DMPolicy != "allow" && s.DMPolicy != "deny" {
		return fmt.Errorf("dm_policy must be allow or deny")
	}
	if len(s.CommandPrefixes) == 0 {
		return fmt.Errorf("command_prefixes must not be empty")
	}
	if s.AdminRoomID != "" && !strings.HasPrefix(s.AdminRoomID, "!") {
		return fmt.Errorf("admin_room_id must be a room ID")
	}
	if s.AdminPowerLevel < 1 || s.AdminPowerLevel > 100 {
		return fmt.Errorf("admin_power_level must be between 1 and 100")
	}
	if s.ModeratorPowerLevel < 1 || s.ModeratorPowerLevel > s.AdminPowerLevel {
		return fmt.Errorf("moderator_power_level must be between 1 and admin_power_level")
	}
	if s.JoinRate <= 0 || s.JoinRate > 100 {
		return fmt.Errorf("join_rate_per_second must be between 0 and 100")
	}
	if s.MaxPendingInvites < 1 || s.MaxPendingInvites > 1000 {
		return fmt.Errorf("max_pending_invites must be between 1 and 1000")
	}
	if s.CommandUserPerMinute < 1 || s.CommandRoomPerMinute < 1 {
		return fmt.Errorf("command rate limits must be positive")
	}
	if s.DirectoryRefreshSeconds < 10 || s.DirectoryRefreshSeconds > 86400 {
		return fmt.Errorf("directory_refresh_seconds must be between 10 and 86400")
	}
	if s.DirectoryStaleSeconds < s.DirectoryRefreshSeconds {
		return fmt.Errorf("directory_stale_seconds must be >= directory_refresh_seconds")
	}
	if s.DirectoryMaxEntries < 1 || s.DirectoryMaxEntries > 10000 {
		return fmt.Errorf("directory_max_entries must be between 1 and 10000")
	}
	return nil
}

// InviteMode returns the policy for a room kind from the settings.
func (s Settings) InviteMode(kind string) string {
	switch kind {
	case RoomTypeSpace:
		return s.InviteSpaceMode
	case RoomTypeDM:
		return s.InviteDMMode
	case RoomTypeCall:
		return s.InviteCallMode
	default:
		return s.InviteRoomMode
	}
}

// GetState reads a JSON value from bot_state. The boolean reports whether the
// key exists.
func GetState(app core.App, key string, out any) (bool, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionState, "key = {:key}", map[string]any{"key": key})
	if err != nil {
		return false, nil
	}
	raw, err := json.Marshal(rec.Get(FieldStateValue))
	if err != nil {
		return true, fmt.Errorf("encode state %q: %w", key, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return true, fmt.Errorf("decode state %q: %w", key, err)
		}
	}
	return true, nil
}

// SetState writes a JSON value to bot_state, creating the row if needed.
func SetState(app core.App, key string, value any) error {
	rec, err := app.FindFirstRecordByFilter(CollectionState, "key = {:key}", map[string]any{"key": key})
	if err != nil {
		collection, cerr := app.FindCollectionByNameOrId(CollectionState)
		if cerr != nil {
			return fmt.Errorf("load %s collection: %w", CollectionState, cerr)
		}
		rec = core.NewRecord(collection)
		rec.Set(FieldStateKey, key)
	}
	rec.Set(FieldStateValue, value)
	if err := app.Save(rec); err != nil {
		return fmt.Errorf("save state %q: %w", key, err)
	}
	return nil
}

// TouchState records a timestamp under the given key.
func TouchState(app core.App, key string) error {
	return SetState(app, key, time.Now().UTC().Format(time.RFC3339Nano))
}

// recordStrings decodes a JSON array field into []string.
func recordStrings(rec *core.Record, field string) []string {
	raw := rec.Get(field)
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []string
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

// SetJSON stores any value into a JSON field, ignoring encoding errors (the
// caller controls the value shape).
func SetJSON(rec *core.Record, field string, value any) {
	rec.Set(field, value)
}

// Now returns the current UTC time in PocketBase's format.
func Now() types.DateTime {
	return types.NowDateTime()
}

// TimeOf converts a PocketBase date field to time.Time.
func TimeOf(rec *core.Record, field string) time.Time {
	dt := rec.GetDateTime(field)
	if dt.IsZero() {
		return time.Time{}
	}
	return dt.Time()
}

// FilterDate formats a time for use as a date filter parameter. PocketBase
// compares date columns lexicographically, so a raw time.Time binds with a
// different layout and silently matches nothing.
func FilterDate(t time.Time) string {
	return t.UTC().Format(types.DefaultDateLayout)
}
