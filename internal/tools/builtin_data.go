// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/schedule"
)

// ---------------------------------------------------------------------------
// note
// ---------------------------------------------------------------------------

type noteTool struct{ baseTool }

func newNoteTool() *noteTool {
	meta := newMeta("note", "Notes", "Store and list notes for this room.", "data",
		Command{Name: "note", Usage: "!note add <text> | !note list [n] | !note del <id>", Description: "Room notes stored in PocketBase"})
	meta.MinPowerLevel = 0
	return &noteTool{baseTool{meta: meta}}
}

func (t *noteTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !note add <text> | !note list [n] | !note del <id>")
	}
	switch strings.ToLower(inv.Args[0]) {
	case "add":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !note add <text>")
		}
		collection, err := inv.Bot.App().FindCollectionByNameOrId(pb.CollectionNotes)
		if err != nil {
			return nil, err
		}
		rec := core.NewRecord(collection)
		rec.Set(pb.FieldRoomID, string(inv.RoomID))
		rec.Set(pb.FieldUserID, string(inv.Actor))
		rec.Set(pb.FieldBody, strings.Join(inv.Args[1:], " "))
		rec.Set(pb.FieldTags, []string{})
		rec.Set(pb.FieldCreatedBy, string(inv.Actor))
		if err := inv.Bot.App().Save(rec); err != nil {
			return nil, err
		}
		return &Result{Text: fmt.Sprintf("Note stored (%s).", rec.Id)}, nil

	case "list":
		limit := 20
		if len(inv.Args) > 1 {
			if n, err := strconv.Atoi(inv.Args[1]); err == nil && n > 0 && n <= 100 {
				limit = n
			}
		}
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionNotes,
			"room_id = {:room}", "-created", limit, 0,
			map[string]any{"room": string(inv.RoomID)})
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return &Result{Text: "No notes in this room."}, nil
		}
		var b strings.Builder
		b.WriteString("Notes:\n")
		for _, rec := range records {
			fmt.Fprintf(&b, "- [%s] %s (%s)\n", rec.Id, rec.GetString(pb.FieldBody), rec.GetString(pb.FieldCreatedBy))
		}
		return &Result{Text: b.String()}, nil

	case "del", "delete":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !note del <id>")
		}
		rec, err := inv.Bot.App().FindRecordById(pb.CollectionNotes, inv.Args[1])
		if err != nil {
			return nil, UsageError("note %q not found", inv.Args[1])
		}
		if rec.GetString(pb.FieldRoomID) != string(inv.RoomID) && !hasOwnerRole(inv.Decision.Roles) {
			return nil, UsageError("this note belongs to another room")
		}
		if rec.GetString(pb.FieldCreatedBy) != string(inv.Actor) && !hasModeratorRole(inv.Decision.Roles) {
			return nil, UsageError("only the author or a moderator can delete this note")
		}
		if err := inv.Bot.App().Delete(rec); err != nil {
			return nil, err
		}
		return &Result{Text: "Note deleted."}, nil

	default:
		return nil, UsageError("unknown note action %q", inv.Args[0])
	}
}

// ---------------------------------------------------------------------------
// remind
// ---------------------------------------------------------------------------

type remindTool struct{ baseTool }

func newRemindTool() *remindTool {
	meta := newMeta("remind", "Reminders", "Schedule a reminder for this room.", "data",
		Command{Name: "remind", Usage: "!remind <duration> <text> | !remind list | !remind cancel <id>", Description: "Create and manage reminders"})
	meta.CooldownSeconds = 1
	return &remindTool{baseTool{meta: meta}}
}

