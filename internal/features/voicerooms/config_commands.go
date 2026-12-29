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

// textChannelChoices lists usable request channels inside a Space for
// framework-generated clarification messages. It uses the same verified tree
// and validation rules as setup itself.
func (f *Feature) textChannelChoices(ctx context.Context, spaceID id.RoomID) []string {
	seen := make(map[string]bool)
	var out []string
	for _, node := range f.host.Spaces().Tree(ctx, framework.KindSpace, spaceID) {
		if node.RoomID == spaceID || node.Kind != framework.KindRoom || node.Info.Kind() == framework.RoomTypeCall {
			continue
		}
		if err := f.validateSpaceNode(node, spaceID, false); err != nil {
			continue
		}
		label := strings.TrimSpace(framework.RoomLabel(node.Info))
		key := strings.ToLower(label)
		if label == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, label)
	}
	return out
}

func (f *Feature) resolveSetupTargets(ctx context.Context, c *framework.CommandContext) (framework.Node, framework.Node, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Node{}, framework.Node{}, err
	}
	destArg := strings.TrimSpace(c.Arguments.String("subspace"))
	var destNode framework.Node
	var err error
	if destArg == "" {
		destNode, err = f.findTreeNode(ctx, c.Target.ID, c.Target.ID, true)
	} else {
		destNode, err = f.resolveSpaceNode(ctx, c.Target.ID, destArg, true)
	}
	if err != nil {
		return framework.Node{}, framework.Node{}, err
	}
	if err := f.validateDestinationNode(destNode); err != nil {
		return framework.Node{}, framework.Node{}, err
	}
	roomArg := strings.TrimSpace(c.Arguments.String("room"))
	var channelNode framework.Node
	switch {
	case roomArg != "":
		channelNode, err = f.resolveSpaceNode(ctx, c.Target.ID, roomArg, false)
		if err != nil {
			return framework.Node{}, framework.Node{}, fmt.Errorf("resolve request channel: %w", err)
		}
	case c.InDM || c.SourceRoom == "":
		channels := f.textChannelChoices(ctx, c.Target.ID)
		if len(channels) > 0 {
			return framework.Node{}, framework.Node{}, fmt.Errorf("which text channel should accept voice-room requests? Available in %s: %s", f.spaceLabel(c.Target.ID), strings.Join(channels, ", "))
		}
		return framework.Node{}, framework.Node{}, errors.New("name the request channel in direct chats, for example with its name, #alias:server or room ID")
	default:
		channelNode, err = f.findTreeNode(ctx, c.Target.ID, c.SourceRoom, false)
		if err != nil {
			return framework.Node{}, framework.Node{}, fmt.Errorf("this channel must belong to the Space: %w", err)
		}
	}
	if err := f.validateSpaceNode(channelNode, c.Target.ID, false); err != nil {
		return framework.Node{}, framework.Node{}, err
	}
	records, _ := f.listRecords(ctx)
	if _, managed := recordByRoom(records, channelNode.RoomID); managed {
		return framework.Node{}, framework.Node{}, errors.New("a temporary voice room cannot be used as a request channel")
	}
	claimedBy, err := f.channelClaimedElsewhere(string(channelNode.RoomID), string(c.Target.ID))
	if err != nil {
		return framework.Node{}, framework.Node{}, err
	}
	if claimedBy != "" {
		return framework.Node{}, framework.Node{}, fmt.Errorf("request channel %s is already configured for Space %s", f.roomLabel(channelNode.RoomID), f.spaceLabel(id.RoomID(claimedBy)))
	}
	return destNode, channelNode, nil
}

func (f *Feature) preflightSetup(ctx context.Context, c *framework.CommandContext) error {
	_, _, err := f.resolveSetupTargets(ctx, c)
	return err
}

