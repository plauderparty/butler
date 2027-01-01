// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) commands() []framework.CommandSpec {
	return []framework.CommandSpec{
		{
			Group: []string{"space", "auto-voice"}, Order: 10,
			Name: "enable", Summary: "Enable a numbered automatic voice-channel ladder in one subspace of this Space",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight: f.preflightEnable, HiddenFromChat: true,
			Parameters: []framework.Parameter{
				{Name: "subspace", Summary: "Destination (sub)Space name or room ID", Type: framework.ParameterWord, Required: true},
				{Name: "prefix", Summary: "Channel-name prefix (default voice-)", Type: framework.ParameterWord},
				{Name: "master", Summary: "Optional ordinary voice channel after which new channels are created", Type: framework.ParameterWord},
			},
			Handler: f.cmdEnable,
		},
		{
			Group: []string{"space", "auto-voice"}, Order: 20,
			Name: "disable", Summary: "Stop creating channels and drain the ladder when channels become empty",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectDestructive,
			Confirm:   "disable the automatic voice-channel ladder in {target}; occupied channels will be removed after they become empty",
			Preflight: f.preflightDisable, HiddenFromChat: true,
			Handler: f.cmdDisable,
		},
		{
			Group: []string{"space", "auto-voice"}, Order: 30,
			Name: "place", Summary: "Move a managed voice channel to another subspace and/or change its order",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight: f.preflightPlace, HiddenFromChat: true,
			Parameters: []framework.Parameter{
				{Name: "channel", Summary: "Managed channel name or room ID", Type: framework.ParameterWord, Required: true},
				{Name: "subspace", Summary: "Destination subspace name or room ID", Type: framework.ParameterWord, Required: true},
				{Name: "position", Summary: "Where to place the channel", Type: framework.ParameterEnum, Required: true, Values: []string{"first", "before", "after"}},
				{Name: "relative", Summary: "Managed channel used for before/after", Type: framework.ParameterWord},
			},
			Handler: f.cmdPlace,
		},
		{
			Group: []string{"space", "auto-voice"}, Order: 40,
			Name: "status", Summary: "Show the automatic voice-channel ladder and its current ready channel",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectReadOnly,
			HiddenFromChat: true, Handler: f.cmdStatus,
		},
	}
}

func (f *Feature) commandConfig(ctx context.Context, c *framework.CommandContext) (LadderConfig, error) {
	if c == nil || c.Target.Kind != framework.KindSpace || c.Target.ID == "" {
		return LadderConfig{}, errors.New("select a Space")
	}
	if f.host.Rooms().Protected(c.Target.ID) {
		return LadderConfig{}, framework.ErrProtectedRoom
	}
	if err := f.host.Rooms().RefreshMetadata(ctx, c.Target.ID); err != nil {
		return LadderConfig{}, errors.New("the Space is not currently available")
	}
	if !f.host.Authorize(ctx, c.Actor, framework.KindSpace, c.Target.ID, framework.Owner) {
		return LadderConfig{}, errors.New("you are not an owner of this Space")
	}
	cfg, ok, err := f.cfg.get(ctx, c.Target.ID)
	if err != nil {
		return LadderConfig{}, err
	}
	if !ok {
		return LadderConfig{}, errors.New("automatic voice channels are not configured in this Space")
	}
	return cfg, nil
}

func (f *Feature) resolveDescendant(ctx context.Context, root id.RoomID, ref string, kind framework.Kind) (id.RoomID, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("a destination is required")
	}
	kindName := "subspace"
	if kind == framework.KindRoom {
		kindName = "room"
	}
	if strings.HasPrefix(ref, "!") || strings.HasPrefix(ref, "#") {
		resolved, err := f.host.Rooms().ResolveRoom(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("that %s is not available", kindName)
		}
		ok, err := f.within(ctx, root, resolved)
		if err != nil || !ok {
			return "", fmt.Errorf("that %s is not inside this Space", kindName)
		}
		if info, ok := f.host.Rooms().Info(resolved); !ok || infoKind(info) != kind {
			return "", fmt.Errorf("that target is not a %s", kindName)
		}
		return resolved, nil
	}
	var matches []id.RoomID
	if kind == framework.KindSpace {
		if info, ok := f.host.Rooms().Info(root); ok && strings.EqualFold(strings.TrimSpace(info.Name), ref) {
			matches = append(matches, root)
		}
	}
	f.host.Spaces().Walk(ctx, root, func(item framework.WalkItem) bool {
		if infoKind(item.Child.Info) == kind && strings.EqualFold(strings.TrimSpace(item.Child.Info.Name), ref) {
			matches = append(matches, item.Child.RoomID)
		}
		return true
	})
	if len(matches) == 0 {
		return "", fmt.Errorf("no %s named %q is inside this Space", kindName, ref)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("more than one %s is named %q; use its room ID", kindName, ref)
	}
	return matches[0], nil
}

