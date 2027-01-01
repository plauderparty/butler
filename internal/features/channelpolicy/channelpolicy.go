// SPDX-License-Identifier: GPL-3.0-or-later

// Package channelpolicy lets a target owner narrow which features and commands
// may be used in a specific channel. Policies never grant Matrix permissions;
// the framework always checks power levels first and then applies this policy.
package channelpolicy

import (
	"context"
	"errors"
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
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	for _, group := range []framework.CommandGroupSpec{
		{Path: []string{"channel"}, Summary: "Channel settings", Order: 50},
		{Path: []string{"channel", "policy"}, Summary: "Feature and command policies", Order: 10},
	} {
		if err := host.CommandGroup(group); err != nil {
			return err
		}
	}
	specs := []framework.CommandSpec{
		{
			Group: []string{"channel", "policy"}, Order: 10,
			Name: "show", Summary: "Show channel policies for one feature or all features", Default: true, HiddenFromChat: true,
			DirectOnly: true,
			Targets:    []framework.Kind{framework.KindRoom}, Effect: framework.EffectReadOnly,
			Parameters: []framework.Parameter{{Name: "feature", Summary: "Optional feature key to inspect", Type: framework.ParameterWord}},
			Handler:    f.cmdShow,
		},
		{
			Group: []string{"channel", "policy"}, Order: 20,
			Name: "allow", Summary: "Allow a feature in this channel, optionally only for comma-separated commands",
			DirectOnly: true,
			Targets:    []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{
				{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true},
				{Name: "commands", Summary: "Optional comma-separated command names; omit for all commands", Type: framework.ParameterWord},
			},
			Handler: f.cmdAllow,
		},
		{
			Group: []string{"channel", "policy"}, Order: 30,
			Name: "deny", Summary: "Disable a feature in this channel",
			DirectOnly: true,
			Targets:    []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdDeny,
		},
		{
			Group: []string{"channel", "policy"}, Order: 40,
			Name: "chat", Summary: "Set whether a feature may be used through natural-language chat in this channel",
			DirectOnly: true,
			Targets:    []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
			Parameters: []framework.Parameter{
				{Name: "feature", Summary: "Feature key", Type: framework.ParameterWord, Required: true},
				{Name: "mode", Summary: "Chat policy override", Type: framework.ParameterEnum, Required: true, Values: []string{framework.PolicyChatInherit, framework.PolicyChatAllow, framework.PolicyChatDeny}},
			},
			Handler: f.cmdChat,
		},
		{
			Group: []string{"channel", "policy"}, Order: 50,
			Name: "reset", Summary: "Remove a channel policy override for a feature",
			DirectOnly: true,
			Targets:    []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange,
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

func (f *Feature) updatePolicy(
	ctx context.Context,
	c *framework.CommandContext,
	feature string,
	mutate func(*framework.Policy),
) (framework.Policy, error) {
	manifest, ok := f.host.FeatureManifest(feature)
	if !ok {
		return framework.Policy{}, fmt.Errorf("unknown feature %q", feature)
	}
	initial := framework.Policy{
		Feature:   feature,
		RoomID:    c.Target.ID,
		Allowed:   manifest.ChannelAccess != framework.ChannelAllowlist,
		Chat:      framework.PolicyChatInherit,
		ChangedBy: c.Actor,
	}
	return f.host.UpdateChannelPolicy(ctx, feature, c.Target.ID, initial, func(policy *framework.Policy) error {
		policy.ChangedBy = c.Actor
		mutate(policy)
		return nil
	})
}

func (f *Feature) cmdShow(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	label := f.host.TargetLabel(c.Target)
	if feature != "" {
		if err := f.validateFeature(feature, ""); err != nil {
			return framework.Response{}, err
		}
		policy, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID)
		if err != nil {
			return framework.Response{}, err
		}
		if !exists {
			return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s uses its default policy (no override).", label, feature)}, nil
		}
		return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s\nAllowed: %t\nCommands: %s\nChat: %s",
			label, feature, policy.Allowed, formatCommands(policy.Commands), policy.Chat)}, nil
	}
	var lines []string
	for _, manifest := range f.host.FeatureKeys() {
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
		return framework.Response{Text: fmt.Sprintf("Channel %s has no feature policy overrides.", label)}, nil
	}
	sort.Strings(lines)
	return framework.Response{Text: fmt.Sprintf("Channel %s policies:\n%s", label, strings.Join(lines, "\n"))}, nil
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
			if name == "" {
				continue
			}
			if err := f.validateFeature(feature, name); err != nil {
				return framework.Response{}, err
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			commands = append(commands, name)
		}
		sort.Strings(commands)
		if len(commands) == 0 {
			return framework.Response{}, fmt.Errorf("commands must contain at least one command name")
		}
	}
	if _, err := f.updatePolicy(ctx, c, feature, func(policy *framework.Policy) {
		policy.Allowed = true
		policy.Commands = commands
	}); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s allowed for commands: %s.", f.host.TargetLabel(c.Target), feature, formatCommands(commands))}, nil
}

func (f *Feature) cmdDeny(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	if _, err := f.updatePolicy(ctx, c, feature, func(policy *framework.Policy) {
		policy.Allowed = false
	}); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s disabled.", f.host.TargetLabel(c.Target), feature)}, nil
}

func (f *Feature) cmdChat(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	mode := c.Arguments.String("mode")
	manifest, _ := f.host.FeatureManifest(feature)
	if manifest.ChannelAccess == framework.ChannelAllowlist {
		if _, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID); err != nil {
			return framework.Response{}, err
		} else if !exists {
			return framework.Response{}, errors.New("allow the feature in this channel before changing its chat policy")
		}
	}
	if _, err := f.updatePolicy(ctx, c, feature, func(policy *framework.Policy) {
		policy.Chat = mode
	}); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s chat policy set to %s.", f.host.TargetLabel(c.Target), feature, mode)}, nil
}

func (f *Feature) cmdReset(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	feature := strings.TrimSpace(c.Arguments.String("feature"))
	if err := f.validateFeature(feature, ""); err != nil {
		return framework.Response{}, err
	}
	if _, exists, err := f.host.GetChannelPolicy(ctx, feature, c.Target.ID); err != nil {
		return framework.Response{}, err
	} else if !exists {
		return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s already uses its default policy.", f.host.TargetLabel(c.Target), feature)}, nil
	}
	if err := f.host.DeleteChannelPolicy(ctx, feature, c.Target.ID); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Channel %s: feature %s reset to its default policy.", f.host.TargetLabel(c.Target), feature)}, nil
}