func (f *Feature) cmdSetup(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	destNode, channelNode, err := f.resolveSetupTargets(ctx, c)
	if err != nil {
		return framework.Response{}, err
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

func (f *Feature) preflightEnable(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.resolveEnableConfig(ctx, c)
	return err
}

// resolveEnableConfig is the single validation path for enabling voice rooms,
// shared by preflight and the handler.
func (f *Feature) resolveEnableConfig(ctx context.Context, c *framework.CommandContext) (SpaceConfig, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return SpaceConfig{}, err
	}
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return SpaceConfig{}, err
	}
	cfg := setting.Config
	if !exists || len(cfg.Destinations) == 0 {
		return SpaceConfig{}, errors.New("configure a destination Space first, for example with voice-rooms setup")
	}
	if err := f.validateConfig(ctx, c.Target.ID, &cfg); err != nil {
		return SpaceConfig{}, err
	}
	return cfg, nil
}

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	cfg, err := f.resolveEnableConfig(ctx, c)
	if err != nil {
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
			scope = "Space " + f.spaceLabel(id.RoomID(ch.SubspaceID))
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
		if c.InDM {
			next = "Next: run setup and name the request channel."
		} else {
			next = "Next: run setup in a request channel or add a destination Space."
		}
	case !enabled:
		next = "Next: enable voice rooms for this Space."
	case len(cfg.RequestChannels) == 0:
		next = "Next: configure a request channel with request-channel-set."
	}
	return framework.Response{Text: fmt.Sprintf("Temporary voice rooms for %s\nEnabled: %t\nPrefix: %s\nDestinations: %s\nRequest channels: %s\nActive rooms: %d\n%s",
		f.host.TargetLabel(c.Target), enabled, cfg.Prefix, f.destinationList(cfg), channelText, active, next)}, nil
}

func (f *Feature) destinationAddTarget(ctx context.Context, c *framework.CommandContext) (framework.Node, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Node{}, err
	}
	node, err := f.resolveSpaceNode(ctx, c.Target.ID, c.Arguments.String("subspace"), true)
	if err != nil {
		return framework.Node{}, err
	}
	if err := f.validateDestinationNode(node); err != nil {
		return framework.Node{}, err
	}
	return node, nil
}

func (f *Feature) preflightDestinationAdd(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.destinationAddTarget(ctx, c)
	return err
}

func (f *Feature) cmdDestinationAdd(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	node, err := f.destinationAddTarget(ctx, c)
	if err != nil {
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
	return framework.Response{Text: fmt.Sprintf("Added destination Space %s to %s.", framework.RoomLabel(node.Info), f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) destinationRemoveTarget(ctx context.Context, c *framework.CommandContext) (id.RoomID, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return "", err
	}
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", errors.New("no destination Spaces are configured")
	}
	return f.matchConfiguredDestination(ctx, setting.Config, c.Arguments.String("subspace"))
}

func (f *Feature) preflightDestinationRemove(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.destinationRemoveTarget(ctx, c)
	return err
}

func (f *Feature) cmdDestinationRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	dest, err := f.destinationRemoveTarget(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		return framework.Response{}, errors.New("no destination Spaces are configured")
	}
	cfg := setting.Config
	if !cfg.hasDestination(string(dest)) {
		return framework.Response{}, errors.New("destination Space is no longer configured")
	}
	cfg.removeDestination(string(dest))
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Removed destination Space %s from %s. Active rooms keep their existing placement until closed or moved.", f.spaceLabel(dest), f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) requestChannelSetTarget(ctx context.Context, c *framework.CommandContext) (framework.Node, string, string, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return framework.Node{}, "", "", err
	}
	channelNode, err := f.resolveSpaceNode(ctx, c.Target.ID, c.Arguments.String("room"), false)
	if err != nil {
		return framework.Node{}, "", "", err
	}
	records, _ := f.listRecords(ctx)
	if _, managed := recordByRoom(records, channelNode.RoomID); managed {
		return framework.Node{}, "", "", errors.New("a temporary voice room cannot be used as a request channel")
	}
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Node{}, "", "", err
	}
	cfg := setting.Config
	subspaceArg := strings.TrimSpace(c.Arguments.String("subspace"))
	subspaceID := ""
	scopeText := "any configured destination Space"
	if subspaceArg != "" {
		resolved, resolvedName, err := f.resolveConfiguredDestination(ctx, c.Target.ID, cfg, subspaceArg)
		if err != nil {
			return framework.Node{}, "", "", err
		}
		subspaceID = string(resolved)
		scopeText = "Space " + resolvedName
	}
	claimedBy, err := f.channelClaimedElsewhere(string(channelNode.RoomID), string(c.Target.ID))
	if err != nil {
		return framework.Node{}, "", "", err
	}
	if claimedBy != "" {
		return framework.Node{}, "", "", fmt.Errorf("request channel %s is already configured for Space %s", f.roomLabel(channelNode.RoomID), f.spaceLabel(id.RoomID(claimedBy)))
	}
	return channelNode, subspaceID, scopeText, nil
}