func infoKind(info framework.RoomInfo) framework.Kind {
	if info.Type == framework.RoomTypeSpace {
		return framework.KindSpace
	}
	return framework.KindRoom
}

func (f *Feature) resolveSpace(ctx context.Context, root id.RoomID, ref string) (id.RoomID, error) {
	return f.resolveDescendant(ctx, root, ref, framework.KindSpace)
}

func (f *Feature) resolveAnchor(ctx context.Context, root id.RoomID, ref string, managed map[id.RoomID]bool) (id.RoomID, error) {
	anchor, err := f.resolveDescendant(ctx, root, ref, framework.KindRoom)
	if err != nil || anchor == "" {
		return anchor, err
	}
	if managed[anchor] {
		return "", errors.New("the master channel must be an ordinary room, not one managed by the ladder")
	}
	return anchor, nil
}

func (f *Feature) validateEnable(ctx context.Context, c *framework.CommandContext) (LadderConfig, error) {
	if c == nil || c.Target.Kind != framework.KindSpace || c.Target.ID == "" {
		return LadderConfig{}, errors.New("select a Space")
	}
	root := c.Target.ID
	if err := f.host.Rooms().RefreshMetadata(ctx, root); err != nil {
		return LadderConfig{}, errors.New("the Space is not currently available")
	}
	if !f.host.Authorize(ctx, c.Actor, framework.KindSpace, root, framework.Owner) {
		return LadderConfig{}, errors.New("you are not an owner of this Space")
	}
	rootInfo, ok := f.host.Rooms().Info(root)
	if !ok || rootInfo.Type != framework.RoomTypeSpace {
		return LadderConfig{}, errors.New("select a Space")
	}
	target, err := f.resolveSpace(ctx, root, c.Arguments.String("subspace"))
	if err != nil {
		return LadderConfig{}, err
	}
	if err := f.host.Rooms().RefreshMetadata(ctx, target); err != nil {
		return LadderConfig{}, errors.New("the destination Space is not currently available")
	}
	if !f.host.Authorize(ctx, c.Actor, framework.KindSpace, target, framework.Owner) {
		return LadderConfig{}, errors.New("you are not an owner of the destination Space")
	}
	targetInfo, _ := f.host.Rooms().Info(target)
	if !framework.CanSendEvent(targetInfo, f.host.UserID(), event.StateSpaceChild) {
		return LadderConfig{}, errors.New("Butler cannot link channels in the destination Space")
	}
	cfg := LadderConfig{
		RootID: string(root), TargetID: string(target), Prefix: c.Arguments.String("prefix"),
		OwnerID: string(c.Actor), Enabled: true,
	}
	if err := cfg.normalize(); err != nil {
		return LadderConfig{}, err
	}
	markers, err := f.discover(ctx, true)
	if err != nil {
		return LadderConfig{}, err
	}
	managed := f.managedSet(markers, root)
	anchor, err := f.resolveAnchor(ctx, root, c.Arguments.String("master"), managed)
	if err != nil {
		return LadderConfig{}, err
	}
	cfg.AnchorID = string(anchor)
	existing, exists, err := f.cfg.get(ctx, root)
	if err != nil {
		return LadderConfig{}, err
	}
	if exists && existing.Enabled {
		return LadderConfig{}, errors.New("automatic voice channels are already enabled in this Space; disable them before reconfiguring")
	}
	if exists && len(managed) > 0 {
		return LadderConfig{}, errors.New("the previous ladder is still draining; wait until its channels are gone before reconfiguring")
	}
	return cfg, nil
}

func (f *Feature) preflightEnable(ctx context.Context, c *framework.CommandContext) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.validateEnable(ctx, c)
	return err
}

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, err := f.validateEnable(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.cfg.put(ctx, cfg); err != nil {
		return framework.Response{}, fmt.Errorf("save voice-channel configuration: %w", err)
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Automatic voice channels are enabled in %s with prefix %q. Butler will create %q when ready.", f.host.Label(framework.KindSpace, id.RoomID(cfg.TargetID)), cfg.Prefix, cfg.roomName(1))}, nil
}

func (f *Feature) preflightDisable(ctx context.Context, c *framework.CommandContext) error {
	cfg, err := f.commandConfig(ctx, c)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return errors.New("automatic voice channels are already disabled in this Space")
	}
	return nil
}