func (t *remindTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !remind <duration> <text> | !remind list | !remind cancel <id>")
	}
	switch strings.ToLower(inv.Args[0]) {
	case "list":
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionJobs,
			"created_by = {:user} && tool = {:tool} && status = {:status}", "next_run_at", 25, 0,
			map[string]any{"user": string(inv.Actor), "tool": "remind", "status": pb.JobActive})
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return &Result{Text: "No active reminders."}, nil
		}
		var b strings.Builder
		b.WriteString("Active reminders:\n")
		for _, rec := range records {
			fmt.Fprintf(&b, "- [%s] %s at %s: %s\n",
				rec.Id,
				rec.GetString(pb.FieldName),
				pb.TimeOf(rec, pb.FieldNextRunAt).Format(time.RFC3339),
				payloadText(rec),
			)
		}
		return &Result{Text: b.String()}, nil

	case "cancel":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !remind cancel <id>")
		}
		rec, err := inv.Bot.App().FindRecordById(pb.CollectionJobs, inv.Args[1])
		if err != nil {
			return nil, UsageError("reminder %q not found", inv.Args[1])
		}
		if rec.GetString(pb.FieldTargetRoomID) != string(inv.RoomID) && !hasOwnerRole(inv.Decision.Roles) {
			return nil, UsageError("this reminder belongs to another room")
		}
		if rec.GetString(pb.FieldCreatedBy) != string(inv.Actor) && !hasModeratorRole(inv.Decision.Roles) {
			return nil, UsageError("only the creator or a moderator can cancel this reminder")
		}
		rec.Set(pb.FieldStatus, pb.JobPaused)
		rec.Set(pb.FieldEnabled, false)
		if err := inv.Bot.App().Save(rec); err != nil {
			return nil, err
		}
		return &Result{Text: "Reminder cancelled."}, nil

	default:
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !remind <duration> <text>")
		}
		when, err := parseWhen(inv.Args[0])
		if err != nil {
			return nil, err
		}
		text := strings.Join(inv.Args[1:], " ")
		jobID, err := createJob(inv.Bot.App(), jobParams{
			Name:       "reminder",
			Tool:       "remind",
			Kind:       "once",
			Payload:    map[string]any{"text": text, "mention": string(inv.Actor)},
			TargetRoom: string(inv.RoomID),
			CreatedBy:  string(inv.Actor),
			NextRun:    when,
		})
		if err != nil {
			return nil, err
		}
		return &Result{Text: fmt.Sprintf("Reminder %s scheduled for %s.", jobID, when.Format(time.RFC3339))}, nil
	}
}

func parseWhen(raw string) (time.Time, error) {
	if len(raw) > 1 && (strings.HasSuffix(raw, "d") || strings.HasSuffix(raw, "w")) {
		unit := 24 * time.Hour
		if strings.HasSuffix(raw, "w") {
			unit = 7 * 24 * time.Hour
		}
		n, err := strconv.Atoi(raw[:len(raw)-1])
		if err == nil && n > 0 {
			return time.Now().UTC().Add(time.Duration(n) * unit), nil
		}
		return time.Time{}, UsageError("time must be a duration like 10m/2h/1d or an RFC3339 timestamp")
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d <= 0 {
			return time.Time{}, UsageError("duration must be positive")
		}
		return time.Now().UTC().Add(d), nil
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		if ts.Before(time.Now()) {
			return time.Time{}, UsageError("time is in the past")
		}
		return ts.UTC(), nil
	}
	return time.Time{}, UsageError("time must be a duration like 10m/2h/1d or an RFC3339 timestamp")
}

// ---------------------------------------------------------------------------
// schedule
// ---------------------------------------------------------------------------

type scheduleTool struct{ baseTool }

func newScheduleTool() *scheduleTool {
	return &scheduleTool{baseTool{meta: newMeta("schedule", "Scheduled announcements", "Post recurring messages to this room.", "admin",
		Command{Name: "schedule", Usage: "!schedule add <min> <hour> <dom> <mon> <dow>|@macro <text> | !schedule list | !schedule pause|resume|del <id>", Description: "Manage cron announcements"})}}
}

