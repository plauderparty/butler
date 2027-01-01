// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/recordutil"
)

// Settings is the typed view of the bot_settings singleton. Product features
// keep their own scoped state in feature_settings; this row only holds limits
// and the public-directory master switch.
type Settings struct {
	JoinRate                float64 `json:"join_rate_per_second"`
	SpaceMaxDepth           int     `json:"space_max_depth"`
	RetentionHours          int     `json:"retention_hours"`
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
		RetentionHours:          cfg.Retention.Hours,
		DirectoryEnabled:        cfg.Directory.Enabled,
		DirectoryRefreshSeconds: cfg.Directory.RefreshSeconds,
		DirectoryStaleSeconds:   cfg.Directory.StaleSeconds,
		DirectoryMaxEntries:     cfg.Directory.MaxEntries,
	}
}

func EnsureSettings(app core.App, cfg *config.Config) (*core.Record, error) {
	var result *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, CollectionSettings, Eq(FieldID, "id"), dbx.Params{"id": SettingsRecordID})
		if err != nil {
			return fmt.Errorf("load settings record: %w", err)
		}
		if created {
			rec.Id = SettingsRecordID
			applySettings(rec, DefaultSettings(cfg))
			if err := tx.Save(rec); err != nil {
				return fmt.Errorf("create default settings: %w", err)
			}
		}
		result = rec
		return nil
	})
	return result, err
}

func LoadSettings(app core.App, cfg *config.Config) (Settings, error) {
	if cfg == nil {
		cfg = config.Defaults()
	}
	rec, err := app.FindFirstRecordByFilter(CollectionSettings, Eq(FieldID, "id"), map[string]any{"id": SettingsRecordID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DefaultSettings(cfg), nil
		}
		return Settings{}, fmt.Errorf("load settings: %w", err)
	}
	defaults := DefaultSettings(cfg)
	s := defaults
	s.JoinRate = rec.GetFloat(FieldJoinRate)
	s.SpaceMaxDepth = rec.GetInt(FieldSpaceMaxDepth)
	s.RetentionHours = rec.GetInt(FieldRetentionHours)
	s.DirectoryEnabled = rec.GetBool(FieldDirectoryEnabled)
	s.DirectoryRefreshSeconds = rec.GetInt(FieldDirectoryRefresh)
	s.DirectoryStaleSeconds = rec.GetInt(FieldDirectoryStale)
	s.DirectoryMaxEntries = rec.GetInt(FieldDirectoryMaxEntries)
	if !config.ValidJoinRate(s.JoinRate) {
		s.JoinRate = defaults.JoinRate
	}
	if !config.ValidSpaceMaxDepth(s.SpaceMaxDepth) {
		s.SpaceMaxDepth = defaults.SpaceMaxDepth
	}
	if !config.ValidRetentionHours(s.RetentionHours) {
		s.RetentionHours = defaults.RetentionHours
	}
	if !config.ValidDirectoryRefreshSeconds(s.DirectoryRefreshSeconds) {
		s.DirectoryRefreshSeconds = defaults.DirectoryRefreshSeconds
	}
	if !config.ValidDirectoryStaleSeconds(s.DirectoryStaleSeconds, s.DirectoryRefreshSeconds) {
		s.DirectoryStaleSeconds = s.DirectoryRefreshSeconds
	}
	if !config.ValidDirectoryMaxEntries(s.DirectoryMaxEntries) {
		s.DirectoryMaxEntries = defaults.DirectoryMaxEntries
	}
	return s, nil
}

func applySettings(rec *core.Record, s Settings) {
	rec.Set(FieldJoinRate, s.JoinRate)
	rec.Set(FieldSpaceMaxDepth, s.SpaceMaxDepth)
	rec.Set(FieldRetentionHours, s.RetentionHours)
	rec.Set(FieldDirectoryEnabled, s.DirectoryEnabled)
	rec.Set(FieldDirectoryRefresh, s.DirectoryRefreshSeconds)
	rec.Set(FieldDirectoryStale, s.DirectoryStaleSeconds)
	rec.Set(FieldDirectoryMaxEntries, s.DirectoryMaxEntries)
}

func SaveSettings(app core.App, cfg *config.Config, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, CollectionSettings, Eq(FieldID, "id"), dbx.Params{"id": SettingsRecordID})
		if err != nil {
			return fmt.Errorf("load settings record: %w", err)
		}
		if created {
			rec.Id = SettingsRecordID
		}
		applySettings(rec, s)
		if err := tx.Save(rec); err != nil {
			return fmt.Errorf("save settings: %w", err)
		}
		return nil
	})
}

func (s Settings) Validate() error {
	if !config.ValidJoinRate(s.JoinRate) {
		return fmt.Errorf("join_rate_per_second must be > 0 and <= %d", config.MaxJoinRatePerSecond)
	}
	if !config.ValidSpaceMaxDepth(s.SpaceMaxDepth) {
		return fmt.Errorf("space_max_depth must be between %d and %d", config.MinSpaceMaxDepth, config.MaxSpaceMaxDepth)
	}
	if !config.ValidRetentionHours(s.RetentionHours) {
		return fmt.Errorf("retention_hours must be between %d and %d", config.MinRetentionHours, config.MaxRetentionHours)
	}
	if !config.ValidDirectoryRefreshSeconds(s.DirectoryRefreshSeconds) {
		return fmt.Errorf("directory_refresh_seconds must be between %d and %d", config.MinDirectoryRefreshSeconds, config.MaxDirectoryRefreshSeconds)
	}
	if !config.ValidDirectoryStaleSeconds(s.DirectoryStaleSeconds, s.DirectoryRefreshSeconds) {
		return fmt.Errorf("directory_stale_seconds must be between directory_refresh_seconds and %d", config.MaxDirectoryRefreshSeconds)
	}
	if !config.ValidDirectoryMaxEntries(s.DirectoryMaxEntries) {
		return fmt.Errorf("directory_max_entries must be between %d and %d", config.MinDirectoryMaxEntries, config.MaxDirectoryMaxEntries)
	}
	return nil
}

func GetState(app core.App, key string, out any) (bool, error) {
	rec, err := app.FindFirstRecordByFilter(CollectionState, Eq(FieldStateKey, "key"), map[string]any{"key": key})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load state %q: %w", key, err)
	}
	raw, err := recordutil.FieldJSON(rec, FieldStateValue)
	if err != nil {
		return true, fmt.Errorf("encode state %q: %w", key, err)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return true, fmt.Errorf("decode state %q: %w", key, err)
		}
	}
	return true, nil
}

func SetState(app core.App, key string, value any) error {
	return app.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, CollectionState, "key = {:key}", dbx.Params{"key": key})
		if err != nil {
			return fmt.Errorf("load state collection: %w", err)
		}
		if created {
			rec.Set(FieldStateKey, key)
		}
		if value == nil {
			rec.SetRaw(FieldStateValue, types.JSONRaw("null"))
		} else if err := recordutil.SetJSON(rec, FieldStateValue, value); err != nil {
			return fmt.Errorf("encode state %q: %w", key, err)
		}
		if err := tx.Save(rec); err != nil {
			return fmt.Errorf("save state %q: %w", key, err)
		}
		return nil
	})
}

func DeleteState(app core.App, key string) error {
	rec, err := app.FindFirstRecordByFilter(CollectionState, Eq(FieldStateKey, "key"), map[string]any{"key": key})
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
