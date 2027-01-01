// SPDX-License-Identifier: GPL-3.0-or-later

package moderation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) cmdBan(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	userID, duration, err := f.banInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	reason := strings.TrimSpace(c.Arguments.String("reason"))
	if reason == "" {
		reason = f.baseReason()
	}
	now := f.now().UTC()
	var expires time.Time
	if duration > 0 {
		expires = now.Add(duration)
	}
	policy, err := f.savePolicy(ctx, framework.ModerationPolicy{
		Action: framework.ModerationBan, ScopeKind: kind, ScopeID: scopeID, UserID: userID, Actor: c.Actor,
		Reason: reason, CreatedAt: now, ExpiresAt: expires,
	})
	if err != nil {
		return framework.Response{}, fmt.Errorf("save moderation ban: %w", err)
	}
	applied, already, skipped, failed, lastErr := f.enforceBan(ctx, policy)
	f.Wake()
	until := "until unbanned"
	if !expires.IsZero() {
		until = "until " + expires.Format("2006-01-02 15:04 UTC")
	}
	text := fmt.Sprintf("Ban recorded for %s in %s (%s).\nRooms banned now: %d; already banned: %d; unavailable: %d; failed: %d.",
		userID, f.host.TargetLabel(framework.Target{Kind: kind, ID: scopeID}), until, applied, already, skipped, failed)
	if failed > 0 || lastErr != nil {
		text += "\nSome rooms failed; Butler will retry the policy."
		if lastErr != nil {
			text += " Last error: " + lastErr.Error()
		}
	}
	if f.askCleanup(ctx, c.SourceRoom, kind, scopeID, c.Actor, userID, reason, now) {
		text += "\nButler has asked separately whether to remove this user's recent messages."
	} else {
		text += "\nNo message cleanup is available for this action."
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) kickInput(ctx context.Context, c *framework.CommandContext) (id.UserID, time.Duration, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return "", 0, err
	}
	userID, err := f.user(c.Arguments.String("user"))
	if err != nil {
		return "", 0, err
	}
	if err := f.allowed(ctx, kind, scopeID, c.Actor, userID, framework.ModerationKick); err != nil {
		return "", 0, err
	}
	rooms, err := f.host.Moderation().CoveredRooms(ctx, kind, scopeID)
	if err != nil {
		return "", 0, err
	}
	present := false
	for _, roomID := range rooms {
		state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, userID)
		if err == nil && known && (state.Membership == "join" || state.Membership == "invite") {
			present = true
			break
		}
	}
	if !present {
		return "", 0, errors.New("the user is not currently joined or invited in this moderation scope")
	}
	return userID, 0, nil
}

func (f *Feature) cmdKick(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	userID, _, err := f.kickInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	if kind == framework.KindRoom {
		ok, err := f.host.Moderation().BotAllows(ctx, scopeID, userID, framework.ModerationKick)
		if err != nil || !ok {
			return framework.Response{}, errors.New("Butler cannot kick this user in this room")
		}
		if err := f.host.Moderation().KickRoom(ctx, scopeID, userID, f.baseReason()); err != nil {
			return framework.Response{}, err
		}
		return framework.Response{Text: fmt.Sprintf("Kicked %s from %s.", userID, f.host.Label(kind, scopeID))}, nil
	}
	now := f.now().UTC()
	policy, err := f.savePolicy(ctx, framework.ModerationPolicy{
		Action: framework.ModerationKick, ScopeKind: kind, ScopeID: scopeID, UserID: userID, Actor: c.Actor,
		Reason: f.baseReason(), CreatedAt: now,
	})
	if err != nil {
		return framework.Response{}, err
	}
	removed, skipped, failed, lastErr := f.enforceKick(ctx, policy)
	f.Wake()
	text := fmt.Sprintf("Space kick recorded for %s in %s.\nRemoved now: %d; unavailable: %d; failed: %d. Automatic enrollment is blocked until this user returns or a moderator clears the restriction.",
		userID, f.host.TargetLabel(framework.Target{Kind: kind, ID: scopeID}), removed, skipped, failed)
	if lastErr != nil {
		text += "\nLast error: " + lastErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) unbanInput(ctx context.Context, c *framework.CommandContext) (id.UserID, time.Duration, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return "", 0, err
	}
	userID, err := f.user(c.Arguments.String("user"))
	if err != nil {
		return "", 0, err
	}
	if err := f.allowed(ctx, kind, scopeID, c.Actor, userID, framework.ModerationUnban); err != nil {
		return "", 0, err
	}
	return userID, 0, nil
}

