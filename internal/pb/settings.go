// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/plauderparty/butler/internal/config"
)

// Settings is the typed view of the bot_settings singleton. Product features
// keep their own scoped state in feature_settings; this row only holds limits
// and the public-directory master switch.
type Settings struct {
	JoinRate                float64 `json:"join_rate_per_second"`
	SpaceMaxDepth           int     `json:"space_max_depth"`
	RetentionInboxDays      int     `json:"retention_inbox_days"`
	DirectoryEnabled        bool    `json:"directory_enabled"`
	DirectoryRefreshSeconds int     `json:"directory_refresh_seconds"`
	DirectoryStaleSeconds   int     `json:"directory_stale_seconds"`
	DirectoryMaxEntries     int     `json:"directory_max_entries"`
}

func DefaultSettings(cfg *config.Config) Settings {
	if cfg == nil {
		cfg = config.Defaults()
	}
	return Settings{
		JoinRate:                cfg.Matrix.JoinRatePerSecond,
		SpaceMaxDepth:           cfg.Matrix.SpaceMaxDepth,
		RetentionInboxDays:      cfg.Retention.InboxDays,
		DirectoryEnabled:        cfg.Directory.Enabled,
		DirectoryRefreshSeconds: cfg.Directory.RefreshSeconds,
		DirectoryStaleSeconds:   cfg.Directory.StaleSeconds,
		DirectoryMaxEntries:     cfg.Directory.MaxEntries,
	}
}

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

func LoadSettings(app core.App, cfg *config.Config) (Settings, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionSettings, "id = {:id}", map[string]any{"id": SettingsRecordID})
	if err != nil {
		return DefaultSettings(cfg), nil
	}
	s := DefaultSettings(cfg)
	s.JoinRate = rec.GetFloat(FieldJoinRate)
	s.SpaceMaxDepth = rec.GetInt(FieldSpaceMaxDepth)
	s.RetentionInboxDays = rec.GetInt(FieldRetentionInboxDays)
	s.DirectoryEnabled = rec.GetBool(FieldDirectoryEnabled) || (cfg != nil && cfg.Directory.Enabled)
	s.DirectoryRefreshSeconds = rec.GetInt(FieldDirectoryRefresh)
	s.DirectoryStaleSeconds = rec.GetInt(FieldDirectoryStale)
	s.DirectoryMaxEntries = rec.GetInt(FieldDirectoryMaxEntries)
	if s.JoinRate <= 0 {
		s.JoinRate = cfg.Matrix.JoinRatePerSecond
	}
	if s.SpaceMaxDepth <= 0 {
		s.SpaceMaxDepth = cfg.Matrix.SpaceMaxDepth
	}
	if s.DirectoryRefreshSeconds <= 0 {
		s.DirectoryRefreshSeconds = cfg.Directory.RefreshSeconds
	}
	if s.DirectoryStaleSeconds < s.DirectoryRefreshSeconds {
		s.DirectoryStaleSeconds = s.DirectoryRefreshSeconds
	}
	if s.DirectoryMaxEntries <= 0 {
		s.DirectoryMaxEntries = cfg.Directory.MaxEntries
	}
	return s, nil
}

func applySettings(rec *core.Record, s Settings) {
	rec.Set(FieldJoinRate, s.JoinRate)
	rec.Set(FieldSpaceMaxDepth, s.SpaceMaxDepth)
	rec.Set(FieldRetentionInboxDays, s.RetentionInboxDays)
	rec.Set(FieldDirectoryEnabled, s.DirectoryEnabled)
	rec.Set(FieldDirectoryRefresh, s.DirectoryRefreshSeconds)
	rec.Set(FieldDirectoryStale, s.DirectoryStaleSeconds)
	rec.Set(FieldDirectoryMaxEntries, s.DirectoryMaxEntries)
}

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

func (s Settings) Validate() error {
	if s.JoinRate <= 0 || s.JoinRate > 100 {
		return fmt.Errorf("join_rate_per_second must be between 0 and 100")
	}
	if s.SpaceMaxDepth < 1 || s.SpaceMaxDepth > 64 {
		return fmt.Errorf("space_max_depth must be between 1 and 64")
	}
	if s.DirectoryRefreshSeconds < 5 || s.DirectoryRefreshSeconds > 86400 {
		return fmt.Errorf("directory_refresh_seconds must be between 5 and 86400")
	}
	if s.DirectoryStaleSeconds < s.DirectoryRefreshSeconds {
		return fmt.Errorf("directory_stale_seconds must be >= directory_refresh_seconds")
	}
	if s.DirectoryMaxEntries < 1 || s.DirectoryMaxEntries > 10000 {
		return fmt.Errorf("directory_max_entries must be between 1 and 10000")
	}
	return nil
}

func GetState(app core.App, key string, out any) (bool, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionState, "key = {:key}", map[string]any{"key": key})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load state %q: %w", key, err)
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

func DeleteState(app core.App, key string) error {
	rec, err := app.FindFirstRecordByFilter(CollectionState, "key = {:key}", map[string]any{"key": key})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load state %q: %w", key, err)
	}
	if err := app.Delete(rec); err != nil {
		return fmt.Errorf("delete state %q: %w", key, err)
	}
	return nil
}

func TouchState(app core.App, key string) error {
	return SetState(app, key, time.Now().UTC().Format(time.RFC3339Nano))
}

func SetJSON(rec *core.Record, field string, value any) { rec.Set(field, value) }

func Now() types.DateTime { return types.NowDateTime() }

func TimeOf(rec *core.Record, field string) time.Time {
	dt := rec.GetDateTime(field)
	if dt.IsZero() {
		return time.Time{}
	}
	return dt.Time()
}

// FilterDate formats a time for a date filter parameter.
func FilterDate(t time.Time) string {
	return t.UTC().Format(types.DefaultDateLayout)
}
