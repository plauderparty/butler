// SPDX-License-Identifier: GPL-3.0-or-later

package timers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const maxListedTimers = 100

func (f *Feature) scopeRooms(ctx context.Context, target framework.Target) (map[id.RoomID]bool, error) {
	rooms := make(map[id.RoomID]bool)
	if target.ID == "" || (target.Kind != framework.KindRoom && target.Kind != framework.KindSpace) {
		return rooms, errors.New("a room or Space is required")
	}
	if target.Kind == framework.KindRoom {
		if f.isDM(target.ID) {
			return rooms, errors.New("direct-message timers are private to their owner")
		}
		rooms[target.ID] = true
		return rooms, nil
	}
	// The Space's own conversation and conversations in verified nested Spaces
	// are valid timer sources too, not only ordinary child rooms.
	rooms[target.ID] = true
	for _, node := range f.host.Spaces().Tree(ctx, framework.KindSpace, target.ID) {
		if node.Verified && node.RoomID != "" && !f.isDM(node.RoomID) {
			rooms[node.RoomID] = true
		}
	}
	return rooms, nil
}

func (f *Feature) isDM(roomID id.RoomID) bool {
	info, ok := f.host.Rooms().Info(roomID)
	return ok && info.IsDM()
}

func (f *Feature) scopeTimers(ctx context.Context, target framework.Target) ([]framework.ScheduledMessage, map[id.RoomID]bool, error) {
	rooms, err := f.scopeRooms(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	all, err := f.timers(ctx)
	if err != nil {
		return nil, nil, err
	}
	scoped := make([]framework.ScheduledMessage, 0, len(all))
	for _, timer := range all {
		if rooms[timer.RoomID] {
			scoped = append(scoped, timer)
		}
	}
	return scoped, rooms, nil
}

func (f *Feature) hasScopeTimers(ctx context.Context, target framework.Target) bool {
	items, _, err := f.scopeTimers(ctx, target)
	return err == nil && len(items) > 0
}

func (f *Feature) resolveUsers(raw string) ([]id.UserID, error) {
	parts := strings.Split(raw, ",")
	seen := make(map[id.UserID]bool, len(parts))
	out := make([]id.UserID, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		userID, ok := framework.NormalizeUserID(part, string(f.host.UserID()))
		if !ok {
			return nil, fmt.Errorf("%q is not a valid Matrix user", part)
		}
		if !seen[userID] {
			seen[userID] = true
			out = append(out, userID)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("name at least one user")
	}
	return out, nil
}

func (f *Feature) userLabel(userID id.UserID) string {
	local, server, _ := strings.Cut(strings.TrimPrefix(string(userID), "@"), ":")
	if server == "" || server == f.ownServer() {
		return "@" + local
	}
	return "@" + local + ":" + server
}

func (f *Feature) ownServer() string {
	_, server, _ := strings.Cut(strings.TrimPrefix(string(f.host.UserID()), "@"), ":")
	return server
}

func truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func (f *Feature) renderTimerList(
	items []framework.ScheduledMessage,
	target framework.Target,
) string {
	label := f.host.TargetLabel(target)
	if len(items) == 0 {
		return fmt.Sprintf("There are no active timers in %s.", label)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Active timers in %s (%d):\n", label, len(items))
	shown := 0
	for _, timer := range items {
		if shown >= maxListedTimers {
			break
		}
		shown++
		fmt.Fprintf(&b, "- %s — %s", f.userLabel(timer.Recipient), formatDue(timer.DueAt))
		if target.Kind == framework.KindSpace {
			fmt.Fprintf(&b, " — %s", f.roomLabel(timer.RoomID))
		}
		if timer.Text != "" {
			fmt.Fprintf(&b, " — %s", truncate(timer.Text, 100))
		}
		b.WriteByte('\n')
	}
	if remaining := len(items) - shown; remaining > 0 {
		fmt.Fprintf(&b, "… and %d more. Use clear to remove every timer in this scope.\n", remaining)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (f *Feature) renderOwnTimer(timer framework.ScheduledMessage, now time.Time) string {
	remaining := timer.DueAt.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Your timer is due %s (in %s) in %s.",
		formatDue(timer.DueAt), formatDuration(remaining), f.roomLabel(timer.RoomID))
	if timer.Text != "" {
		fmt.Fprintf(&b, "\nMessage: %s", timer.Text)
	}
	return b.String()
}
