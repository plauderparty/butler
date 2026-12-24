// SPDX-License-Identifier: GPL-3.0-or-later

// Package pb contains the PocketBase collection contract: names, field names
// and small typed helpers. It is the single place where the schema is
// referenced by Go code, so a rename only has to happen once.
package pb

// Collection names.
const (
	CollectionSettings      = "bot_settings"
	CollectionState         = "bot_state"
	CollectionUsers         = "matrix_users"
	CollectionRooms         = "matrix_rooms"
	CollectionRoomMembers   = "room_members"
	CollectionSpaceChildren = "space_children"
	CollectionEnrollments   = "space_enrollments"
	CollectionEnrollTargets = "space_enrollment_targets"
	CollectionEnrollJoins   = "space_enrollment_joins"
	CollectionInvites       = "matrix_invites"
	CollectionInbox         = "matrix_inbox"
	CollectionCryptoStatus  = "bot_crypto_status"
	CollectionGroups        = "permission_groups"
	CollectionGroupMembers  = "permission_group_members"
	CollectionGrants        = "permission_grants"
	CollectionTools         = "tools"
	CollectionToolScopes    = "tool_scopes"
	CollectionJobs          = "bot_jobs"
	CollectionOutbox        = "bot_outbox"
	CollectionAudit         = "audit_log"
	CollectionNotes         = "tool_notes"
	CollectionWarnings      = "tool_warnings"

	CollectionDirectoryOverrides = "directory_overrides"
	CollectionPlugins            = "plugins"
	CollectionPluginScopes       = "plugin_scopes"
)

// Fixed record IDs for singleton collections.
const (
	SettingsRecordID     = "bsettings000001"
	CryptoStatusRecordID = "cryptostatus001"
)

// Fixed record IDs for the system permission groups. Stable IDs keep seeds
// and grants valid across migrations and upgrades.
const (
	GroupOwnerID     = "pgrpowner000001"
	GroupAdminID     = "pgrpadmin000001"
	GroupModeratorID = "pgrpmoderator01"
	GroupEveryoneID  = "pgrpeveryone001"
)

// System group slugs.
const (
	GroupOwner     = "owner"
	GroupAdmin     = "admin"
	GroupModerator = "moderator"
	GroupEveryone  = "everyone"
)

// bot_settings fields.
const (
	FieldCommandPrefixes     = "command_prefixes"
	FieldDMPolicy            = "dm_policy"
	FieldInviteSpaceMode     = "invite_space_mode"
	FieldInviteRoomMode      = "invite_room_mode"
	FieldInviteDMMode        = "invite_dm_mode"
	FieldInviteCallMode      = "invite_call_mode"
	FieldAutoJoinAllowlist   = "auto_join_allowlist"
	FieldAutoJoinDenylist    = "auto_join_denylist"
	FieldAdminRoomID         = "admin_room_id"
	FieldSpaceAutoJoin       = "space_auto_join_children"
	FieldSpaceLeaveChildren  = "space_leave_children"
	FieldSpaceMaxDepth       = "space_max_depth"
	FieldJoinRate            = "join_rate_per_second"
	FieldRetentionInboxDays  = "retention_inbox_days"
	FieldRetentionAuditDays  = "retention_audit_days"
	FieldAdminPowerLevel     = "admin_power_level"
	FieldModeratorPowerLevel = "moderator_power_level"
	FieldAuditRedactArgs     = "audit_redact_args"

	FieldRequireAdminInvites  = "require_admin_invites"
	FieldAllowRemoteInvites   = "allow_remote_invites"
	FieldMaxPendingInvites    = "max_pending_invites"
	FieldCommandUserPerMinute = "command_user_per_minute"
	FieldCommandRoomPerMinute = "command_room_per_minute"

	FieldDirectoryEnabled         = "directory_enabled"
	FieldDirectoryIncludeRemote   = "directory_include_remote"
	FieldDirectoryRequireJoined   = "directory_require_joined"
	FieldDirectoryShowMemberNames = "directory_show_member_names"
	FieldDirectoryRefreshSeconds  = "directory_refresh_seconds"
	FieldDirectoryStaleSeconds    = "directory_stale_seconds"
	FieldDirectoryMaxEntries      = "directory_max_entries"
)

// bot_state fields.
const (
	FieldStateKey   = "key"
	FieldStateValue = "value"
)

