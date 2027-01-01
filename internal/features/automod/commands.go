// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) registerCommands() error {
	if err := f.host.CommandGroup(framework.CommandGroupSpec{
		Path: []string{"automod"}, Summary: "Automatic spam and flood moderation", Order: 58,
	}); err != nil {
		return err
	}
	presets := []string{string(PresetBalanced), string(PresetStrict), string(PresetLenient)}
	specs := []framework.CommandSpec{
		{
			Group: []string{"automod"}, Name: "enable", Order: 10, DirectOnly: true, HiddenFromChat: true,
			Targets: []framework.Kind{framework.KindSpace, framework.KindRoom}, Effect: framework.EffectChange,
			Summary:    "Enable automatic moderation for a Space community or standalone room",
			Confirm:    "enable automatic moderation in {target}",
			Parameters: []framework.Parameter{{Name: "preset", Summary: "Threshold preset", Type: framework.ParameterEnum, Required: true, Values: presets}},
			Applicable: func(ctx context.Context, c *framework.CommandContext) bool {
				if c == nil || c.Target.ID == "" {
					return false
				}
				if c.Target.Kind == framework.KindRoom && len(f.host.Moderation().Parents(c.Target.ID)) > 0 {
					return false
				}
				enabled, err := f.host.Enabled(c.Target.Kind, c.Target.ID)
				return err == nil && !enabled
			},
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.scopeInput(ctx, c)
				return err
			},
			Handler: f.cmdEnable,
		},
		{
			Group: []string{"automod"}, Name: "disable", Order: 20, DirectOnly: true, HiddenFromChat: true,
			Targets: []framework.Kind{framework.KindSpace, framework.KindRoom}, Effect: framework.EffectChange,
			Summary: "Disable automatic moderation; existing bans still expire normally",
			Confirm: "disable automatic moderation in {target}",
			Applicable: func(ctx context.Context, c *framework.CommandContext) bool {
				if c == nil || c.Target.ID == "" {
					return false
				}
				enabled, err := f.host.Enabled(c.Target.Kind, c.Target.ID)
				return err == nil && enabled
			},
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, err := f.disableScopeInput(c)
				return err
			},
			Handler: f.cmdDisable,
		},
		{
			Group: []string{"automod"}, Name: "policy", Order: 30, DirectOnly: true, HiddenFromChat: true,
			Targets: []framework.Kind{framework.KindSpace, framework.KindRoom}, Effect: framework.EffectChange,
			Summary:    "Change the threshold preset for an enabled community",
			Confirm:    "change automatic moderation thresholds in {target}",
			Parameters: []framework.Parameter{{Name: "preset", Summary: "Threshold preset", Type: framework.ParameterEnum, Required: true, Values: presets}},
			Applicable: func(ctx context.Context, c *framework.CommandContext) bool {
				if c == nil || c.Target.ID == "" {
					return false
				}
				enabled, err := f.host.Enabled(c.Target.Kind, c.Target.ID)
				return err == nil && enabled
			},
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.enabledScopeInput(ctx, c)
				return err
			},
			Handler: f.cmdPolicy,
		},
		{
			Group: []string{"automod"}, Name: "status", Order: 40, DirectOnly: true, HiddenFromChat: true,
			Targets: []framework.Kind{framework.KindSpace, framework.KindRoom}, Effect: framework.EffectReadOnly,
			Summary: "Show automatic moderation state and unresolved obligations",
			Handler: f.cmdStatus,
		},
		{
			Group: []string{"automod"}, Name: "lift", Order: 50, DirectOnly: true, HiddenFromChat: true,
			Targets: []framework.Kind{framework.KindSpace, framework.KindRoom}, Effect: framework.EffectChange,
			Summary:    "Lift active automatic bans for one user before their 24 hours expire",
			Confirm:    "lift active automatic bans for this user in {target}",
			Parameters: []framework.Parameter{{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true}},
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.liftInput(ctx, c)
				return err
			},
			Handler: f.cmdLift,
		},
	}
	for _, spec := range specs {
		if err := f.host.Command(spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) scopeInput(ctx context.Context, c *framework.CommandContext) (communityKey, Policy, error) {
	key, err := validateScopeInput(ctx, f.host, c.Target)
	if err != nil {
		return communityKey{}, Policy{}, err
	}
	policy, err := f.settingsConfig(c.Arguments.String("preset"))
	if err != nil {
		return communityKey{}, Policy{}, err
	}
	if err := f.checkOverlap(ctx, key); err != nil {
		return communityKey{}, Policy{}, err
	}
	return key, policy, nil
}

func (f *Feature) disableScopeInput(c *framework.CommandContext) (communityKey, error) {
	if c == nil || c.Target.ID == "" || f.host.Rooms().Protected(c.Target.ID) {
		return communityKey{}, errors.New("automatic moderation requires an accessible Space or room target")
	}
	if c.Target.Kind != framework.KindSpace && c.Target.Kind != framework.KindRoom {
		return communityKey{}, errors.New("automatic moderation requires a Space or standalone room")
	}
	key := communityKey{Kind: c.Target.Kind, ID: c.Target.ID}
	enabled, err := f.host.Enabled(key.Kind, key.ID)
	if err != nil {
		return communityKey{}, err
	}
	if !enabled {
		return communityKey{}, errors.New("automatic moderation is not enabled for this community")
	}
	return key, nil
}

func (f *Feature) enabledScopeInput(ctx context.Context, c *framework.CommandContext) (communityKey, Policy, error) {
	key, err := validateScopeInput(ctx, f.host, c.Target)
	if err != nil {
		return communityKey{}, Policy{}, err
	}
	enabled, err := f.host.Enabled(key.Kind, key.ID)
	if err != nil {
		return communityKey{}, Policy{}, err
	}
	if !enabled {
		return communityKey{}, Policy{}, errors.New("automatic moderation is not enabled for this community")
	}
	policy, err := f.settingsConfig(c.Arguments.String("preset"))
	if err != nil {
		return communityKey{}, Policy{}, err
	}
	return key, policy, nil
}

// checkOverlap keeps one warning and ban scope per user. An enabled Space and
// an enabled descendant Space would otherwise both claim the same messages.
func (f *Feature) checkOverlap(ctx context.Context, candidate communityKey) error {
	settings, err := f.host.Settings()
	if err != nil {
		return err
	}
	for _, setting := range settings {
		if !setting.Enabled {
			continue
		}
		other := communityKey{Kind: setting.TargetType, ID: setting.TargetID}
		if other == candidate {
			continue
		}
		if candidate.Kind == framework.KindSpace && other.Kind == framework.KindSpace &&
			(f.host.Moderation().Covers(candidate.ID, other.ID) || f.host.Moderation().Covers(other.ID, candidate.ID)) {
			return fmt.Errorf("automatic moderation is already configured for the overlapping Space %s", f.host.Label(other.Kind, other.ID))
		}
		if candidate.Kind == framework.KindRoom && other.Kind == framework.KindSpace && f.host.Moderation().Covers(other.ID, candidate.ID) {
			return fmt.Errorf("automatic moderation is already configured on the governing Space %s", f.host.Label(other.Kind, other.ID))
		}
		if candidate.Kind == framework.KindSpace && other.Kind == framework.KindRoom && f.host.Moderation().Covers(candidate.ID, other.ID) {
			return fmt.Errorf("automatic moderation is already configured for the standalone room %s inside that Space", f.host.Label(other.Kind, other.ID))
		}
	}
	return nil
}

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	key, policy, err := f.scopeInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if enabled, err := f.host.Enabled(key.Kind, key.ID); err == nil && enabled {
		return framework.Response{Text: fmt.Sprintf("Automatic moderation is already enabled for %s; use policy to change its preset.", f.host.TargetLabel(c.Target))}, nil
	}
	if err := f.host.SetEnabled(key.Kind, key.ID, true, policyConfig{Preset: policy.Preset}, c.Actor); err != nil {
		return framework.Response{}, err
	}
	if err := f.refreshPolicies(ctx); err != nil {
		return framework.Response{}, err
	}
	f.Wake()
	scopeDescription := "this standalone room"
	if key.Kind == framework.KindSpace {
		scopeDescription = "this Space community and all verified descendant Spaces and rooms"
	}
	return framework.Response{Text: fmt.Sprintf("Automatic moderation enabled for %s with the %s preset. It covers %s. Admins and owners are exempt; warnings expire silently after 10 minutes, and a further violation triggers a 24-hour ban.", f.host.TargetLabel(c.Target), policy.Preset, scopeDescription)}, nil
}