func (f *Feature) cmdUnban(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	userID, _, err := f.unbanInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	bans, err := f.policies(ctx, framework.ModerationBan)
	if err != nil {
		return framework.Response{}, err
	}
	removed, pending := 0, 0
	for _, policy := range bans {
		if policy.UserID == userID && policy.ScopeKind == kind && policy.ScopeID == scopeID {
			_, _, failed, _ := f.expireBan(ctx, policy)
			if failed == 0 {
				removed++
			} else {
				pending++
			}
		}
	}
	if removed == 0 && kind == framework.KindRoom {
		state, known, err := f.host.Rooms().RefreshMember(ctx, scopeID, userID)
		if err == nil && known && state.Membership == "ban" {
			content, contentErr := f.host.Moderation().MemberContent(ctx, scopeID, userID)
			if contentErr != nil {
				return framework.Response{}, contentErr
			}
			if !framework.HasModerationMarker(content.Reason, "") {
				return framework.Response{Text: "This room ban was not created by Butler; lift it through the Matrix client so Butler does not mistake a later manual ban for its own."}, nil
			}
			if ok, _ := f.host.Moderation().BotAllows(ctx, scopeID, userID, framework.ModerationUnban); ok {
				if err := f.host.Moderation().UnbanRoom(ctx, scopeID, userID, "Butler moderation unban"); err != nil {
					return framework.Response{}, err
				}
				removed = 1
			}
		}
	}
	f.Wake()
	if removed == 0 && pending > 0 {
		return framework.Response{Text: fmt.Sprintf("%d ban withdrawal(s) could not finish yet and will be retried; nothing was confirmed lifted.", pending)}, nil
	}
	if removed == 0 {
		return framework.Response{Text: "No matching Butler moderation ban was found; nothing changed."}, nil
	}
	text := fmt.Sprintf("Lifted %d moderation ban polic%s for %s in %s.", removed, plural(removed, "y", "ies"), userID, f.host.Label(kind, scopeID))
	if pending > 0 {
		text += fmt.Sprintf("\n%d withdrawal(s) could not finish yet and will be retried.", pending)
	}
	return framework.Response{Text: text}, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (f *Feature) cleanupInput(ctx context.Context, c *framework.CommandContext) (id.UserID, []id.RoomID, time.Duration, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return "", nil, 0, err
	}
	userID, err := f.user(c.Arguments.String("user"))
	if err != nil {
		return "", nil, 0, err
	}
	if err := f.allowed(ctx, kind, scopeID, c.Actor, userID, framework.ModerationRedact); err != nil {
		return "", nil, 0, err
	}
	period, err := parsePeriod(c.Arguments.String("period"))
	if err != nil {
		return "", nil, 0, err
	}
	rooms, err := f.cleanupRooms(ctx, kind, scopeID, userID)
	if err != nil {
		return "", nil, 0, err
	}
	if len(rooms) == 0 {
		return "", nil, 0, errors.New("Butler cannot redact this user's messages in any room of this scope")
	}
	return userID, rooms, period, nil
}

func parsePeriod(raw string) (time.Duration, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "all" {
		return -1, nil
	}
	if raw == "1h" {
		return time.Hour, nil
	}
	if raw == "1d" {
		return 24 * time.Hour, nil
	}
	if raw == "1w" {
		return 7 * 24 * time.Hour, nil
	}
	if raw == "30d" || raw == "1mo" {
		return 30 * 24 * time.Hour, nil
	}
	d, err := parseFlexiblePeriod(raw)
	if err != nil {
		return 0, err
	}
	return d, nil
}

