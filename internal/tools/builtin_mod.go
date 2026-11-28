// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// ---------------------------------------------------------------------------
// mod
// ---------------------------------------------------------------------------

type modTool struct{ baseTool }

func newModTool() *modTool {
	meta := newMeta("mod", "Moderation", "Kick, ban, unban and redact messages.", "moderation",
		Command{Name: "mod", Usage: "!mod kick|ban|unban|redact ...", Description: "Moderate the current room"},
	)
	meta.MinPowerLevel = 50
	meta.CooldownSeconds = 1
	return &modTool{baseTool{meta: meta}}
}

func (t *modTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) < 1 {
		return nil, UsageError("usage: !mod kick|ban|unban <user> [reason] | !mod redact <event_id> [reason]")
	}
	pl := inv.Env.Room.PowerLevels
	if pl == nil {
		return nil, UsageError("cannot determine room power levels")
	}
	action := strings.ToLower(inv.Args[0])

	switch action {
	case "kick", "ban", "unban":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !mod %s <user> [reason]", action)
		}
		target := id.UserID(inv.Args[1])
		if !strings.HasPrefix(string(target), "@") {
			return nil, UsageError("target must be a full MXID like @user:server")
		}
		reason := strings.Join(inv.Args[2:], " ")
		if reason == "" {
			reason = "moderation action by " + string(inv.Actor)
		}
		threshold := pl.Kick()
		if action == "ban" || action == "unban" {
			threshold = pl.Ban()
		}
		if inv.Env.ActorPL < threshold {
			return nil, UsageError("you need power level %d for %s", threshold, action)
		}
		if inv.Env.BotPL < threshold {
			return nil, UsageError("the bot needs power level %d for %s", threshold, action)
		}
		targetPL := pl.GetUserLevel(target)
		if targetPL >= inv.Env.ActorPL && target != inv.Actor {
			return nil, UsageError("you cannot moderate a user with an equal or higher power level")
		}

		switch action {
		case "kick":
			_, err := inv.Bot.Client().KickUser(ctx, inv.RoomID, &mautrix.ReqKickUser{UserID: target, Reason: reason})
			if err != nil {
				return nil, err
			}
		case "ban":
			_, err := inv.Bot.Client().BanUser(ctx, inv.RoomID, &mautrix.ReqBanUser{UserID: target, Reason: reason})
			if err != nil {
				return nil, err
			}
		case "unban":
			_, err := inv.Bot.Client().UnbanUser(ctx, inv.RoomID, &mautrix.ReqUnbanUser{UserID: target, Reason: reason})
			if err != nil {
				return nil, err
			}
		}
		return &Result{
			Text:     fmt.Sprintf("%s: %s (%s)", action, target, reason),
			Mentions: []id.UserID{target},
			Notice:   true,
		}, nil

	case "redact":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !mod redact <event_id> [reason]")
		}
		eventID := id.EventID(inv.Args[1])
		if !strings.HasPrefix(string(eventID), "$") {
			return nil, UsageError("event ID must start with '$'")
		}
		if inv.Env.ActorPL < pl.Redact() || inv.Env.BotPL < pl.Redact() {
			return nil, UsageError("you need power level %d to redact messages", pl.Redact())
		}
		reason := strings.Join(inv.Args[2:], " ")
		if _, err := inv.Bot.Client().RedactEvent(ctx, inv.RoomID, eventID, mautrix.ReqRedact{Reason: reason}); err != nil {
			return nil, err
		}
		return &Result{Text: "Message redacted.", Notice: true}, nil

	default:
		return nil, UsageError("unknown moderation action %q", action)
	}
}

// ---------------------------------------------------------------------------
// warn
// ---------------------------------------------------------------------------

type warnTool struct{ baseTool }

func newWarnTool() *warnTool {
	meta := newMeta("warn", "Warnings", "Record and review user warnings.", "moderation",
		Command{Name: "warn", Usage: "!warn <user> <reason> | !warn list [user] | !warn clear <user>", Description: "Manage warnings"})
	meta.MinPowerLevel = 50
	return &warnTool{baseTool{meta: meta}}
}

func (t *warnTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !warn <user> <reason> | !warn list [user] | !warn clear <user>")
	}

	switch strings.ToLower(inv.Args[0]) {
	case "list":
		filter := "room_id = {:room}"
		params := map[string]any{"room": string(inv.RoomID)}
		if len(inv.Args) > 1 {
			filter += " && user_id = {:user}"
			params["user"] = inv.Args[1]
		}
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionWarnings, filter, "-created", 25, 0, params)
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return &Result{Text: "No warnings recorded."}, nil
		}
		var b strings.Builder
		b.WriteString("Warnings:\n")
		for _, rec := range records {
			fmt.Fprintf(&b, "- %s: %s (%s, %s)\n",
				rec.GetString(pb.FieldUserID),
				rec.GetString(pb.FieldReason),
				rec.GetString(pb.FieldCreatedBy),
				pb.TimeOf(rec, "created").Format(time.RFC3339),
			)
		}
		return &Result{Text: b.String()}, nil

	case "clear":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !warn clear <user>")
		}
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionWarnings,
			"room_id = {:room} && user_id = {:user}", "", 200, 0,
			map[string]any{"room": string(inv.RoomID), "user": inv.Args[1]})
		if err != nil {
			return nil, err
		}
		for _, rec := range records {
			if err := inv.Bot.App().Delete(rec); err != nil {
				return nil, err
			}
		}
		return &Result{Text: fmt.Sprintf("Cleared %d warning(s) for %s.", len(records), inv.Args[1])}, nil

	default:
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !warn <user> <reason>")
		}
		target := id.UserID(inv.Args[0])
		if !strings.HasPrefix(string(target), "@") {
			return nil, UsageError("target must be a full MXID like @user:server")
		}
		reason := strings.Join(inv.Args[1:], " ")
		collection, err := inv.Bot.App().FindCollectionByNameOrId(pb.CollectionWarnings)
		if err != nil {
			return nil, err
		}
		rec := core.NewRecord(collection)
		rec.Set(pb.FieldRoomID, string(inv.RoomID))
		rec.Set(pb.FieldUserID, string(target))
		rec.Set(pb.FieldReason, reason)
		rec.Set(pb.FieldCreatedBy, string(inv.Actor))
		rec.Set("expires_at", time.Now().UTC().AddDate(1, 0, 0))
		if err := inv.Bot.App().Save(rec); err != nil {
			return nil, err
		}
		return &Result{
			Text:     fmt.Sprintf("Warning recorded for %s: %s", target, reason),
			Mentions: []id.UserID{target},
			Notice:   true,
		}, nil
	}
}