// matrix_users fields.
const (
	FieldMXID        = "mxid"
	FieldDisplayName = "display_name"
	FieldAvatarURL   = "avatar_url"
	FieldMembership  = "membership"
	FieldFirstSeen   = "first_seen"
	FieldLastSeen    = "last_seen"
	FieldNotifyDM    = "notify_dm"
	FieldIgnored     = "ignored"
	FieldBanned      = "banned"
	FieldNote        = "note"
)

// matrix_rooms fields.
const (
	FieldRoomID        = "room_id"
	FieldAlias         = "alias"
	FieldName          = "name"
	FieldTopic         = "topic"
	FieldRoomType      = "room_type"
	FieldIsDirect      = "is_direct"
	FieldEncrypted     = "encrypted"
	FieldJoinRule      = "join_rule"
	FieldBotPowerLevel = "bot_power_level"
	FieldPowerLevels   = "power_levels"
	FieldJoinSource    = "join_source"
	FieldBlockedReason = "join_blocked_reason"
	FieldTombstoneOf   = "tombstone_of"
	FieldUpgradedTo    = "upgraded_to"
	FieldAutoRejoin    = "auto_rejoin"
	FieldLastEventAt   = "last_event_at"
	FieldMemberCount   = "member_count"
	FieldParentSpace   = "parent_space"
)

// room_members fields.
const (
	FieldRoom       = "room"
	FieldUserID     = "user_id"
	FieldPowerLevel = "power_level"
)

// space_children fields.
const (
	FieldSpaceID    = "space_id"
	FieldChildID    = "child_id"
	FieldChildType  = "child_type"
	FieldVia        = "via"
	FieldSuggested  = "suggested"
	FieldOrderKey   = "order_key"
	FieldJoinStatus = "join_status"
	FieldLastError  = "last_error"
	FieldAttempts   = "attempts"
)

// matrix_invites fields.
const (
	FieldInviter          = "inviter"
	FieldStripped         = "stripped_state"
	FieldStatus           = "status"
	FieldDecidedBy        = "decided_by"
	FieldDecidedAt        = "decided_at"
	FieldHandledAt        = "handled_at"
	FieldError            = "error"
	FieldInviterPL        = "inviter_power_level"
	FieldInviterIsAdmin   = "inviter_is_admin"
	FieldInviterAuthority = "inviter_authority"
	FieldRoomPLKnown      = "power_levels_known"
	FieldInvitePlugin     = "plugin_key"
)

// space_enrollments fields.
const (
	FieldChangedBy  = "changed_by"
	FieldChangedAt  = "changed_at"
	FieldLastScanAt = "last_scan_at"
)

// space_enrollment_targets fields.
const ()

// directory_overrides fields.
const (
	FieldHidden      = "hidden"
	FieldShowMembers = "show_members"
	FieldUpdatedBy   = "updated_by"
)

// plugins fields.
const (
	FieldPluginKey    = "key"
	FieldPluginConfig = "config"
	FieldPlugin       = "plugin"
)

// matrix_inbox fields.
const (
	FieldEventID        = "event_id"
	FieldEventType      = "event_type"
	FieldSender         = "sender"
	FieldOriginServerTS = "origin_server_ts"
	FieldRaw            = "raw"
	FieldSource         = "source"
	FieldProcessedAt    = "processed_at"
)

// bot_crypto_status fields.
const (
	FieldDeviceID    = "device_id"
	FieldFingerprint = "fingerprint"
	FieldIdentityKey = "identity_key"
	FieldSigningKey  = "signing_key"
	FieldOTKCount    = "otk_count"
	FieldLastKeySync = "last_key_sync"
	FieldE2EEEnabled = "e2ee_enabled"
)

// permission_groups fields.
const (
	FieldSlug        = "slug"
	FieldDescription = "description"
	FieldPriority    = "priority"
	FieldIsSystem    = "is_system"
	FieldEnabled     = "enabled"
)

// permission_group_members fields.
const (
	FieldGroup       = "group"
	FieldSubjectType = "subject_type"
	FieldSubjectID   = "subject_id"
	FieldExpiresAt   = "expires_at"
)

// permission_grants fields.
const (
	FieldTool       = "tool"
	FieldActions    = "actions"
	FieldEffect     = "effect"
	FieldScopeType  = "scope_type"
	FieldScopeID    = "scope_id"
	FieldConditions = "conditions"
)

