// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	if !exists || len(cfg.Destinations) == 0 {
		return framework.Response{}, errors.New("configure at least one destination sub-Space before enabling")
	}
	if err := f.validateConfig(ctx, c.Target.ID, &cfg); err != nil {
		return framework.Response{}, err
	}
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, true); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms enabled for %s.\nPrefix: %s\nDestinations: %s", c.Target.ID, cfg.Prefix, f.destinationList(cfg))}, nil
}

func (f *Feature) cmdDisable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, setting.Config, false); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms disabled for %s. Existing rooms still expire and can be closed.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg, enabled := setting.Config, setting.Enabled
	channels := make([]string, 0, len(cfg.RequestChannels))
	for _, ch := range cfg.RequestChannels {
		scope := "global"
		if ch.SubspaceID != "" {
			scope = "sub-Space " + ch.SubspaceID
		}
		channels = append(channels, fmt.Sprintf("%s -> %s", ch.RoomID, scope))
	}
	records, _ := f.listRecords(ctx)
	active := 0
	for _, rec := range records {
		if rec.SpaceID == string(c.Target.ID) && !rec.Closing {
			active++
		}
	}
	channelText := "none"
	if len(channels) > 0 {
		channelText = strings.Join(channels, "; ")
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms for %s\nEnabled: %t\nPrefix: %s\nDestinations: %s\nRequest channels: %s\nActive rooms: %d",
		c.Target.ID, enabled, cfg.Prefix, f.destinationList(cfg), channelText, active)}, nil
}

func (f *Feature) cmdDestinationAdd(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	node, err := f.resolveSpaceNode(ctx, c.Target.ID, c.Arguments.String("subspace"), true)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.validateDestinationNode(node); err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	if !cfg.hasDestination(string(node.RoomID)) {
		cfg.Destinations = append(cfg.Destinations, string(node.RoomID))
	}
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Added destination sub-Space %s (%s) to %s.", node.RoomID, displayName(node.Info), c.Target.ID)}, nil
}

func (f *Feature) cmdDestinationRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		return framework.Response{}, errors.New("no destination sub-Spaces are configured")
	}
	cfg := setting.Config
	dest, err := f.matchConfiguredDestination(ctx, cfg, c.Arguments.String("subspace"))
	if err != nil {
		return framework.Response{}, err
	}
	cfg.removeDestination(string(dest))
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Removed destination sub-Space %s from %s. Active rooms keep their existing placement until closed or moved.", dest, c.Target.ID)}, nil
}

func (f *Feature) cmdRequestChannelSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	channelNode, err := f.resolveSpaceNode(ctx, c.Target.ID, c.Arguments.String("room"), false)
	if err != nil {
		return framework.Response{}, err
	}
	records, _ := f.listRecords(ctx)
	if _, managed := recordByRoom(records, channelNode.RoomID); managed {
		return framework.Response{}, errors.New("a temporary voice room cannot be used as a request channel")
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	subspaceArg := strings.TrimSpace(c.Arguments.String("subspace"))
	subspaceID := ""
	scopeText := "any configured destination sub-Space"
	if subspaceArg != "" {
		resolved, _, err := f.resolveConfiguredDestination(ctx, c.Target.ID, cfg, subspaceArg)
		if err != nil {
			return framework.Response{}, err
		}
		subspaceID = string(resolved)
		scopeText = "sub-Space " + subspaceID
	}
	claimedBy, err := f.channelClaimedElsewhere(string(channelNode.RoomID), string(c.Target.ID))
	if err != nil {
		return framework.Response{}, err
	}
	if claimedBy != "" {
		return framework.Response{}, fmt.Errorf("request channel %s is already configured for Space %s", channelNode.RoomID, claimedBy)
	}
	cfg.setRequestChannel(string(channelNode.RoomID), subspaceID)
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Request channel %s (%s) for %s now creates voice rooms in %s.", channelNode.RoomID, displayName(channelNode.Info), c.Target.ID, scopeText)}, nil
}

func (f *Feature) cmdRequestChannelRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		return framework.Response{}, errors.New("no request channels are configured")
	}
	cfg := setting.Config
	roomID, err := f.matchConfiguredChannel(ctx, cfg, c.Arguments.String("room"))
	if err != nil {
		return framework.Response{}, err
	}
	cfg.removeRequestChannel(string(roomID))
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Removed request channel %s from %s.", roomID, c.Target.ID)}, nil
}

func (f *Feature) cmdPrefixSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	prefix := strings.TrimSpace(c.Arguments.String("prefix"))
	if prefix == "" || len([]rune(prefix)) > maxPrefixRunes || strings.IndexFunc(prefix, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' || r == 0 || r == 0x7f }) >= 0 {
		return framework.Response{}, fmt.Errorf("prefix must be 1-%d printable characters without whitespace", maxPrefixRunes)
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	cfg.Prefix = prefix
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice-room name prefix for %s set to %q.", c.Target.ID, prefix)}, nil
}

func (f *Feature) validateConfig(parent context.Context, spaceID id.RoomID, cfg *SpaceConfig) error {
	cfg.normalize()
	if len(cfg.Destinations) == 0 {
		return errors.New("no destination sub-Space is configured")
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	for _, dest := range cfg.Destinations {
		node, err := f.findTreeNode(ctx, spaceID, id.RoomID(dest), true)
		if err != nil {
			return err
		}
		if err := f.validateDestinationNode(node); err != nil {
			return err
		}
	}
	seenScope := map[string]string{}
	for _, ch := range cfg.RequestChannels {
		if _, err := f.findTreeNode(ctx, spaceID, id.RoomID(ch.RoomID), false); err != nil {
			return err
		}
		if ch.SubspaceID != "" && !cfg.hasDestination(ch.SubspaceID) {
			return fmt.Errorf("request channel %s references unconfigured sub-Space %s", ch.RoomID, ch.SubspaceID)
		}
		if other, exists := seenScope[ch.SubspaceID]; exists {
			return fmt.Errorf("request channel scope %q is used by both %s and %s", ch.SubspaceID, other, ch.RoomID)
		}
		seenScope[ch.SubspaceID] = ch.RoomID
	}
	return nil
}