func (t *scheduleTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !schedule add <cron> <text> | !schedule list | !schedule pause|resume|del <id>")
	}
	switch strings.ToLower(inv.Args[0]) {
	case "list":
		filter := "tool = {:tool}"
		params := map[string]any{"tool": "schedule"}
		if !hasOwnerRole(inv.Decision.Roles) {
			filter += " && target_room_id = {:room}"
			params["room"] = string(inv.RoomID)
		}
		records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionJobs,
			filter, "next_run_at", 50, 0, params)
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return &Result{Text: "No scheduled announcements."}, nil
		}
		var b strings.Builder
		b.WriteString("Scheduled announcements:\n")
		for _, rec := range records {
			fmt.Fprintf(&b, "- [%s] %s room=%s status=%s cron=%q next=%s: %s\n",
				rec.Id,
				rec.GetString(pb.FieldName),
				rec.GetString(pb.FieldTargetRoomID),
				rec.GetString(pb.FieldStatus),
				rec.GetString(pb.FieldSchedule),
				pb.TimeOf(rec, pb.FieldNextRunAt).Format(time.RFC3339),
				payloadText(rec),
			)
		}
		return &Result{Text: b.String()}, nil

	case "pause", "resume", "del", "delete":
		if len(inv.Args) < 2 {
			return nil, UsageError("usage: !schedule %s <id>", inv.Args[0])
		}
		rec, err := inv.Bot.App().FindRecordById(pb.CollectionJobs, inv.Args[1])
		if err != nil {
			return nil, UsageError("job %q not found", inv.Args[1])
		}
		if rec.GetString(pb.FieldTargetRoomID) != string(inv.RoomID) && !hasOwnerRole(inv.Decision.Roles) {
			return nil, UsageError("this job belongs to another room")
		}
		if rec.GetString(pb.FieldCreatedBy) != string(inv.Actor) && !hasModeratorRole(inv.Decision.Roles) {
			return nil, UsageError("only the creator or a moderator can change this job")
		}
		switch strings.ToLower(inv.Args[0]) {
		case "pause":
			rec.Set(pb.FieldStatus, pb.JobPaused)
			rec.Set(pb.FieldEnabled, false)
		case "resume":
			rec.Set(pb.FieldStatus, pb.JobActive)
			rec.Set(pb.FieldEnabled, true)
			if next, err := schedule.Next(rec.GetString(pb.FieldSchedule), time.Now().UTC()); err == nil {
				rec.Set(pb.FieldNextRunAt, next)
			}
		default:
			if err := inv.Bot.App().Delete(rec); err != nil {
				return nil, err
			}
			return &Result{Text: "Job deleted."}, nil
		}
		if err := inv.Bot.App().Save(rec); err != nil {
			return nil, err
		}
		return &Result{Text: "Job updated."}, nil

	case "add":
		var expr string
		var textArgs []string
		if len(inv.Args) >= 2 && strings.HasPrefix(inv.Args[1], "@") {
			expr = inv.Args[1]
			textArgs = inv.Args[2:]
		} else {
			if len(inv.Args) < 7 {
				return nil, UsageError("usage: !schedule add <minute> <hour> <day> <month> <weekday> <text>")
			}
			expr = strings.Join(inv.Args[1:6], " ")
			textArgs = inv.Args[6:]
		}
		if len(textArgs) == 0 {
			return nil, UsageError("usage: !schedule add <cron> <text>")
		}
		if err := schedule.Validate(expr); err != nil {
			return nil, err
		}
		next, err := schedule.Next(expr, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		text := strings.Join(textArgs, " ")
		jobID, err := createJob(inv.Bot.App(), jobParams{
			Name:       "announcement",
			Tool:       "schedule",
			Kind:       "cron",
			Schedule:   expr,
			Timezone:   "UTC",
			Payload:    map[string]any{"text": text},
			TargetRoom: string(inv.RoomID),
			CreatedBy:  string(inv.Actor),
			NextRun:    next,
		})
		if err != nil {
			return nil, err
		}
		return &Result{Text: fmt.Sprintf("Announcement %s scheduled, next run %s.", jobID, next.Format(time.RFC3339))}, nil

	default:
		return nil, UsageError("unknown schedule action %q", inv.Args[0])
	}
}

