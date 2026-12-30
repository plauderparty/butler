// SPDX-License-Identifier: GPL-3.0-or-later

package timers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) commands() []framework.CommandSpec {
	admin := &framework.AccessRule{Role: framework.Admin}
	return []framework.CommandSpec{
		{
			Group: []string{"timer"}, Order: 10, Name: "set", Summary: "Set your timer for 1 minute to 24 hours from now",
			ContextOnly: true, Effect: framework.EffectChange, Default: true,
			Applicable: f.setApplicable, Preflight: f.preflightSet,
			Model: &framework.ModelHint{
				Name:        "timer_set",
				Description: "Set the requesting user's timer in this conversation (1m to 24h, one active timer, five-minute cooldown)",
				Priority:    framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{
				{Name: "duration", Summary: "Duration such as 10m, 90s or 1h30m", Type: framework.ParameterWord, Required: true},
				{Name: "content", Summary: "Optional reminder text (at most 500 characters)", Type: framework.ParameterText},
			},
			Handler: f.cmdSet,
		},
		{
			Group: []string{"timer"}, Order: 20, Name: "status", Summary: "Show your active timer",
			ContextOnly: true, Effect: framework.EffectReadOnly,
			Model: &framework.ModelHint{
				Name:        "timer_status",
				Description: "Show the requesting user's active timer",
				Priority:    framework.ModelPriorityCommon,
			},
			Handler: f.cmdStatus,
		},
		{
			Group: []string{"timer"}, Order: 30, Name: "cancel", Summary: "Cancel your active timer",
			ContextOnly: true, Effect: framework.EffectDestructive,
			Applicable: f.cancelApplicable, Preflight: f.preflightCancel,
			Model: &framework.ModelHint{
				Name:        "timer_cancel",
				Description: "Cancel the requesting user's active timer",
				Priority:    framework.ModelPriorityCommon,
			},
			Handler: f.cmdCancel,
		},
		{
			Group: []string{"timer"}, Order: 40, Name: "list", Summary: "List all active timers in a room or Space",
			DirectOnly: true, Effect: framework.EffectReadOnly, Access: admin,
			Applicable: f.scopeApplicable,
			Model: &framework.ModelHint{
				Name:        "timer_list",
				Description: "List active timers for an administered room or Space (direct chat only)",
			},
			Handler: f.cmdList,
		},
		{
			Group: []string{"timer"}, Order: 50, Name: "remove", Summary: "Remove active timers for one or more users in a room or Space",
			DirectOnly: true, Effect: framework.EffectDestructive, Access: admin,
			Applicable: f.scopeApplicable, Preflight: f.preflightRemove,
			Model: &framework.ModelHint{
				Name:        "timer_remove",
				Description: "Remove one or more users' active timers in an administered room or Space (direct chat only)",
			},
			Parameters: []framework.Parameter{
				{Name: "users", Summary: "Users whose timers to remove", Type: framework.ParameterList, Required: true},
			},
			Handler: f.cmdRemove,
		},
		{
			Group: []string{"timer"}, Order: 60, Name: "clear", Summary: "Remove every active timer in a room or Space",
			Confirm: "remove all active timers in {target}", DirectOnly: true,
			Effect: framework.EffectDestructive, Access: admin,
			Applicable: f.scopeApplicable, Preflight: f.preflightClear,
			Model: &framework.ModelHint{
				Name:        "timer_clear",
				Description: "Remove every active timer in an administered room or Space (direct chat only)",
			},
			Handler: f.cmdClear,
		},
	}
}

func (f *Feature) configure(ctx context.Context, actor id.UserID, rawDuration string, now time.Time) (time.Duration, time.Time, error) {
	duration, err := parseDuration(rawDuration)
	if err != nil {
		return 0, time.Time{}, err
	}
	due, err := roundUpMinute(now, duration)
	if err != nil {
		return 0, time.Time{}, err
	}
	if _, exists, err := f.ownTimer(ctx, actor); err != nil {
		return 0, time.Time{}, err
	} else if exists {
		return 0, time.Time{}, errors.New("you already have an active timer; cancel it before setting another")
	}
	if remaining := f.cooldownRemaining(actor, now); remaining > 0 {
		return 0, time.Time{}, fmt.Errorf("timer cooldown: try again in %s", formatDuration(remainingCeil(remaining)))
	}
	return duration, due, nil
}

func remainingCeil(d time.Duration) time.Duration {
	rounded := d.Round(time.Second)
	if rounded < d {
		rounded += time.Second
	}
	return rounded
}

func (f *Feature) setApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if _, exists, err := f.ownTimer(ctx, c.Actor); err != nil || exists {
		return false
	}
	return f.cooldownRemaining(c.Actor, f.now().UTC()) == 0
}

func (f *Feature) preflightSet(ctx context.Context, c *framework.CommandContext) error {
	_, _, err := f.configure(ctx, c.Actor, c.Arguments.String("duration"), f.now().UTC())
	return err
}

