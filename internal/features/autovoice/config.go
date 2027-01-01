// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key             = "auto-voice"
	configNamespace = "configs"
	defaultPrefix   = "voice-"
	maxPrefixRunes  = 32
	maxNumber       = 9999
)

// LadderConfig is durable owner intent. Room locations, names and occupancy
// are always read from Matrix and are deliberately not stored here.
type LadderConfig struct {
	RootID   string `json:"root_id"`
	TargetID string `json:"target_id"`
	Prefix   string `json:"prefix"`
	AnchorID string `json:"anchor_id,omitempty"`
	OwnerID  string `json:"owner_id,omitempty"`
	Enabled  bool   `json:"enabled"`
}

func (c *LadderConfig) normalize() error {
	c.RootID = strings.TrimSpace(c.RootID)
	c.TargetID = strings.TrimSpace(c.TargetID)
	c.AnchorID = strings.TrimSpace(c.AnchorID)
	c.OwnerID = strings.TrimSpace(c.OwnerID)
	c.Prefix = strings.TrimSpace(c.Prefix)
	if c.Prefix == "" {
		c.Prefix = defaultPrefix
	}
	if c.RootID == "" || c.TargetID == "" {
		return errors.New("a ladder needs a root Space and target subspace")
	}
	if len([]rune(c.Prefix)) > maxPrefixRunes {
		return fmt.Errorf("the voice channel prefix may contain at most %d characters", maxPrefixRunes)
	}
	if strings.ContainsAny(c.Prefix, "\r\n\t") {
		return errors.New("the voice channel prefix must be one line")
	}
	return nil
}

func (c LadderConfig) roomName(number int) string { return fmt.Sprintf("%s%d", c.Prefix, number) }

type configStore struct {
	docs *framework.FeatureDocuments
}

func (s *configStore) get(ctx context.Context, root id.RoomID) (LadderConfig, bool, error) {
	var cfg LadderConfig
	ok, err := s.docs.Get(ctx, string(root), &cfg)
	if err != nil || !ok {
		return LadderConfig{}, ok, err
	}
	if cfg.RootID != string(root) {
		return LadderConfig{}, false, errors.New("stored voice ladder does not match its root Space")
	}
	if err := cfg.normalize(); err != nil {
		return LadderConfig{}, false, err
	}
	return cfg, true, nil
}

func (s *configStore) put(ctx context.Context, cfg LadderConfig) error {
	if err := cfg.normalize(); err != nil {
		return err
	}
	return s.docs.Put(ctx, cfg.RootID, cfg)
}

func (s *configStore) list(ctx context.Context) ([]LadderConfig, error) {
	items, err := s.docs.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]LadderConfig, 0, len(items))
	for _, item := range items {
		var cfg LadderConfig
		if err := json.Unmarshal(item.Value, &cfg); err != nil {
			continue
		}
		if item.Key != "" && cfg.RootID == "" {
			cfg.RootID = item.Key
		}
		if err := cfg.normalize(); err != nil {
			continue
		}
		out = append(out, cfg)
	}
	return out, nil
}