func parseFlexiblePeriod(raw string) (time.Duration, error) {
	units := []struct {
		suffix string
		d      time.Duration
	}{
		{"min", time.Minute}, {"h", time.Hour}, {"d", 24 * time.Hour}, {"w", 7 * 24 * time.Hour}, {"mo", 30 * 24 * time.Hour}, {"m", 0},
	}
	if raw == "" {
		return 0, errors.New("choose a cleanup period such as 1h, 1d, 1w, 1mo or all")
	}
	digits := 0
	for digits < len(raw) && raw[digits] >= '0' && raw[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return 0, errors.New("cleanup period must be a positive number followed by min, h, d, w or mo")
	}
	n := 0
	for _, c := range raw[:digits] {
		n = n*10 + int(c-'0')
		if n > 10000 {
			return 0, errors.New("cleanup period is too large")
		}
	}
	if n <= 0 {
		return 0, errors.New("cleanup period must be positive")
	}
	suffix := raw[digits:]
	if suffix == "m" {
		return 0, errors.New("1m is ambiguous; use min for minutes or mo/30d for a month")
	}
	const maxPeriod = 10 * 365 * 24 * time.Hour
	for _, unit := range units[:len(units)-1] {
		if suffix == unit.suffix {
			if unit.d <= 0 || time.Duration(n) > maxPeriod/unit.d {
				return 0, errors.New("cleanup period is too large")
			}
			return time.Duration(n) * unit.d, nil
		}
	}
	return 0, errors.New("cleanup period must use min, h, d, w or mo")
}

func (f *Feature) cleanupRooms(ctx context.Context, kind framework.Kind, scopeID id.RoomID, userID id.UserID) ([]id.RoomID, error) {
	rooms, err := f.host.Moderation().CoveredRooms(ctx, kind, scopeID)
	if err != nil {
		return nil, err
	}
	out := make([]id.RoomID, 0, len(rooms))
	for _, roomID := range rooms {
		ok, err := f.host.Moderation().BotAllows(ctx, roomID, userID, framework.ModerationRedact)
		if err == nil && ok {
			out = append(out, roomID)
		}
	}
	return out, nil
}

func (f *Feature) restoreInput(ctx context.Context, c *framework.CommandContext) (id.UserID, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return "", err
	}
	userID, err := f.user(c.Arguments.String("user"))
	if err != nil {
		return "", err
	}
	if err := f.allowed(ctx, kind, scopeID, c.Actor, userID, framework.ModerationKick); err != nil {
		return "", err
	}
	return userID, nil
}