func (f *Feature) cmdDisable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	key, err := f.disableScopeInput(c)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.host.SetEnabled(key.Kind, key.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	if err := f.refreshPolicies(ctx); err != nil {
		return framework.Response{}, err
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Automatic moderation disabled for %s. Current detection windows and warnings are discarded. Bans Butler already issued still expire after 24 hours and their message removal continues.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdPolicy(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	key, policy, err := f.enabledScopeInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if err := f.host.SetEnabled(key.Kind, key.ID, true, policyConfig{Preset: policy.Preset}, c.Actor); err != nil {
		return framework.Response{}, err
	}
	if err := f.refreshPolicies(ctx); err != nil {
		return framework.Response{}, err
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Automatic moderation thresholds changed to %s for %s.", policy.Preset, f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	key, err := validateScopeInput(ctx, f.host, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	enabled, err := f.host.Enabled(key.Kind, key.ID)
	if err != nil {
		return framework.Response{}, err
	}
	var lines []string
	if !enabled {
		lines = append(lines, fmt.Sprintf("Automatic moderation is disabled for %s.", f.host.TargetLabel(c.Target)))
	} else {
		policy, _ := f.policyFor(key)
		if policy.Preset == "" {
			setting, _, _ := f.host.Setting(key.Kind, key.ID)
			policy, _ = decodePolicy(setting.Config)
		}
		lines = append(lines, fmt.Sprintf("Automatic moderation is enabled for %s with the %s preset.", f.host.TargetLabel(c.Target), policy.Preset))
		warnings := f.warningSnapshots(key)
		lines = append(lines, fmt.Sprintf("In-memory warnings: %d (they reset on restart and expire silently after 10 minutes).", len(warnings)))
		for i, warning := range warnings {
			if i >= 20 {
				lines = append(lines, fmt.Sprintf("… and %d more warnings.", len(warnings)-i))
				break
			}
			state := "delivered, expires " + warning.ExpiresAt.UTC().Format("15:04 UTC")
			if warning.Pending {
				state = "waiting for outbox delivery"
			}
			room := "unknown room"
			if warning.Room != "" {
				room = f.host.Label(framework.KindRoom, warning.Room)
			}
			lines = append(lines, fmt.Sprintf("• %s in %s: %s", warning.User, room, state))
		}
	}
	redactionDocs, err := f.redactions().List(ctx)
	if err != nil {
		return framework.Response{}, err
	}
	pendingRedactions := 0
	for _, doc := range redactionDocs {
		var obligation redactionObligation
		if json.Unmarshal(doc.Value, &obligation) == nil && obligation.CommunityKind == key.Kind && obligation.CommunityID == key.ID {
			pendingRedactions++
		}
	}
	if pendingRedactions > 0 {
		lines = append(lines, fmt.Sprintf("Pending redaction obligations: %d.", pendingRedactions))
	}
	docs, err := f.obligations().List(ctx)
	if err != nil {
		return framework.Response{}, err
	}
	now := f.now()
	active := 0
	for _, doc := range docs {
		obligation, err := decodeObligation(doc.Value)
		if err != nil || obligation.CommunityKind != key.Kind || obligation.CommunityID != key.ID {
			continue
		}
		active++
		state := "pending"
		switch {
		case obligation.LiftSettled:
			state = "lifted"
		case now.Before(obligation.ExpiresAt):
			state = "until " + obligation.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")
		default:
			state = "lift overdue"
		}
		purge := "pending"
		if obligation.PurgeSettled {
			purge = fmt.Sprintf("settled (%d redaction failures)", obligation.PurgeFailures)
		}
		line := fmt.Sprintf("• %s: ban %s, rooms %d, purge %s", obligation.UserID, state, len(obligation.AppliedRooms), purge)
		if obligation.LastError != "" {
			line += "; last error: " + obligation.LastError
		}
		lines = append(lines, line)
	}
	if active == 0 {
		lines = append(lines, "No active automatic ban or cleanup obligations.")
	}
	return framework.Response{Text: strings.Join(lines, "\n")}, nil
}

func (f *Feature) liftInput(ctx context.Context, c *framework.CommandContext) (communityKey, id.UserID, error) {
	key, err := validateScopeInput(ctx, f.host, c.Target)
	if err != nil {
		return communityKey{}, "", err
	}
	userID, err := f.resolveUser(c.Arguments.String("user"))
	if err != nil {
		return communityKey{}, "", err
	}
	docs, err := f.obligations().List(ctx)
	if err != nil {
		return communityKey{}, "", err
	}
	found := false
	for _, doc := range docs {
		obligation, err := decodeObligation(doc.Value)
		if err == nil && obligation.CommunityKind == key.Kind && obligation.CommunityID == key.ID &&
			obligation.UserID == userID && !obligation.LiftSettled {
			found = true
			break
		}
	}
	if !found {
		return communityKey{}, "", errors.New("no active automatic ban was found for this user in this community")
	}
	return key, userID, nil
}

func (f *Feature) cmdLift(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	key, userID, err := f.liftInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	docs, err := f.obligations().List(ctx)
	if err != nil {
		return framework.Response{}, err
	}
	now := f.now().UTC()
	updated := 0
	for _, doc := range docs {
		obligation, err := decodeObligation(doc.Value)
		if err != nil || obligation.CommunityKind != key.Kind || obligation.CommunityID != key.ID ||
			obligation.UserID != userID || obligation.LiftSettled {
			continue
		}
		if err := f.updateObligation(ctx, obligation.ID, func(o *banObligation) {
			if now.Before(o.ExpiresAt) {
				o.ExpiresAt = now
			}
			o.LiftNow = true
		}); err != nil {
			return framework.Response{}, err
		}
		if _, err := f.host.Jobs(queueLiftNow).Enqueue(ctx, obligation.ID, obligationJob{ID: obligation.ID}, 0); err != nil {
			return framework.Response{}, err
		}
		updated++
	}
	f.clearUserSuppression(key, userID)
	f.Wake()
	if updated == 0 {
		return framework.Response{Text: "No matching active automatic ban was found; nothing changed."}, nil
	}
	return framework.Response{Text: fmt.Sprintf("Early lift requested for %d automatic ban obligation(s) for %s. Butler will withdraw only its own room bans and leave any moderator-issued ban alone.", updated, userID)}, nil
}

func (f *Feature) resolveUser(raw string) (id.UserID, error) {
	userID, ok := framework.NormalizeUserID(strings.TrimSpace(raw), string(f.host.UserID()))
	if !ok {
		return "", fmt.Errorf("%q is not a valid Matrix user ID or localpart", strings.TrimSpace(raw))
	}
	if userID == f.host.UserID() || f.host.IsProtectedUser(userID) {
		return "", errors.New("that account cannot be moderated")
	}
	return userID, nil
}