// ---------------------------------------------------------------------------
// audit
// ---------------------------------------------------------------------------

type auditTool struct{ baseTool }

func newAuditTool() *auditTool {
	return &auditTool{baseTool{meta: newMeta("audit", "Audit log", "Inspect recent permission and tool decisions.", "admin",
		Command{Name: "audit", Usage: "!audit [n]", Description: "Show recent audit entries"})}}
}

func (t *auditTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	limit := 25
	if len(inv.Args) > 0 {
		if n, err := strconv.Atoi(inv.Args[0]); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	filter := "room_id = {:room}"
	params := map[string]any{"room": string(inv.RoomID)}
	if hasOwnerRole(inv.Decision.Roles) {
		filter = ""
		params = nil
	}
	records, err := inv.Bot.App().FindRecordsByFilter(pb.CollectionAudit, filter, "-created", limit, 0, params)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return &Result{Text: "No audit entries."}, nil
	}
	var b strings.Builder
	b.WriteString("Recent audit entries:\n")
	for _, rec := range records {
		fmt.Fprintf(&b, "- %s %s %s/%s => %s (%s)\n",
			pb.TimeOf(rec, "created").Format("2006-01-02 15:04:05"),
			rec.GetString(pb.FieldActor),
			rec.GetString(pb.FieldTool),
			rec.GetString(pb.FieldAction),
			rec.GetString(pb.FieldResult),
			rec.GetString(pb.FieldDetail),
		)
	}
	return &Result{Text: b.String()}, nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

type jobParams struct {
	Name       string
	Tool       string
	Kind       string
	Schedule   string
	Timezone   string
	Payload    map[string]any
	TargetRoom string
	TargetUser string
	CreatedBy  string
	NextRun    time.Time
}

func createJob(app core.App, p jobParams) (string, error) {
	collection, err := app.FindCollectionByNameOrId(pb.CollectionJobs)
	if err != nil {
		return "", err
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldName, p.Name)
	rec.Set(pb.FieldJobTool, p.Tool)
	rec.Set(pb.FieldKind, p.Kind)
	rec.Set(pb.FieldSchedule, p.Schedule)
	rec.Set(pb.FieldTimezone, p.Timezone)
	rec.Set(pb.FieldPayload, p.Payload)
	rec.Set(pb.FieldTargetRoomID, p.TargetRoom)
	rec.Set(pb.FieldTargetUserID, p.TargetUser)
	rec.Set(pb.FieldCreatedBy, p.CreatedBy)
	rec.Set(pb.FieldStatus, pb.JobActive)
	rec.Set(pb.FieldNextRunAt, p.NextRun.UTC())
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldMaxAttempts, 5)
	rec.Set(pb.FieldPermissionPolicy, "notify")
	rec.Set(pb.FieldEnabled, true)
	if err := app.Save(rec); err != nil {
		return "", err
	}
	return rec.Id, nil
}

func payloadText(rec *core.Record) string {
	raw := rec.Get(pb.FieldPayload)
	if raw == nil {
		return ""
	}
	if m, ok := raw.(map[string]any); ok {
		if text, ok := m["text"].(string); ok {
			return text
		}
	}
	return ""
}

func hasModeratorRole(roles []string) bool {
	for _, r := range roles {
		switch r {
		case pb.GroupModerator, pb.GroupAdmin, pb.GroupOwner:
			return true
		}
	}
	return false
}

func hasOwnerRole(roles []string) bool {
	for _, r := range roles {
		if r == pb.GroupOwner {
			return true
		}
	}
	return false
}
