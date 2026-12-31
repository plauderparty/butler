// SPDX-License-Identifier: GPL-3.0-or-later

// Package automod implements opt-in automatic moderation for Matrix
// communities. It keeps rolling message observations and warnings in bounded
// memory only; PocketBase holds explicit policy and unfinished ban/purge
// obligations.
package automod

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const Key = "automod"

const MiB = int64(1 << 20)

// Preset names one of the built-in threshold sets. A Policy carries the
// expanded values so future custom thresholds do not change existing stores.
type Preset string

const (
	PresetBalanced Preset = "balanced"
	PresetStrict   Preset = "strict"
	PresetLenient  Preset = "lenient"
)

// Policy is the complete detector threshold set. Durations are encoded by
// encoding/json as nanoseconds, which is stable for this internal setting.
type Policy struct {
	Preset Preset `json:"preset"`

	DuplicateMessages       int           `json:"duplicate_messages"`
	DuplicateRooms          int           `json:"duplicate_rooms"`
	DuplicateWindow         time.Duration `json:"duplicate_window"`
	MinDuplicateRunes       int           `json:"min_duplicate_runes"`
	NearDuplicateSimilarity float64       `json:"near_duplicate_similarity"`

	EmojiBurstMessages int           `json:"emoji_burst_messages"`
	EmojiHeavyCount    int           `json:"emoji_heavy_count"`
	EmojiExtremeCount  int           `json:"emoji_extreme_count"`
	EmojiWindow        time.Duration `json:"emoji_window"`

	UploadCount      int           `json:"upload_count"`
	UploadRooms      int           `json:"upload_rooms"`
	UploadBytes      int64         `json:"upload_bytes"`
	UploadBytesCount int           `json:"upload_bytes_count"`
	UploadWindow     time.Duration `json:"upload_window"`
}

// PolicyForPreset returns the built-in threshold policy. The boolean is false
// for an unknown preset.
func PolicyForPreset(raw string) (Policy, bool) {
	switch Preset(strings.ToLower(strings.TrimSpace(raw))) {
	case PresetBalanced, "":
		return Policy{
			Preset:            PresetBalanced,
			DuplicateMessages: 4, DuplicateRooms: 3, DuplicateWindow: time.Minute,
			MinDuplicateRunes: 12, NearDuplicateSimilarity: 0.85,
			EmojiBurstMessages: 3, EmojiHeavyCount: 5, EmojiExtremeCount: 20, EmojiWindow: time.Minute,
			UploadCount: 5, UploadRooms: 3, UploadBytes: 100 * MiB, UploadBytesCount: 3, UploadWindow: 10 * time.Minute,
		}, true
	case PresetStrict:
		return Policy{
			Preset:            PresetStrict,
			DuplicateMessages: 3, DuplicateRooms: 2, DuplicateWindow: 30 * time.Second,
			MinDuplicateRunes: 12, NearDuplicateSimilarity: 0.85,
			EmojiBurstMessages: 2, EmojiHeavyCount: 4, EmojiExtremeCount: 15, EmojiWindow: 30 * time.Second,
			UploadCount: 3, UploadRooms: 2, UploadBytes: 50 * MiB, UploadBytesCount: 2, UploadWindow: 5 * time.Minute,
		}, true
	case PresetLenient:
		return Policy{
			Preset:            PresetLenient,
			DuplicateMessages: 6, DuplicateRooms: 4, DuplicateWindow: 2 * time.Minute,
			MinDuplicateRunes: 16, NearDuplicateSimilarity: 0.9,
			EmojiBurstMessages: 6, EmojiHeavyCount: 8, EmojiExtremeCount: 40, EmojiWindow: 2 * time.Minute,
			UploadCount: 8, UploadRooms: 5, UploadBytes: 250 * MiB, UploadBytesCount: 4, UploadWindow: 15 * time.Minute,
		}, true
	default:
		return Policy{}, false
	}
}

// policyConfig is the only automod setting persisted: the administrator's
// chosen preset. Thresholds live in code so a preset has one source of truth.
type policyConfig struct {
	Preset Preset `json:"preset"`
}

func decodePolicy(raw json.RawMessage) (Policy, error) {
	if len(raw) == 0 || string(raw) == "null" {
		policy, _ := PolicyForPreset(string(PresetBalanced))
		return policy, nil
	}
	var config policyConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return Policy{}, fmt.Errorf("decode automod preset: %w", err)
	}
	policy, ok := PolicyForPreset(string(config.Preset))
	if !ok {
		return Policy{}, fmt.Errorf("stored automod preset %q is unknown", config.Preset)
	}
	return policy, nil
}

func (p Policy) maxWindow() time.Duration {
	max := p.DuplicateWindow
	if p.EmojiWindow > max {
		max = p.EmojiWindow
	}
	if p.UploadWindow > max {
		max = p.UploadWindow
	}
	if max <= 0 {
		return time.Minute
	}
	return max
}
