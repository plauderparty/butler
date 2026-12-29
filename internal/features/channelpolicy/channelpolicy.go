// SPDX-License-Identifier: GPL-3.0-or-later

// Package channelpolicy lets a target owner narrow which features and commands
// may be used in a specific channel. Policies never grant Matrix permissions;
// the framework always checks power levels first and then applies this policy.
package channelpolicy

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/plauderparty/butler/internal/framework"
)

const Key = "channel-policy"

type Feature struct {
	host *framework.Host
}

func New() *Feature { return &Feature{} }

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Channel feature policy",
		Description: "Allow, deny, reset or restrict feature commands and chat per channel.",
		Role:        framework.Owner,
		// Policy management itself must never be driveable through the AI.
		Chat: framework.ChatPolicy{Mode: framework.ChatDisabled},
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	specs := []framework.CommandSpec{
		{
			Name: "show", Summary: "Show channel policies for one feature or all features", Default: true,
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectReadOnly,
			Parameters: []framework.Parameter{{Name: "feature", Summary: "Optional feature key to inspect", Type: framework.ParameterWord}},
			Handler:    f.cmdShow,
		},
		{
			Name: "allow", Summary: "Allow a feature in this channel, optionally only for comma-separated commands",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{
				{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true},
				{Name: "commands", Summary: "Optional comma-separated command names; omit for all commands", Type: framework.ParameterWord},
			},
			Handler: f.cmdAllow,
		},
		{
			Name: "deny", Summary: "Disable a feature in this channel",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdDeny,
		},
		{
			Name: "chat", Summary: "Set whether a feature may be used through natural-language chat in this channel",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{
				{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true},
				{Name: "mode", Summary: "Chat policy override", Type: framework.ParameterEnum, Required: true, Values: []string{"inherit", "allow", "deny"}},
			},
			Handler: f.cmdChat,
		},
		{
			Name: "reset", Summary: "Remove a channel policy override for a feature",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdReset,
		},
	}
	for _, spec := range specs {
		if err := host.Command(spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) validateFeature(key string, command string) error {
	if _, ok := f.host.FeatureManifest(key); !ok {
		return fmt.Errorf("unknown feature %q", key)
	}
	if command == "" {
		return nil
	}
	for _, name := range f.host.FeatureCommandNames(key) {
		if name == command {
			return nil
		}
	}
	return fmt.Errorf("feature %s has no command %q", key, command)
}

func (f *Feature) cmdShow(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if feature != "" {
		if err := f.validateFeature(feature, ""); err != nil {
			return framework.Response{}, err
		}
		policy, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID)
		if err != nil {
			return framework.Response{}, err
		}
		if !exists {
			return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s uses its default policy (no override).", c.Target.ID, feature)}, nil
		}
		return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s\nAllowed: %t\nCommands: %s\nChat: %s",
			c.Target.ID, feature, policy.Allowed, formatCommands(policy.Commands), policy.Chat)}, nil
	}
	var lines []string
	for _, manifest := range f.knownFeatures() {
		policy, exists, err := f.host.GetChannelPolicy(ctx, manifest, c.Target.ID)
		if err != nil {
			return framework.Response{}, err
		}
		if !exists {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: allowed=%t commands=%s chat=%s", manifest, policy.Allowed, formatCommands(policy.Commands), policy.Chat))
	}
	if len(lines) == 0 {
		return framework.Response{Text: fmt.Sprintf("Channel %s has no feature policy overrides.", c.Target.ID)}, nil
	}
	sort.Strings(lines)
	return framework.Response{Text: fmt.Sprintf("Channel %s policies:\n%s", c.Target.ID, strings.Join(lines, "\n"))}, nil
}

func (f *Feature) knownFeatures() []string {
	// Probe the compiled feature keys through the registry-backed host by
	// validating common entries lazily is not possible; keep discovery via
	// policy rows and the built-in list returned by FeatureKeys.
	return f.host.FeatureKeys()
}

func formatCommands(commands []string) string {
	if len(commands) == 0 {
		return "all"
	}
	return strings.Join(commands, ",")
}

func (f *Feature) cmdAllow(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	var commands []string
	raw := strings.TrimSpace(c.Arguments.String("commands"))
	if raw != "" && raw != "all" {
		seen := map[string]bool{}
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			if err := f.validateFeature(feature, name); err != nil {
				return framework.Response{}, err
			}
			seen[name] = true
			commands = append(commands, name)
		}
		sort.Strings(commands)
		if len(commands) == 0 {
			return framework.Response{}, fmt.Errorf("commands must contain at least one command name")
		}
	}
	existing, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	policy := framework.Policy{Feature: feature, RoomID: c.Target.ID, Allowed: true, Commands: commands, Chat: "inherit", ChangedBy: c.Actor}
	if exists {
		policy.Chat = existing.Chat
	}
	if err := f.host.SetChannelPolicy(ctx, policy); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s allowed for commands: %s.", c.Target.ID, feature, formatCommands(commands))}, nil
}

func (f *Feature) cmdDeny(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	existing, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	policy := framework.Policy{Feature: feature, RoomID: c.Target.ID, Allowed: false, Chat: "inherit", ChangedBy: c.Actor}
	if exists {
		policy.Commands = existing.Commands
		policy.Chat = existing.Chat
	}
	if err := f.host.SetChannelPolicy(ctx, policy); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s disabled.", c.Target.ID, feature)}, nil
}

func (f *Feature) cmdChat(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	mode := c.Arguments.String("mode")
	existing, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	policy := framework.Policy{Feature: feature, RoomID: c.Target.ID, Allowed: true, Chat: mode, ChangedBy: c.Actor}
	if exists {
		policy.Allowed = existing.Allowed
		policy.Commands = existing.Commands
	}
	if err := f.host.SetChannelPolicy(ctx, policy); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s chat policy set to %s.", c.Target.ID, feature, mode)}, nil
}

func (f *Feature) cmdReset(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	if err := f.host.DeleteChannelPolicy(ctx, feature, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s reset to its default policy.", c.Target.ID, feature)}, nil
}
