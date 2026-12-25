// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

// ---------------------------------------------------------------------------
// invite
// ---------------------------------------------------------------------------

type inviteTool struct{ baseTool }

func newInviteTool() *inviteTool {
	return &inviteTool{baseTool{meta: newMeta("invite", "Invitations", "Review and approve pending room invites.", "admin",
		Command{Name: "invite", Usage: "!invite list | !invite accept <room> | !invite deny <room> | !invite info <room>", Description: "Manage invites"})}}
}

func (t *inviteTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 || inv.Args[0] == "list" {
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionInvites,
			"status = {:status}", "-created", 50, 0,
			map[string]any{"status": pb.InviteStatusPending})
		if err != nil {
			return nil, err
		}
		visible := make([]*core.Record, 0, len(records))
		for _, rec := range records {
			if !hasOwnerRole(inv.Decision.Roles) {
				ok, _ := inv.Bot.CanManageInvite(inv.Actor, id.RoomID(rec.GetString(pb.FieldRoomID)))
				if !ok {
					continue
				}
			}
			visible = append(visible, rec)
		}
		if len(visible) == 0 {
			return &Result{Text: "No pending invites you can approve."}, nil
		}
		var b strings.Builder
		b.WriteString("Pending invites:\n")
		for _, rec := range visible {
			fmt.Fprintf(&b, "- %s (%s) from %s, kind=%s, rule=%s, inviter=%s\n",
				rec.GetString(pb.FieldRoomID),
				rec.GetString(pb.FieldName),
				rec.GetString(pb.FieldInviter),
				rec.GetString(pb.FieldRoomType),
				rec.GetString(pb.FieldJoinRule),
				rec.GetString(pb.FieldInviterAuthority),
			)
		}
		return &Result{Text: b.String()}, nil
	}

	action := strings.ToLower(inv.Args[0])
	if len(inv.Args) < 2 {
		return nil, UsageError("usage: !invite %s <room>", action)
	}
	roomID := id.RoomID(inv.Args[1])
	if !strings.HasPrefix(string(roomID), "!") {
		return nil, UsageError("room must be a room ID starting with '!'")
	}

	switch action {
	case "accept", "deny":
		if !hasOwnerRole(inv.Decision.Roles) {
			ok, reason := inv.Bot.CanManageInvite(inv.Actor, roomID)
			if !ok {
				return nil, UsageError("%s", reason)
			}
		}
		approve := action == "accept"
		if err := inv.Bot.ApproveInvite(ctx, roomID, approve, string(inv.Actor)); err != nil {
			return nil, err
		}
		if approve {
			return &Result{Text: fmt.Sprintf("Joining %s.", roomID)}, nil
		}
		return &Result{Text: fmt.Sprintf("Rejected invite to %s.", roomID)}, nil
	case "info":
		if !hasOwnerRole(inv.Decision.Roles) {
			ok, reason := inv.Bot.CanManageInvite(inv.Actor, roomID)
			if !ok {
				return nil, UsageError("%s", reason)
			}
		}
		rec, err := inv.Bot.App().FindFirstRecordByFilter(pb.CollectionInvites,
			"room_id = {:id}", map[string]any{"id": string(roomID)})
		if err != nil {
			return nil, UsageError("no invite recorded for %s", roomID)
		}
		return &Result{Text: fmt.Sprintf(
			"Room: %s\nName: %s\nInviter: %s\nKind: %s\nRule: %s\nStatus: %s\nInviter authority: %s (PL %d, known=%t)\nClaimed by: %s\nDecided by: %s\nError: %s",
			roomID,
			rec.GetString(pb.FieldName),
			rec.GetString(pb.FieldInviter),
			rec.GetString(pb.FieldRoomType),
			rec.GetString(pb.FieldJoinRule),
			rec.GetString(pb.FieldStatus),
			rec.GetString(pb.FieldInviterAuthority),
			rec.GetInt(pb.FieldInviterPL),
			rec.GetBool(pb.FieldRoomPLKnown),
			rec.GetString(pb.FieldInvitePlugin),
			rec.GetString(pb.FieldDecidedBy),
			rec.GetString(pb.FieldError),
		)}, nil
	default:
		return nil, UsageError("unknown invite action %q", action)
	}
}

// ---------------------------------------------------------------------------
// join
// ---------------------------------------------------------------------------

type joinTool struct{ baseTool }

func newJoinTool() *joinTool {
	return &joinTool{baseTool{meta: newMeta("join", "Join", "Join a room or space by ID or alias.", "admin",
		Command{Name: "join", Usage: "!join <room-id-or-alias>", Description: "Join a room through the rate-limited queue"})}}
}