func (f *Feature) preflightRequestChannelSet(ctx context.Context, c *framework.CommandContext) error {
	_, _, _, err := f.requestChannelSetTarget(ctx, c)
	return err
}

func (f *Feature) cmdRequestChannelSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	channelNode, subspaceID, scopeText, err := f.requestChannelSetTarget(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	f.configMu.Lock()
	defer f.configMu.Unlock()
	setting, _, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	cfg := setting.Config
	cfg.setRequestChannel(string(channelNode.RoomID), subspaceID)
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Request channel %s for %s now creates voice rooms in %s.", framework.RoomLabel(channelNode.Info), f.host.TargetLabel(c.Target), scopeText)}, nil
}

func (f *Feature) requestChannelRemoveTarget(ctx context.Context, c *framework.CommandContext) (id.RoomID, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return "", err
	}
	setting, exists, err := f.loadSpaceConfig(ctx, c.Target.ID)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", errors.New("no request channels are configured")
	}
	return f.matchConfiguredChannel(ctx, setting.Config, c.Arguments.String("room"))
}

func (f *Feature) preflightRequestChannelRemove(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.requestChannelRemoveTarget(ctx, c)
	return err
}

func (f *Feature) cmdRequestChannelRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	roomID, err := f.requestChannelRemoveTarget(ctx, c)
	if err != nil {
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
	if _, ok := cfg.channelForRoom(string(roomID)); !ok {
		return framework.Response{}, errors.New("request channel is no longer configured")
	}
	cfg.removeRequestChannel(string(roomID))
	if err := f.saveSpaceConfig(ctx, c.Target.ID, c.Actor, cfg, setting.Enabled); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Removed request channel %s from %s.", f.roomLabel(roomID), f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) prefixTarget(c *framework.CommandContext) (string, error) {
	if err := f.requireSpaceAdmin(c.Actor, c.Target.ID); err != nil {
		return "", err
	}
	prefix := strings.TrimSpace(c.Arguments.String("prefix"))
	if prefix == "" || len([]rune(prefix)) > maxPrefixRunes || strings.IndexFunc(prefix, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' || r == 0 || r == 0x7f }) >= 0 {
		return "", fmt.Errorf("prefix must be 1-%d printable characters without whitespace", maxPrefixRunes)
	}
	return prefix, nil
}

func (f *Feature) preflightPrefixSet(_ context.Context, c *framework.CommandContext) error {
	_, err := f.prefixTarget(c)
	return err
}

func (f *Feature) cmdPrefixSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	prefix, err := f.prefixTarget(c)
	if err != nil {
		return framework.Response{}, err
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
		return errors.New("no destination Space is configured")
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
			return fmt.Errorf("request channel %s references unconfigured Space %s", f.roomLabel(id.RoomID(ch.RoomID)), f.spaceLabel(id.RoomID(ch.SubspaceID)))
		}
		if other, exists := seenScope[ch.SubspaceID]; exists {
			scope := "global"
			if ch.SubspaceID != "" {
				scope = "Space " + f.spaceLabel(id.RoomID(ch.SubspaceID))
			}
			return fmt.Errorf("request channel scope %s is used by both %s and %s", scope, f.roomLabel(id.RoomID(other)), f.roomLabel(id.RoomID(ch.RoomID)))
		}
		seenScope[ch.SubspaceID] = ch.RoomID
	}
	return nil
}