func (f *Feature) cmdRestore(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	userID, err := f.restoreInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	kicks, err := f.policies(ctx, framework.ModerationKick)
	if err != nil {
		return framework.Response{}, err
	}
	removed, failed := 0, 0
	var lastErr error
	for _, policy := range kicks {
		if policy.UserID == userID && policy.ScopeKind == kind && policy.ScopeID == scopeID {
			if err := f.host.Moderation().DeletePolicy(ctx, policy.ID); err == nil {
				removed++
			} else {
				failed++
				lastErr = err
			}
		}
	}
	f.Wake()
	if removed == 0 && failed > 0 {
		return framework.Response{}, fmt.Errorf("clear kick restriction: %w", lastErr)
	}
	if removed == 0 {
		return framework.Response{Text: "No matching kick restriction was found; nothing changed."}, nil
	}
	text := fmt.Sprintf("Cleared %d kick restriction(s) for %s in %s. Automatic enrollment may resume; no rooms were joined automatically.", removed, userID, f.host.Label(kind, scopeID))
	if failed > 0 {
		text += fmt.Sprintf("\n%d restriction(s) could not be cleared and remain active.", failed)
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) cmdCleanup(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	userID, rooms, period, err := f.cleanupInput(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	now := f.now().UTC()
	var start time.Time
	if period >= 0 {
		start = now.Add(-period)
	}
	if err := f.startCleanup(ctx, kind, scopeID, userID, c.Actor, start, now, f.baseReason(), c.SourceRoom); err != nil {
		return framework.Response{}, err
	}
	window := "all accessible history"
	if period >= 0 {
		window = "the period before now"
	}
	return framework.Response{Text: fmt.Sprintf("Message cleanup queued for %s across %d room(s), covering %s. This is best-effort for messages Butler can see and redact.", userID, len(rooms), window)}, nil
}

func (f *Feature) cmdBans(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return framework.Response{}, err
	}
	bans, err := f.policies(ctx, framework.ModerationBan)
	if err != nil {
		return framework.Response{}, err
	}
	lines := make([]string, 0)
	for _, policy := range bans {
		if policy.ScopeKind != kind || policy.ScopeID != scopeID {
			continue
		}
		if !policy.ExpiresAt.IsZero() && !policy.ExpiresAt.After(f.now().UTC()) {
			continue
		}
		until := "permanent"
		if !policy.ExpiresAt.IsZero() {
			until = "until " + policy.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		lines = append(lines, fmt.Sprintf("- %s (%s)", policy.UserID, until))
	}
	if len(lines) == 0 {
		return framework.Response{Text: "No active Butler moderation bans for " + f.host.Label(kind, scopeID) + "."}, nil
	}
	return framework.Response{Text: "Active Butler moderation bans for " + f.host.Label(kind, scopeID) + ":\n" + strings.Join(lines, "\n")}, nil
}

func (f *Feature) askCleanup(ctx context.Context, roomID id.RoomID, kind framework.Kind, scopeID id.RoomID, actor, target id.UserID, reason string, banTime time.Time) bool {
	if roomID == "" || f.host.Rooms().Protected(roomID) || banTime.IsZero() {
		banTime = f.now().UTC()
	}
	allowed, err := f.host.Moderation().Allows(ctx, kind, scopeID, actor, target, framework.ModerationRedact)
	if err != nil || !allowed {
		return false
	}
	rooms, err := f.cleanupRooms(ctx, kind, scopeID, target)
	if err != nil || len(rooms) == 0 {
		return false
	}
	now := f.now()
	prompt := cleanupPrompt{
		ScopeKind: kind, ScopeID: scopeID, UserID: target, Actor: actor, Rooms: rooms,
		StartAt: banTime.UTC().Add(-24 * time.Hour), EndAt: banTime.UTC(), Reason: reason,
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	key := promptKey{room: roomID, actor: actor}
	f.mu.Lock()
	f.pending[key] = prompt
	f.mu.Unlock()
	text := fmt.Sprintf("%s\nDelete this user's messages from the 24 hours before the ban, where Butler can see and redact them?\nReply yes (24h), no, 1h, 1d, 1w, 1mo, or all.", "Ban recorded for "+string(target)+".")
	if err := f.host.Notify(ctx, roomID, text); err != nil {
		f.mu.Lock()
		if current, ok := f.pending[key]; ok && current.EndAt.Equal(prompt.EndAt) {
			delete(f.pending, key)
		}
		f.mu.Unlock()
		f.log.Warn().Err(err).Msg("failed to queue moderation cleanup prompt")
		return false
	}
	return true
}

func (f *Feature) onFollowUp(ctx context.Context, actor id.UserID, roomID id.RoomID, body string) (bool, string) {
	key := promptKey{room: roomID, actor: actor}
	f.mu.Lock()
	prompt, ok := f.pending[key]
	if ok && f.now().After(prompt.ExpiresAt) {
		delete(f.pending, key)
		ok = false
	}
	f.mu.Unlock()
	if !ok {
		return false, ""
	}
	answer := strings.ToLower(strings.TrimSpace(body))
	if answer == "no" {
		f.mu.Lock()
		delete(f.pending, key)
		f.mu.Unlock()
		return true, "No messages will be removed."
	}
	period := time.Duration(0)
	switch answer {
	case "yes":
		period = 24 * time.Hour
	default:
		var err error
		period, err = parsePeriod(answer)
		if err != nil {
			return true, "Please reply yes (24h), no, 1h, 1d, 1w, 1mo, or all."
		}
	}
	allowed, err := f.host.Moderation().Allows(ctx, prompt.ScopeKind, prompt.ScopeID, actor, prompt.UserID, framework.ModerationRedact)
	if err != nil || !allowed {
		f.mu.Lock()
		delete(f.pending, key)
		f.mu.Unlock()
		return true, "Your permission to remove these messages can no longer be verified; nothing was removed."
	}
	start := time.Time{}
	if period > 0 {
		start = prompt.EndAt.Add(-period)
	}
	f.mu.Lock()
	delete(f.pending, key)
	f.mu.Unlock()
	if err := f.startCleanup(ctx, prompt.ScopeKind, prompt.ScopeID, prompt.UserID, actor, start, prompt.EndAt, prompt.Reason, roomID); err != nil {
		return true, "Could not queue message cleanup: " + err.Error()
	}
	return true, fmt.Sprintf("Message cleanup queued for %s across %d room(s).", prompt.UserID, len(prompt.Rooms))
}