func (t *joinTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) < 1 {
		return nil, UsageError("usage: !join <room-id-or-alias>")
	}
	target := inv.Args[0]
	roomID := id.RoomID(target)
	if strings.HasPrefix(target, "#") {
		resolved, err := inv.Bot.Client().ResolveAlias(ctx, id.RoomAlias(target))
		if err != nil {
			return nil, fmt.Errorf("resolve alias: %w", err)
		}
		roomID = resolved.RoomID
	}
	if !strings.HasPrefix(string(roomID), "!") {
		return nil, UsageError("target must be a room ID or alias")
	}
	if info, ok := inv.Bot.RoomInfo(roomID); ok {
		if info.Membership == event.MembershipJoin {
			if _, err := targetRoomAdmin(inv, roomID); err != nil {
				return nil, err
			}
			return &Result{Text: fmt.Sprintf("Already joined %s.", roomID)}, nil
		}
		if _, err := targetRoomAdmin(inv, roomID); err != nil {
			return nil, err
		}
	} else if !hasOwnerRole(inv.Decision.Roles) {
		// A room admin can invite the bot to their room, but a global admin
		// command must not be able to force a join into an unverified room.
		return nil, UsageError("the bot has no state for this room; ask a room admin to invite it or use an owner account")
	}
	inv.Bot.EnqueueJoin(matrix.JoinRequest{RoomID: roomID, Source: "manual", Reason: "joined by " + string(inv.Actor)})
	return &Result{Text: fmt.Sprintf("Queued join for %s.", roomID)}, nil
}

// ---------------------------------------------------------------------------
// leave
// ---------------------------------------------------------------------------

type leaveTool struct{ baseTool }

func newLeaveTool() *leaveTool {
	return &leaveTool{baseTool{meta: newMeta("leave", "Leave", "Leave the current room or a given room.", "admin",
		Command{Name: "leave", Usage: "!leave [room-id]", Description: "Leave a room"})}}
}

func (t *leaveTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	roomID := inv.RoomID
	if len(inv.Args) > 0 {
		roomID = id.RoomID(inv.Args[0])
		if !strings.HasPrefix(string(roomID), "!") {
			return nil, UsageError("room must be a room ID starting with '!'")
		}
	}
	info, err := requireJoinedTarget(inv, roomID)
	if err != nil {
		return nil, err
	}
	if err := inv.Bot.LeaveRoom(ctx, roomID, "left by "+string(inv.Actor)); err != nil {
		return nil, err
	}
	if info.Kind() == pb.RoomTypeSpace {
		inv.Bot.LeaveSpaceChildren(ctx, roomID)
	}
	return &Result{Text: fmt.Sprintf("Left %s.", roomID)}, nil
}

// ---------------------------------------------------------------------------
// space
// ---------------------------------------------------------------------------

type spaceTool struct{ baseTool }

func newSpaceTool() *spaceTool {
	return &spaceTool{baseTool{meta: newMeta("space", "Spaces", "List, synchronise or inspect spaces.", "admin",
		Command{Name: "space", Usage: "!space list | !space sync <space> | !space children <space> | !space leave <space> | !space autojoin on|off|status|scan <space>", Description: "Manage space membership and enrollment"})}}
}

