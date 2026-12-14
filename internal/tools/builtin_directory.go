// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

// ---------------------------------------------------------------------------
// directory
// ---------------------------------------------------------------------------

type directoryTool struct{ baseTool }

func newDirectoryTool() *directoryTool {
	meta := newMeta("directory", "Public directory", "Inspect or change the public website listing for this room or space.", "directory",
		Command{Name: "directory", Usage: "!directory status | hide [room] | show [room] | show-members on|off [room] | refresh", Description: "Manage public directory visibility"})
	meta.DMAllowed = false
	meta.SpaceAllowed = true
	meta.CooldownSeconds = 2
	return &directoryTool{baseTool{meta: meta}}
}

func (t *directoryTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if inv.Directory == nil {
		return nil, UsageError("the public directory is not configured")
	}
	if len(inv.Args) == 0 || inv.Args[0] == "status" {
		return t.status(inv)
	}

	action := strings.ToLower(inv.Args[0])
	switch action {
	case "hide", "show":
		target, info, err := t.target(inv, inv.Args[1:])
		if err != nil {
			return nil, err
		}
		if action == "show" {
			entry, ok := inv.Directory.Entry(target)
			if !ok || !entry.Public {
				return nil, UsageError("%s is not publicly listed in the Matrix room directory", target)
			}
		}
		hidden := action == "hide"
		if err := inv.Directory.SetHidden(ctx, subjectType(info), string(target), hidden, string(inv.Actor)); err != nil {
			return nil, err
		}
		if hidden {
			return &Result{Text: fmt.Sprintf("Hid %s from the public website.", target)}, nil
		}
		return &Result{Text: fmt.Sprintf("Showing %s on the public website after the next refresh.", target)}, nil

	case "show-members":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !directory show-members on|off [room]")
		}
		show := strings.EqualFold(inv.Args[1], "on") || strings.EqualFold(inv.Args[1], "true")
		if !show && !strings.EqualFold(inv.Args[1], "off") && !strings.EqualFold(inv.Args[1], "false") {
			return nil, UsageError("usage: !directory show-members on|off [room]")
		}
		target, info, err := t.target(inv, inv.Args[2:])
		if err != nil {
			return nil, err
		}
		if entry, ok := inv.Directory.Entry(target); !ok || !entry.Public {
			return nil, UsageError("%s is not publicly listed", target)
		}
		if err := inv.Directory.SetShowMembers(ctx, subjectType(info), string(target), show, string(inv.Actor)); err != nil {
			return nil, err
		}
		return &Result{Text: fmt.Sprintf("Member names for %s: %t.", target, show)}, nil

	case "refresh":
		inv.Directory.Trigger()
		return &Result{Text: "Directory refresh queued."}, nil

	default:
		return nil, UsageError("unknown directory action %q", action)
	}
}

func (t *directoryTool) status(inv *Invocation) (*Result, error) {
	entry, ok := inv.Directory.Entry(inv.RoomID)
	if !ok {
		return &Result{Text: fmt.Sprintf("Room: %s\nPublic listing: no (not in the server's public directory)\nIf unsure, the website hides it.", inv.RoomID)}, nil
	}
	hidden, showMembers, override := inv.Directory.Override(string(inv.RoomID))
	page := "r"
	if entry.Kind == pb.RoomTypeSpace {
		page = "c"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Directory status for %s\n", inv.RoomID)
	fmt.Fprintf(&b, "Name: %s\nKind: %s\nJoin rule: %s\nMatrix public: %t\nWebsite listed: %t\nHidden override: %t (%t)\nMember names: %t (override %t)\nPage: /%s/%s\n",
		entry.Name, entry.Kind, entry.JoinRule, entry.Public, entry.Listed,
		hidden, override, entry.ShowMembers, showMembers, page, entry.Slug)
	return &Result{Text: b.String()}, nil
}

func (t *directoryTool) target(inv *Invocation, args []string) (id.RoomID, matrix.RoomInfo, error) {
	target := inv.RoomID
	if len(args) > 0 {
		target = id.RoomID(args[0])
		if !strings.HasPrefix(string(target), "!") {
			return "", matrix.RoomInfo{}, UsageError("room must be a room ID starting with '!'")
		}
	}
	info, err := targetRoomAdmin(inv, target)
	if err != nil {
		return "", matrix.RoomInfo{}, err
	}
	if info.RoomID == "" {
		return "", matrix.RoomInfo{}, UsageError("the bot has no state for %s", target)
	}
	return target, info, nil
}

func subjectType(info matrix.RoomInfo) string {
	if info.Kind() == pb.RoomTypeSpace {
		return pb.RoomTypeSpace
	}
	return pb.RoomTypeRoom
}