// tools fields.
const (
	FieldKey             = "key"
	FieldCategory        = "category"
	FieldDMAllowed       = "dm_allowed"
	FieldRoomAllowed     = "room_allowed"
	FieldSpaceAllowed    = "space_allowed"
	FieldThreadAllowed   = "thread_allowed"
	FieldCallAllowed     = "call_allowed"
	FieldMinPowerLevel   = "min_power_level"
	FieldDefaultPolicy   = "default_policy"
	FieldRequiredGroups  = "required_groups"
	FieldCooldownSeconds = "cooldown_seconds"
	FieldRateLimit       = "rate_limit"
	FieldConfig          = "config"
	FieldCommands        = "commands"
	FieldVersion         = "version"
	FieldBuiltin         = "builtin"
)

// tool_scopes fields.
const (
	FieldScopeEnabled = "enabled"
)

// bot_jobs fields.
const (
	FieldJobTool          = "tool"
	FieldKind             = "kind"
	FieldSchedule         = "schedule"
	FieldTimezone         = "timezone"
	FieldPayload          = "payload"
	FieldTargetRoomID     = "target_room_id"
	FieldTargetUserID     = "target_user_id"
	FieldCreatedBy        = "created_by"
	FieldNextRunAt        = "next_run_at"
	FieldLastRunAt        = "last_run_at"
	FieldMaxAttempts      = "max_attempts"
	FieldLeaseUntil       = "lease_until"
	FieldPermissionPolicy = "permission_policy"
)

// bot_outbox fields.
const (
	FieldTxnID         = "txn_id"
	FieldContent       = "content"
	FieldNextAttemptAt = "next_attempt_at"
	FieldSentEventID   = "sent_event_id"
	FieldJobID         = "job_id"
)

// audit_log fields.
const (
	FieldActor      = "actor"
	FieldActorRole  = "actor_role"
	FieldAction     = "action"
	FieldArgs       = "args"
	FieldResult     = "result"
	FieldDetail     = "detail"
	FieldDurationMS = "duration_ms"
)

// tool_notes fields.
const (
	FieldBody = "body"
	FieldTags = "tags"
)

// tool_warnings fields.
const (
	FieldReason = "reason"
)

// Values used by several packages.
const (
	RoomTypeRoom  = "room"
	RoomTypeSpace = "space"
	RoomTypeDM    = "dm"
	RoomTypeCall  = "call"

	JoinStatusPending     = "pending"
	JoinStatusJoining     = "joining"
	JoinStatusJoined      = "joined"
	JoinStatusNeedsInvite = "needs_invite"
	JoinStatusKnocked     = "knocked"
	JoinStatusForbidden   = "forbidden"
	JoinStatusFailed      = "failed"
	JoinStatusLeft        = "left"

	InviteStatusPending  = "pending"
	InviteStatusAccepted = "accepted"
	InviteStatusDenied   = "denied"
	InviteStatusBlocked  = "blocked"
	InviteStatusFailed   = "failed"

	EnrollTargetEligible    = "eligible"
	EnrollTargetPendingJoin = "pending_join"
	EnrollTargetNeedsInvite = "needs_invite"
	EnrollTargetNoParent    = "missing_parent"
	EnrollTargetNoPerm      = "no_invite_permission"
	EnrollTargetLeft        = "left"

	EnrollJoinPending = "pending"
	EnrollJoinJoined  = "joined"
	EnrollJoinSkipped = "skipped"
	EnrollJoinFailed  = "failed"
	EnrollJoinDead    = "dead"

	InviterAuthorityOwner   = "owner"
	InviterAuthorityAdmin   = "admin"
	InviterAuthorityMember  = "member"
	InviterAuthorityUnknown = "unknown"

	OutboxPending = "pending"
	OutboxSending = "sending"
	OutboxSent    = "sent"
	OutboxFailed  = "failed"
	OutboxDead    = "dead"

	JobActive = "active"
	JobPaused = "paused"
	JobDone   = "done"
	JobFailed = "failed"
	JobDead   = "dead"

	EffectAllow = "allow"
	EffectDeny  = "deny"

	ScopeGlobal = "global"
	ScopeSpace  = "space"
	ScopeRoom   = "room"
	ScopeUser   = "user"

	SubjectUser     = "user"
	SubjectRoom     = "room"
	SubjectSpace    = "space"
	SubjectEveryone = "everyone"

	PolicyAllow = "allow"
	PolicyDeny  = "deny"

	ResultAllow = "allow"
	ResultDeny  = "deny"
	ResultOK    = "ok"
	ResultError = "error"
)