func (f *Feature) cmdSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	now := f.now().UTC()
	duration, due, err := f.configure(ctx, c.Actor, c.Arguments.String("duration"), now)
	if err != nil {
		return framework.Response{}, err
	}
	f.setMu.Lock()
	defer f.setMu.Unlock()
	f.pruneCooldownsLocked(now)
	if until, ok := f.cooldowns[c.Actor]; ok && now.Before(until) {
		return framework.Response{}, fmt.Errorf("timer cooldown: try again in %s", formatDuration(remainingCeil(until.Sub(now))))
	}
	// Recheck under the creation lock so two simultaneous sets cannot both
	// pass the read-only check. The database key remains the final arbiter.
	if _, exists, err := f.ownTimer(ctx, c.Actor); err != nil {
		return framework.Response{}, err
	} else if exists {
		return framework.Response{}, errors.New("you already have an active timer; cancel it before setting another")
	}
	err = f.scheduled().Put(ctx, framework.ScheduledMessage{
		Key:       string(c.Actor),
		RoomID:    c.SourceRoom,
		Recipient: c.Actor,
		DueAt:     due,
		Lead:      f.funnyLine(),
		Text:      c.Arguments.String("content"),
	})
	if errors.Is(err, framework.ErrScheduledExists) {
		return framework.Response{}, errors.New("you already have an active timer; cancel it before setting another")
	}
	if err != nil {
		return framework.Response{}, fmt.Errorf("save timer: %w", err)
	}
	f.cooldowns[c.Actor] = now.Add(cooldown)
	return framework.Response{Text: fmt.Sprintf(
		"Timer set for %s (in %s). I will notify you in %s when it finishes.",
		formatDue(due), formatDuration(duration), f.roomLabel(c.SourceRoom),
	)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	timer, exists, err := f.ownTimer(ctx, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		return framework.Response{Text: "You have no active timer."}, nil
	}
	return framework.Response{Text: f.renderOwnTimer(timer, f.now().UTC())}, nil
}

func (f *Feature) cancelApplicable(ctx context.Context, c *framework.CommandContext) bool {
	_, exists, err := f.ownTimer(ctx, c.Actor)
	return err == nil && exists
}

func (f *Feature) preflightCancel(ctx context.Context, c *framework.CommandContext) error {
	if _, exists, err := f.ownTimer(ctx, c.Actor); err != nil {
		return err
	} else if !exists {
		return errors.New("you have no active timer to cancel")
	}
	return nil
}

func (f *Feature) cmdCancel(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	deleted, err := f.scheduled().Delete(ctx, string(c.Actor))
	if err != nil {
		return framework.Response{}, fmt.Errorf("cancel timer: %w", err)
	}
	if !deleted {
		return framework.Response{}, errors.New("you have no active timer to cancel")
	}
	return framework.Response{Text: "Timer cancelled."}, nil
}

func (f *Feature) scopeApplicable(ctx context.Context, c *framework.CommandContext) bool {
	return f.hasScopeTimers(ctx, c.Target)
}

func (f *Feature) cmdList(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	items, _, err := f.scopeTimers(ctx, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: f.renderTimerList(items, c.Target)}, nil
}

func (f *Feature) removeMatches(ctx context.Context, c *framework.CommandContext) ([]framework.ScheduledMessage, error) {
	users, err := f.resolveUsers(c.Arguments.String("users"))
	if err != nil {
		return nil, err
	}
	items, _, err := f.scopeTimers(ctx, c.Target)
	if err != nil {
		return nil, err
	}
	byUser := make(map[string]framework.ScheduledMessage, len(items))
	for _, item := range items {
		byUser[item.Key] = item
	}
	matches := make([]framework.ScheduledMessage, 0, len(users))
	for _, user := range users {
		timer, ok := byUser[string(user)]
		if !ok {
			return nil, fmt.Errorf("%s has no active timer in %s", f.userLabel(user), f.host.TargetLabel(c.Target))
		}
		matches = append(matches, timer)
	}
	return matches, nil
}

func (f *Feature) preflightRemove(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.removeMatches(ctx, c)
	return err
}

func (f *Feature) cmdRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	matches, err := f.removeMatches(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	removed := 0
	for _, timer := range matches {
		ok, err := f.scheduled().DeleteExact(ctx, timer)
		if err != nil {
			return framework.Response{}, fmt.Errorf("remove timer: %w", err)
		}
		if ok {
			removed++
		}
	}
	if removed == 0 {
		return framework.Response{}, errors.New("none of those timers are active any more")
	}
	if removed == 1 {
		return framework.Response{Text: "Removed 1 timer."}, nil
	}
	return framework.Response{Text: fmt.Sprintf("Removed %d timers.", removed)}, nil
}

func (f *Feature) preflightClear(ctx context.Context, c *framework.CommandContext) error {
	items, _, err := f.scopeTimers(ctx, c.Target)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("there are no active timers in %s", f.host.TargetLabel(c.Target))
	}
	return nil
}

func (f *Feature) cmdClear(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	items, _, err := f.scopeTimers(ctx, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	if len(items) == 0 {
		return framework.Response{}, fmt.Errorf("there are no active timers in %s", f.host.TargetLabel(c.Target))
	}
	removed := 0
	for _, timer := range items {
		ok, err := f.scheduled().DeleteExact(ctx, timer)
		if err != nil {
			return framework.Response{}, fmt.Errorf("remove timer: %w", err)
		}
		if ok {
			removed++
		}
	}
	if removed == 0 {
		return framework.Response{}, errors.New("the timers changed before they could be removed")
	}
	if removed == 1 {
		return framework.Response{Text: "Removed 1 active timer."}, nil
	}
	return framework.Response{Text: fmt.Sprintf("Removed %d active timers.", removed)}, nil
}