func (t *spaceTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 || inv.Args[0] == "list" {
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionRooms,
			"room_type = {:type} && membership = {:membership}", "name", 100, 0,
			map[string]any{"type": pb.RoomTypeSpace, "membership": string(event.MembershipJoin)})
		if err != nil {
			return nil, err
		}
		settings := inv.Bot.Settings()
		visible := make([]*core.Record, 0, len(records))
		for _, rec := range records {
			if hasOwnerRole(inv.Decision.Roles) {
				visible = append(visible, rec)
				continue
			}
			info, ok := inv.Bot.RoomInfo(id.RoomID(rec.GetString(pb.FieldRoomID)))
			if ok && info.ActorPowerLevel(inv.Actor) >= settings.AdminPowerLevel {
				visible = append(visible, rec)
			}
		}
		if len(visible) == 0 {
			return &Result{Text: "No joined spaces you administer."}, nil
		}
		var b strings.Builder
		b.WriteString("Joined spaces you administer:\n")
		for _, rec := range visible {
			children, _ := inv.Bot.App().CountRecords(pb.CollectionSpaceChildren,
				countExp("space_id = {:space}", map[string]any{"space": rec.GetString(pb.FieldRoomID)}))
			fmt.Fprintf(&b, "- %s (%s), %d children\n", rec.GetString(pb.FieldName), rec.GetString(pb.FieldRoomID), children)
		}
		return &Result{Text: b.String()}, nil
	}

	action := strings.ToLower(inv.Args[0])
	if action == "autojoin" {
		if len(inv.Args) < 3 {
			return nil, UsageError("usage: !space autojoin on|off|status|scan <space-id>")
		}
		spaceID := id.RoomID(inv.Args[2])
		if !strings.HasPrefix(string(spaceID), "!") {
			return nil, UsageError("space must be a room ID starting with '!'")
		}
		info, err := targetSpaceAdmin(inv, spaceID)
		if err != nil {
			return nil, err
		}
		// Enrollment is a target-space membership action. Butler's global
		// owner role does not replace administrator power in this Space.
		if info.ActorPowerLevel(inv.Actor) < inv.Bot.Settings().AdminPowerLevel {
			return nil, UsageError("you need space admin power in %s for this action", spaceID)
		}
		switch strings.ToLower(inv.Args[1]) {
		case "on":
			if err := inv.Bot.EnableSpaceEnrollment(ctx, spaceID, true, inv.Actor); err != nil {
				return nil, err
			}
			return &Result{Text: fmt.Sprintf("Space enrollment enabled for %s. Existing members and rooms will be reconciled.", spaceID)}, nil
		case "off":
			if err := inv.Bot.EnableSpaceEnrollment(ctx, spaceID, false, inv.Actor); err != nil {
				return nil, err
			}
			return &Result{Text: fmt.Sprintf("Space enrollment disabled for %s. Existing room memberships are unchanged.", spaceID)}, nil
		case "scan":
			inv.Bot.WakeSpaceEnrollment()
			return &Result{Text: fmt.Sprintf("Space enrollment reconciliation queued for %s.", spaceID)}, nil
		case "status":
			status := inv.Bot.SpaceEnrollmentStatus(spaceID)
			return &Result{Text: fmt.Sprintf(
				"Space enrollment for %s\nActive: %v\nChanged by: %v\nChanged at: %v\nLast scan: %v\nAdmin join API: %v (%v)\nTargets: %v\nJoins: %v",
				spaceID, status.Active, status.ChangedBy, status.ChangedAt, status.LastScanAt,
				status.AdminCapable, status.AdminError, status.Targets, status.Joins,
			)}, nil
		default:
			return nil, UsageError("unknown autojoin action %q", inv.Args[1])
		}
	}
	if len(inv.Args) < 2 {
		return nil, UsageError("usage: !space %s <space-id>", action)
	}
	spaceID := id.RoomID(inv.Args[1])
	if !strings.HasPrefix(string(spaceID), "!") {
		return nil, UsageError("space must be a room ID starting with '!'")
	}
	info, err := targetSpaceAdmin(inv, spaceID)
	if err != nil {
		return nil, err
	}

	switch action {
	case "sync":
		if info.Membership != event.MembershipJoin {
			return nil, UsageError("the bot is not joined to %s", spaceID)
		}
		inv.Bot.StartSpaceWalk(spaceID)
		inv.Bot.WakeSpaceEnrollment()
		return &Result{Text: fmt.Sprintf("Space %s synchronisation started. Children are joined through the queue; progress is persisted.", spaceID)}, nil
	case "children":
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionSpaceChildren,
			"space_id = {:space}", "order_key,child_id", 200, 0,
			map[string]any{"space": string(spaceID)})
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return &Result{Text: "No children recorded. Run !space sync first."}, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Children of %s:\n", spaceID)
		for _, rec := range records {
			fmt.Fprintf(&b, "- %s [%s] %s\n",
				rec.GetString(pb.FieldChildID),
				rec.GetString(pb.FieldChildType),
				rec.GetString(pb.FieldJoinStatus),
			)
		}
		return &Result{Text: b.String()}, nil
	case "leave":
		if info.Membership != event.MembershipJoin {
			return nil, UsageError("the bot is not joined to %s", spaceID)
		}
		if err := inv.Bot.LeaveRoom(ctx, spaceID, "space left by "+string(inv.Actor)); err != nil {
			return nil, err
		}
		inv.Bot.LeaveSpaceChildren(ctx, spaceID)
		return &Result{Text: fmt.Sprintf("Left space %s.", spaceID)}, nil
	default:
		return nil, UsageError("unknown space action %q", action)
	}
}

func countExp(filter string, params map[string]any) dbx.Expression {
	return dbx.NewExp(filter, dbx.Params(params))
}
