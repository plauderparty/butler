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

const maxListedReminders = 100

func (f *Feature) scopeRooms(ctx context.Context, target framework.Target) (map[id.RoomID]bool, error) {
	rooms := make(map[id.RoomID]bool)
	if target.ID == "" || (target.Kind != framework.KindRoom && target.Kind != framework.KindSpace) {
		return rooms, errors.New("a room or Space is required")
	}
	if target.Kind == framework.KindRoom {
		if f.isDM(target.ID) {
			return rooms, errors.New("direct-message reminders are private to their owner")
		}
		rooms[target.ID] = true
		return rooms, nil
	}
	// The Space's own conversation and conversations in verified nested Spaces
	// are valid reminder sources too, not only ordinary child rooms.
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

func (f *Feature) scopeReminders(ctx context.Context, target framework.Target) ([]framework.ScheduledMessage, map[id.RoomID]bool, error) {
	rooms, err := f.scopeRooms(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	all, err := f.reminders(ctx)
	if err != nil {
		return nil, nil, err
	}
	scoped := make([]framework.ScheduledMessage, 0, len(all))
	for _, reminder := range all {
		if rooms[reminder.RoomID] {
			scoped = append(scoped, reminder)
		}
	}
	return scoped, rooms, nil
}

func (f *Feature) hasScopeReminders(ctx context.Context, target framework.Target) bool {
	items, _, err := f.scopeReminders(ctx, target)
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

func (f *Feature) renderReminderList(
	items []framework.ScheduledMessage,
	target framework.Target,
) string {
	label := f.host.TargetLabel(target)
	if len(items) == 0 {
		return fmt.Sprintf("There are no active reminders in %s.", label)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Active reminders in %s (%d):\n", label, len(items))
	shown := 0
	for _, reminder := range items {
		if shown >= maxListedReminders {
			break
		}
		shown++
		fmt.Fprintf(&b, "- %s — %s", f.userLabel(reminder.Recipient), formatDue(reminder.DueAt))
		if target.Kind == framework.KindSpace {
			fmt.Fprintf(&b, " — %s", f.roomLabel(reminder.RoomID))
		}
		if reminder.Text != "" {
			fmt.Fprintf(&b, " — %s", truncate(reminder.Text, 100))
		}
		b.WriteByte('\n')
	}
	if remaining := len(items) - shown; remaining > 0 {
		fmt.Fprintf(&b, "… and %d more. Use clear to remove every reminder in this scope.\n", remaining)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (f *Feature) renderOwnReminder(reminder framework.ScheduledMessage, now time.Time) string {
	remaining := reminder.DueAt.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Your reminder is due %s (in %s) in %s.",
		formatDue(reminder.DueAt), formatDuration(remaining), f.roomLabel(reminder.RoomID))
	if reminder.Text != "" {
		fmt.Fprintf(&b, "\nMessage: %s", reminder.Text)
	}
	return b.String()
}
