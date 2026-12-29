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

func (f *Feature) cmdSetup(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	if c.InDM || c.SourceRoom == "" {
		return framework.Response{}, errors.New("run setup in the channel that should accept voice-room requests")
	}
	destNode, err := f.resolveSpaceNode(ctx, c.Target.ID, c.Arguments.String("subspace"), true)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.validateDestinationNode(destNode); err != nil {
		return framework.Response{}, err
	}
	channelNode, err := f.findTreeNode(ctx, c.Target.ID, c.SourceRoom, false)
	if err != nil {
		return framework.Response{}, fmt.Errorf("this channel must belong to the Space: %w", err)
	}
	if err := f.validateSpaceNode(channelNode, c.Target.ID, false); err != nil {
		return framework.Response{}, err
	}
	records, _ := f.listRecords(ctx)
	if _, managed := recordByRoom(records, channelNode.RoomID); managed {
		return framework.Response{}, errors.New("a temporary voice room cannot be used as a request channel")
	}
	claimedBy, err := f.channelClaimedElsewhere(string(channelNode.RoomID), string(c.Target.ID))
	if err != nil {
		return framework.Response{}, err
	}
	if claimedBy != "" {
		return framework.Response{}, fmt.Errorf("request channel %s is already configured for Space %s", f.roomLabel(channelNode.RoomID), f.spaceLabel(id.RoomID(claimedBy)))
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	if !cfg.hasDestination(string(destNode.RoomID)) {
		cfg.Destinations = append(cfg.Destinations, string(destNode.RoomID))
	}
	cfg.setRequestChannel(string(channelNode.RoomID), "")
	if err := f.validateConfig(ctx, c.Target.ID, &cfg); err != nil {
		return framework.Response{}, err
	}
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, true); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms are ready for %s. Requests in %s create rooms in %s. Prefix: %s.",
		f.host.TargetLabel(c.Target), framework.RoomLabel(channelNode.Info), framework.RoomLabel(destNode.Info), cfg.Prefix)}, nil
}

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
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms enabled for %s.\nPrefix: %s\nDestinations: %s", f.host.TargetLabel(c.Target), cfg.Prefix, f.destinationList(cfg))}, nil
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
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms disabled for %s. Existing rooms still expire and can be closed.", f.host.TargetLabel(c.Target))}, nil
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
			scope = "sub-Space " + f.spaceLabel(id.RoomID(ch.SubspaceID))
		}
		channels = append(channels, fmt.Sprintf("%s -> %s", f.roomLabel(id.RoomID(ch.RoomID)), scope))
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
	next := "Voice rooms are ready."
	switch {
	case len(cfg.Destinations) == 0:
		next = "Next: run setup in a request channel or add a destination sub-Space."
	case !enabled:
		next = "Next: enable voice rooms for this Space."
	case len(cfg.RequestChannels) == 0:
		next = "Next: configure a request channel with request-channel-set."
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms for %s\nEnabled: %t\nPrefix: %s\nDestinations: %s\nRequest channels: %s\nActive rooms: %d\n%s",
		f.host.TargetLabel(c.Target), enabled, cfg.Prefix, f.destinationList(cfg), channelText, active, next)}, nil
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
	return framework.Response{Text: fmt.Sprintf("Added destination sub-Space %s to %s.", framework.RoomLabel(node.Info), f.host.TargetLabel(c.Target))}, nil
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
	return framework.Response{Text: fmt.Sprintf("Removed destination sub-Space %s from %s. Active rooms keep their existing placement until closed or moved.", f.spaceLabel(dest), f.host.TargetLabel(c.Target))}, nil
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
		resolved, resolvedName, err := f.resolveConfiguredDestination(ctx, c.Target.ID, cfg, subspaceArg)
		if err != nil {
			return framework.Response{}, err
		}
		subspaceID = string(resolved)
		scopeText = "sub-Space " + resolvedName
	}
	claimedBy, err := f.channelClaimedElsewhere(string(channelNode.RoomID), string(c.Target.ID))
	if err != nil {
		return framework.Response{}, err
	}
	if claimedBy != "" {
		return framework.Response{}, fmt.Errorf("request channel %s is already configured for Space %s", f.roomLabel(channelNode.RoomID), f.spaceLabel(id.RoomID(claimedBy)))
	}
	cfg.setRequestChannel(string(channelNode.RoomID), subspaceID)
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Request channel %s for %s now creates voice rooms in %s.", framework.RoomLabel(channelNode.Info), f.host.TargetLabel(c.Target), scopeText)}, nil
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
	return framework.Response{Text: fmt.Sprintf("Removed request channel %s from %s.", f.roomLabel(roomID), f.host.TargetLabel(c.Target))}, nil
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
	return framework.Response{Text: fmt.Sprintf("Temporary voice-room name prefix for %s set to %q.", f.host.TargetLabel(c.Target), prefix)}, nil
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
			return fmt.Errorf("request channel %s references unconfigured sub-Space %s", f.roomLabel(id.RoomID(ch.RoomID)), f.spaceLabel(id.RoomID(ch.SubspaceID)))
		}
		if other, exists := seenScope[ch.SubspaceID]; exists {
			scope := "global"
			if ch.SubspaceID != "" {
				scope = "sub-Space " + f.spaceLabel(id.RoomID(ch.SubspaceID))
			}
			return fmt.Errorf("request channel scope %s is used by both %s and %s", scope, f.roomLabel(id.RoomID(other)), f.roomLabel(id.RoomID(ch.RoomID)))
		}
		seenScope[ch.SubspaceID] = ch.RoomID
	}
	return nil
}
