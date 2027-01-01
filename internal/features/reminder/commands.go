// SPDX-License-Identifier: GPL-3.0-or-later

package reminder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) commands() []framework.CommandSpec {
	admin := &framework.AccessRule{Role: framework.Admin}
	owner := &framework.AccessRule{Role: framework.Owner}
	return []framework.CommandSpec{
		{
			Group: []string{"reminder"}, Order: 5, Name: "enable", Summary: "Enable reminders for a Space or standalone room",
			Confirm:    "enable reminders for {target}",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Access: owner, Applicable: f.host.EnabledTargetApplicability(false), Effect: framework.EffectChange,
			Model: &framework.ModelHint{
				Name: "reminder_enable", Description: "Enable user reminders for a Space or standalone room; disabled by default on newly joined targets.",
				Examples: []string{"enable reminders in this Space", "allow reminders in this room"},
			},
			Handler: f.cmdEnable,
		},
		{
			Group: []string{"reminder"}, Order: 6, Name: "disable", Summary: "Disable reminders for a Space or standalone room",
			Confirm:    "disable reminders for {target}",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Access: owner, Applicable: f.host.EnabledTargetApplicability(true), Effect: framework.EffectChange,
			Model: &framework.ModelHint{
				Name: "reminder_disable", Description: "Disable user reminders for a Space or standalone room; pending reminders are not delivered.",
				Examples: []string{"disable reminders in this Space"},
			},
			Handler: f.cmdDisable,
		},
		{
			Group: []string{"reminder"}, Order: 10, Name: "set", Summary: "Set your reminder for 1 minute to 24 hours from now",
			Confirm:     "set a reminder for {duration} in {target}",
			ContextOnly: true, Effect: framework.EffectChange, Default: true,
			Applicable: f.setApplicable, Preflight: f.preflightSet,
			Model: &framework.ModelHint{
				Name:        "reminder_set",
				Description: "Set the user's reminder in this conversation for 1 minute to 24 hours from now (one active reminder, five-minute cooldown).",
				Examples:    []string{"remind me in 10 minutes to call mom", "set a reminder for 1 hour"},
				Priority:    framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{
				{Name: "duration", Summary: "Duration such as 10m, 90s or 1h30m", ModelSummary: "When to remind the user, such as 10m, 90s or 1h30m.", Type: framework.ParameterWord, Required: true},
				{Name: "content", Summary: "Optional reminder text (at most 500 characters)", ModelSummary: "Optional reminder message text to show when the reminder fires.", Type: framework.ParameterText},
			},
			Handler: f.cmdSet,
		},
		{
			Group: []string{"reminder"}, Order: 20, Name: "status", Summary: "Show your active reminder or remaining creation cooldown",
			ContextOnly: true, Effect: framework.EffectReadOnly, HiddenFromChat: true,
			Handler: f.cmdStatus,
		},
		{
			Group: []string{"reminder"}, Order: 30, Name: "cancel", Summary: "Cancel your active reminder",
			Confirm:     "cancel your active reminder in {target}",
			ContextOnly: true, Effect: framework.EffectDestructive,
			Applicable: f.cancelApplicable, Preflight: f.preflightCancel,
			Model: &framework.ModelHint{
				Name:        "reminder_cancel",
				Description: "Cancel the user's active reminder in this conversation.",
				Examples:    []string{"cancel my reminder", "remove my reminder"},
				Priority:    framework.ModelPriorityCommon,
			},
			Handler: f.cmdCancel,
		},
		{
			Group: []string{"reminder"}, Order: 40, Name: "list", Summary: "List all active reminders in a room or Space",
			DirectOnly: true, Effect: framework.EffectReadOnly, Access: admin,
			Applicable: f.scopeApplicable,
			Model: &framework.ModelHint{
				Name:        "reminder_list",
				Description: "List active reminders for an administered room or Space (direct chat only).",
				Examples:    []string{"show reminders in this Space"},
			},
			Handler: f.cmdList,
		},
		{
			Group: []string{"reminder"}, Order: 50, Name: "remove", Summary: "Remove active reminders for one or more users in a room or Space",
			Confirm:    "remove active reminders for the named users in {target}",
			DirectOnly: true, Effect: framework.EffectDestructive, Access: admin,
			Applicable: f.scopeApplicable, Preflight: f.preflightRemove,
			Model: &framework.ModelHint{
				Name:        "reminder_remove",
				Description: "Remove active reminders for one or more users in an administered room or Space (direct chat only).",
				Examples:    []string{"remove alice's reminder"},
			},
			Parameters: []framework.Parameter{
				{Name: "users", Summary: "Users whose reminders to remove", ModelSummary: "Users whose reminders to remove, as a comma-separated list of usernames.", Type: framework.ParameterList, Required: true},
			},
			Handler: f.cmdRemove,
		},
		{
			Group: []string{"reminder"}, Order: 60, Name: "clear", Summary: "Remove every active reminder in a room or Space",
			Confirm: "remove all active reminders in {target}", DirectOnly: true,
			Effect: framework.EffectDestructive, Access: admin,
			Applicable: f.scopeApplicable, Preflight: f.preflightClear,
			Model: &framework.ModelHint{
				Name:        "reminder_clear",
				Description: "Remove every active reminder in an administered room or Space (direct chat only).",
				Examples:    []string{"clear all reminders in this room"},
			},
			Handler: f.cmdClear,
		},
	}
}

var errActiveReminder = errors.New("you already have an active reminder; cancel it before setting another")

func cooldownError(remaining time.Duration) error {
	return fmt.Errorf("reminder cooldown: try again in %s", formatDuration(remainingCeil(remaining)))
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
	if _, exists, err := f.ownReminder(ctx, actor); err != nil {
		return 0, time.Time{}, err
	} else if exists {
		return 0, time.Time{}, errActiveReminder
	}
	if remaining := f.cooldownRemaining(actor, now); remaining > 0 {
		return 0, time.Time{}, cooldownError(remaining)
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

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, true, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Reminders enabled for %s.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdDisable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Reminders disabled for %s. Pending reminders will not be delivered.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) requireRoomEnabled(ctx context.Context, c *framework.CommandContext) error {
	roomID := c.SourceRoom
	if roomID == "" {
		roomID = c.Target.ID
	}
	enabled, err := f.host.EnabledForRoom(ctx, roomID)
	if err != nil {
		return err
	}
	if !enabled {
		return framework.ErrFeatureDisabled
	}
	return nil
}

func (f *Feature) setApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if _, exists, err := f.ownReminder(ctx, c.Actor); err != nil || exists {
		return false
	}
	return f.cooldownRemaining(c.Actor, f.now().UTC()) == 0
}

func (f *Feature) preflightSet(ctx context.Context, c *framework.CommandContext) error {
	_, _, err := f.configure(ctx, c.Actor, c.Arguments.String("duration"), f.now().UTC())
	return err
}

func (f *Feature) cmdSet(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.requireRoomEnabled(ctx, c); err != nil {
		return framework.Response{}, err
	}
	now := f.now().UTC()
	_, due, err := f.configure(ctx, c.Actor, c.Arguments.String("duration"), now)
	if err != nil {
		return framework.Response{}, err
	}
	f.setMu.Lock()
	defer f.setMu.Unlock()
	f.pruneCooldownsLocked(now)
	if until, ok := f.cooldowns[c.Actor]; ok && now.Before(until) {
		return framework.Response{}, cooldownError(until.Sub(now))
	}
	// Recheck under the creation lock so two simultaneous sets cannot both
	// pass the read-only check. The database key remains the final arbiter.
	if _, exists, err := f.ownReminder(ctx, c.Actor); err != nil {
		return framework.Response{}, err
	} else if exists {
		return framework.Response{}, errActiveReminder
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
		return framework.Response{}, errActiveReminder
	}
	if err != nil {
		return framework.Response{}, fmt.Errorf("save reminder: %w", err)
	}
	f.cooldowns[c.Actor] = now.Add(cooldown)
	return framework.Response{Text: fmt.Sprintf(
		"Reminder set for %s (in %s). I will notify you in %s when it finishes.",
		formatDue(due), formatDuration(remainingCeil(due.Sub(now))), f.roomLabel(c.SourceRoom),
	)}, nil
}

func (f *Feature) cmdStatus(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.requireRoomEnabled(ctx, c); err != nil {
		return framework.Response{}, err
	}
	now := f.now().UTC()
	reminder, exists, err := f.ownReminder(ctx, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		if remaining := f.cooldownRemaining(c.Actor, now); remaining > 0 {
			return framework.Response{Text: fmt.Sprintf(
				"You have no active reminder. You can set another in %s.",
				formatDuration(remainingCeil(remaining)),
			)}, nil
		}
		return framework.Response{Text: "You have no active reminder."}, nil
	}
	return framework.Response{Text: f.renderOwnReminder(reminder, now)}, nil
}

func (f *Feature) cancelApplicable(ctx context.Context, c *framework.CommandContext) bool {
	_, exists, err := f.ownReminder(ctx, c.Actor)
	return err == nil && exists
}

func (f *Feature) preflightCancel(ctx context.Context, c *framework.CommandContext) error {
	if _, exists, err := f.ownReminder(ctx, c.Actor); err != nil {
		return err
	} else if !exists {
		return errors.New("you have no active reminder to cancel")
	}
	return nil
}

func (f *Feature) cmdCancel(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.requireRoomEnabled(ctx, c); err != nil {
		return framework.Response{}, err
	}
	current, exists, err := f.ownReminder(ctx, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	if !exists {
		return framework.Response{}, errors.New("you have no active reminder to cancel")
	}
	deleted, err := f.scheduled().DeleteExact(ctx, current)
	if err != nil {
		return framework.Response{}, fmt.Errorf("cancel reminder: %w", err)
	}
	if !deleted {
		return framework.Response{}, errors.New("your reminder changed before it could be cancelled; nothing was cancelled")
	}
	return framework.Response{Text: "Reminder cancelled."}, nil
}

func (f *Feature) scopeApplicable(ctx context.Context, c *framework.CommandContext) bool {
	return f.hasScopeReminders(ctx, c.Target)
}

func (f *Feature) cmdList(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	items, _, err := f.scopeReminders(ctx, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: f.renderReminderList(items, c.Target)}, nil
}

func (f *Feature) removeMatches(ctx context.Context, c *framework.CommandContext) ([]framework.ScheduledMessage, []id.UserID, error) {
	users, err := f.resolveUsers(c.Arguments.String("users"))
	if err != nil {
		return nil, nil, err
	}
	items, _, err := f.scopeReminders(ctx, c.Target)
	if err != nil {
		return nil, nil, err
	}
	byUser := make(map[string]framework.ScheduledMessage, len(items))
	for _, item := range items {
		byUser[item.Key] = item
	}
	matches := make([]framework.ScheduledMessage, 0, len(users))
	missing := make([]id.UserID, 0)
	for _, user := range users {
		reminder, ok := byUser[string(user)]
		if !ok {
			missing = append(missing, user)
			continue
		}
		matches = append(matches, reminder)
	}
	return matches, missing, nil
}

func (f *Feature) preflightRemove(ctx context.Context, c *framework.CommandContext) error {
	matches, missing, err := f.removeMatches(ctx, c)
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		if len(missing) > 0 {
			return fmt.Errorf("%s has no active reminder in %s", f.userLabel(missing[0]), f.host.TargetLabel(c.Target))
		}
		return errors.New("no active reminders matched")
	}
	return nil
}

func (f *Feature) cmdRemove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	matches, missing, err := f.removeMatches(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	removed := 0
	var failures []error
	for _, reminder := range matches {
		ok, err := f.scheduled().DeleteExact(ctx, reminder)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if ok {
			removed++
		}
	}
	text := fmt.Sprintf("Removed %d reminder(s).", removed)
	if removed == 0 {
		text = "None of those reminders were active any more."
	}
	if len(missing) > 0 {
		labels := make([]string, 0, len(missing))
		for _, user := range missing {
			labels = append(labels, f.userLabel(user))
		}
		text += " No active reminder found for: " + strings.Join(labels, ", ") + "."
	}
	if len(failures) > 0 {
		text += fmt.Sprintf(" %d removal(s) failed and remain active.", len(failures))
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) preflightClear(ctx context.Context, c *framework.CommandContext) error {
	items, _, err := f.scopeReminders(ctx, c.Target)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("there are no active reminders in %s", f.host.TargetLabel(c.Target))
	}
	return nil
}

func (f *Feature) cmdClear(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	items, _, err := f.scopeReminders(ctx, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	if len(items) == 0 {
		return framework.Response{}, fmt.Errorf("there are no active reminders in %s", f.host.TargetLabel(c.Target))
	}
	removed, failed := 0, 0
	for _, reminder := range items {
		ok, err := f.scheduled().DeleteExact(ctx, reminder)
		if err != nil {
			failed++
			continue
		}
		if ok {
			removed++
		} else {
			failed++
		}
	}
	text := fmt.Sprintf("Removed %d active reminder(s).", removed)
	if failed > 0 {
		text += fmt.Sprintf(" %d reminder(s) could not be removed and remain active.", failed)
	}
	if removed == 0 && failed == 0 {
		text = "The reminders changed before they could be removed."
	}
	return framework.Response{Text: text}, nil
}