func (f *Feature) cmdDisable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, err := f.commandConfig(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if !cfg.Enabled {
		return framework.Response{}, errors.New("automatic voice channels are already disabled in this Space")
	}
	cfg.Enabled = false
	if err := f.cfg.put(ctx, cfg); err != nil {
		return framework.Response{}, fmt.Errorf("save voice-channel configuration: %w", err)
	}
	f.Wake()
	return framework.Response{Text: "Automatic voice channels are disabled. No new channels will be created; existing channels will be removed after they become empty."}, nil
}

func (f *Feature) validatePlace(ctx context.Context, c *framework.CommandContext) (LadderConfig, roomFact, id.RoomID, string, error) {
	cfg, err := f.commandConfig(ctx, c)
	if err != nil {
		return LadderConfig{}, roomFact{}, "", "", err
	}
	if !cfg.Enabled {
		return LadderConfig{}, roomFact{}, "", "", errors.New("enable automatic voice channels before moving a channel")
	}
	root := id.RoomID(cfg.RootID)
	room, err := f.resolveManagedRoom(ctx, cfg, c.Arguments.String("channel"))
	if err != nil {
		return LadderConfig{}, roomFact{}, "", "", err
	}
	dest, err := f.resolveSpace(ctx, root, c.Arguments.String("subspace"))
	if err != nil {
		return LadderConfig{}, roomFact{}, "", "", err
	}
	if err := f.host.Rooms().RefreshMetadata(ctx, dest); err != nil {
		return LadderConfig{}, roomFact{}, "", "", errors.New("the destination Space is not currently available")
	}
	if !f.host.Authorize(ctx, c.Actor, framework.KindSpace, dest, framework.Owner) {
		return LadderConfig{}, roomFact{}, "", "", errors.New("you are not an owner of the destination Space")
	}
	destInfo, _ := f.host.Rooms().Info(dest)
	if !framework.CanSendEvent(destInfo, f.host.UserID(), event.StateSpaceChild) {
		return LadderConfig{}, roomFact{}, "", "", errors.New("Butler cannot link channels in the destination Space")
	}
	position := c.Arguments.String("position")
	relative := id.RoomID("")
	if position == "before" || position == "after" {
		relRef := c.Arguments.String("relative")
		if strings.TrimSpace(relRef) == "" {
			return LadderConfig{}, roomFact{}, "", "", errors.New("before/after requires another managed channel")
		}
		rel, err := f.resolveManagedRoom(ctx, cfg, relRef)
		if err != nil {
			return LadderConfig{}, roomFact{}, "", "", err
		}
		if rel.ID == room.ID {
			return LadderConfig{}, roomFact{}, "", "", errors.New("a channel cannot be positioned relative to itself")
		}
		relative = rel.ID
	}
	children := f.host.Spaces().Children(dest)
	managed := f.managedSet(nil, root)
	order, err := orderForPosition(children, managed, room.ID, position, relative)
	if err != nil {
		return LadderConfig{}, roomFact{}, "", "", err
	}
	return cfg, room, dest, order, nil
}

func (f *Feature) preflightPlace(ctx context.Context, c *framework.CommandContext) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _, _, _, err := f.validatePlace(ctx, c)
	return err
}

func (f *Feature) cmdPlace(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, room, dest, order, err := f.validatePlace(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	move := pendingMove{RootID: cfg.RootID, RoomID: string(room.ID), DestID: string(dest), Order: order}
	if err := f.moves.put(ctx, move); err != nil {
		return framework.Response{}, fmt.Errorf("save voice-channel move: %w", err)
	}
	if err := f.completeMove(ctx, move); err != nil {
		f.Wake()
		return framework.Response{}, fmt.Errorf("%w; Butler will retry the incomplete move", err)
	}
	if err := f.moves.delete(ctx, room.ID); err != nil {
		return framework.Response{}, fmt.Errorf("the channel moved, but clearing the move record failed: %w", err)
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Placed %q in %s.", room.Info.Name, f.host.Label(framework.KindSpace, dest))}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg, err := f.commandConfig(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	markers, err := f.discover(ctx, true)
	if err != nil {
		return framework.Response{}, err
	}
	rooms, err := f.facts(ctx, id.RoomID(cfg.RootID), markers)
	if err != nil {
		return framework.Response{}, err
	}
	lines := []string{fmt.Sprintf("Automatic voice channels: %s (prefix %q)", map[bool]string{true: "enabled", false: "draining"}[cfg.Enabled], cfg.Prefix)}
	for _, room := range rooms {
		state := "unknown"
		switch {
		case room.InUse:
			state = "in use"
		case room.Frozen:
			state = "retiring"
		case room.EmptyFor:
			state = "empty"
		}
		lines = append(lines, fmt.Sprintf("- #%d %s: %s", room.Marker.Number, room.Info.Name, state))
	}
	if len(rooms) == 0 {
		lines = append(lines, "No managed channels yet.")
	}
	return framework.Response{Text: strings.Join(lines, "\n")}, nil
}
