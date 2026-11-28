// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upToolCollections, downToolCollections, "1764300002_tool_collections.go")
}

func upToolCollections(app core.App) error {
	tools := core.NewBaseCollection(pb.CollectionTools)
	tools.Fields.Add(
		text(pb.FieldKey, true),
		text(pb.FieldName, true),
		longText(pb.FieldDescription),
		text(pb.FieldCategory, false),
		boolean(pb.FieldEnabled),
		boolean(pb.FieldDMAllowed),
		boolean(pb.FieldRoomAllowed),
		boolean(pb.FieldSpaceAllowed),
		boolean(pb.FieldThreadAllowed),
		boolean(pb.FieldCallAllowed),
		integer(pb.FieldMinPowerLevel),
		selectOne(pb.FieldDefaultPolicy, pb.PolicyAllow, pb.PolicyDeny),
		jsonField(pb.FieldRequiredGroups),
		integer(pb.FieldCooldownSeconds),
		jsonField(pb.FieldRateLimit),
		jsonField(pb.FieldConfig),
		jsonField(pb.FieldCommands),
		text(pb.FieldVersion, false),
		boolean(pb.FieldBuiltin),
	)
	tools.AddIndex("idx_tools_key", true, "key", "")
	if err := createCollection(app, tools); err != nil {
		return err
	}

	scopes := core.NewBaseCollection(pb.CollectionToolScopes)
	scopes.Fields.Add(
		text(pb.FieldTool, true),
		selectOne(pb.FieldScopeType, pb.ScopeGlobal, pb.ScopeSpace, pb.ScopeRoom, pb.ScopeUser),
		text(pb.FieldScopeID, false),
		boolean(pb.FieldScopeEnabled),
		jsonField(pb.FieldConfig),
		longText(pb.FieldNote),
	)
	scopes.AddIndex("idx_tool_scopes_unique", true, "tool,scope_type,scope_id", "")
	if err := createCollection(app, scopes); err != nil {
		return err
	}

	jobs := core.NewBaseCollection(pb.CollectionJobs)
	jobs.Fields.Add(
		text(pb.FieldName, true),
		text(pb.FieldJobTool, true),
		selectOne(pb.FieldKind, "once", "interval", "cron"),
		text(pb.FieldSchedule, false),
		text(pb.FieldTimezone, false),
		jsonField(pb.FieldPayload),
		text(pb.FieldTargetRoomID, false),
		text(pb.FieldTargetUserID, false),
		text(pb.FieldCreatedBy, false),
		selectOne(pb.FieldStatus, pb.JobActive, pb.JobPaused, pb.JobDone, pb.JobFailed, pb.JobDead),
		date(pb.FieldNextRunAt),
		date(pb.FieldLastRunAt),
		text(pb.FieldLastError, false),
		integer(pb.FieldAttempts),
		integer(pb.FieldMaxAttempts),
		date(pb.FieldLeaseUntil),
		selectOne(pb.FieldPermissionPolicy, "skip", "run_as_bot", "notify"),
		boolean(pb.FieldEnabled),
	)
	jobs.AddIndex("idx_jobs_due", false, "status,next_run_at", "")
	jobs.AddIndex("idx_jobs_tool", false, "tool", "")
	if err := createCollection(app, jobs); err != nil {
		return err
	}

	outbox := core.NewBaseCollection(pb.CollectionOutbox)
	outbox.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldEventType, true),
		jsonField(pb.FieldContent),
		text(pb.FieldTxnID, true),
		selectOne(pb.FieldStatus, pb.OutboxPending, pb.OutboxSending, pb.OutboxSent, pb.OutboxFailed, pb.OutboxDead),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		text(pb.FieldLastError, false),
		text(pb.FieldSentEventID, false),
		text(pb.FieldCreatedBy, false),
		text(pb.FieldJobID, false),
	)
	outbox.AddIndex("idx_outbox_txn", true, "txn_id", "")
	outbox.AddIndex("idx_outbox_due", false, "status,next_attempt_at", "")
	if err := createCollection(app, outbox); err != nil {
		return err
	}

	audit := core.NewBaseCollection(pb.CollectionAudit)
	audit.Fields.Add(
		text(pb.FieldActor, false),
		text(pb.FieldActorRole, false),
		text(pb.FieldTool, false),
		text(pb.FieldAction, false),
		text(pb.FieldRoomID, false),
		text(pb.FieldSpaceID, false),
		jsonField(pb.FieldArgs),
		selectOne(pb.FieldResult, pb.ResultAllow, pb.ResultDeny, pb.ResultOK, pb.ResultError),
		longText(pb.FieldDetail),
		integer(pb.FieldDurationMS),
		text(pb.FieldEventID, false),
	)
	audit.AddIndex("idx_audit_actor", false, "actor", "")
	audit.AddIndex("idx_audit_tool", false, "tool", "")
	audit.AddIndex("idx_audit_room", false, "room_id", "")
	if err := createCollection(app, audit); err != nil {
		return err
	}

	notes := core.NewBaseCollection(pb.CollectionNotes)
	notes.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldUserID, false),
		longText(pb.FieldBody),
		jsonField(pb.FieldTags),
		text(pb.FieldCreatedBy, false),
	)
	notes.AddIndex("idx_notes_room", false, "room_id", "")
	if err := createCollection(app, notes); err != nil {
		return err
	}

	warnings := core.NewBaseCollection(pb.CollectionWarnings)
	warnings.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldUserID, true),
		longText(pb.FieldReason),
		text(pb.FieldCreatedBy, false),
		date(pb.FieldExpiresAt),
	)
	warnings.AddIndex("idx_warnings_room_user", false, "room_id,user_id", "")
	if err := createCollection(app, warnings); err != nil {
		return err
	}

	return nil
}

func downToolCollections(app core.App) error {
	for _, name := range []string{
		pb.CollectionWarnings,
		pb.CollectionNotes,
		pb.CollectionAudit,
		pb.CollectionOutbox,
		pb.CollectionJobs,
		pb.CollectionToolScopes,
		pb.CollectionTools,
	} {
		if err := dropCollection(app, name); err != nil {
			return err
		}
	}
	return nil
}
