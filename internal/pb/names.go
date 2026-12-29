// SPDX-License-Identifier: GPL-3.0-or-later

// Package pb is the PocketBase schema contract. Schema changes are made in the
// baseline migration during development; obsolete tables are deleted rather
// than carried forward.
package pb

import "strings"

// Filter builders keep schema field names centralised in query strings.
func Eq(field, param string) string {
	return field + " = {:" + param + "}"
}

func And(parts ...string) string {
	return strings.Join(parts, " && ")
}

const (
	FieldID = "id"
)

const (
	CollectionSettings        = "bot_settings"
	CollectionState           = "bot_state"
	CollectionUsers           = "matrix_users"
	CollectionRooms           = "matrix_rooms"
	CollectionRoomMembers     = "room_members"
	CollectionInbox           = "matrix_inbox"
	CollectionOutbox          = "bot_outbox"
	CollectionCryptoStatus    = "bot_crypto_status"
	CollectionFeatureSettings = "feature_settings"
	CollectionMemberJobs      = "member_follow_jobs"
	CollectionBotFollow       = "bot_follow_targets"
)

const (
	SettingsRecordID     = "bsettings000001"
	CryptoStatusRecordID = "cryptostatus001"
)

// PocketBase system timestamp fields present on every collection.
const (
	FieldCreated = "created"
	FieldUpdated = "updated"
)

// bot_settings fields.
const (
	FieldJoinRate            = "join_rate_per_second"
	FieldSpaceMaxDepth       = "space_max_depth"
	FieldRetentionInboxDays  = "retention_inbox_days"
	FieldDirectoryEnabled    = "directory_enabled"
	FieldDirectoryRefresh    = "directory_refresh_seconds"
	FieldDirectoryStale      = "directory_stale_seconds"
	FieldDirectoryMaxEntries = "directory_max_entries"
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
	FieldMembership  = "membership"
	FieldLastSeen    = "last_seen"
)

// matrix_rooms fields.
const (
	FieldRoomID             = "room_id"
	FieldAlias              = "alias"
	FieldName               = "name"
	FieldTopic              = "topic"
	FieldRoomType           = "room_type"
	FieldIsDirect           = "is_direct"
	FieldEncrypted          = "encrypted"
	FieldJoinRule           = "join_rule"
	FieldJoinRuleAllows     = "join_rule_allows"
	FieldBotPowerLevel      = "bot_power_level"
	FieldPowerLevels        = "power_levels"
	FieldCreator            = "creator"
	FieldAdditionalCreators = "additional_creators"
	FieldMemberCount        = "member_count"
	FieldSpaceChildren      = "space_children"
	FieldSpaceParents       = "space_parents"
	FieldCallMembers        = "call_members"
	FieldJoinSource         = "join_source"
	FieldBlockedReason      = "join_blocked_reason"
	FieldTombstoneOf        = "tombstone_of"
	FieldUpgradedTo         = "upgraded_to"
	FieldOwnerKicked        = "owner_kicked"
	FieldLastEventAt        = "last_event_at"
)

// room_members fields.
const (
	FieldRoom       = "room"
	FieldUserID     = "user_id"
	FieldPowerLevel = "power_level"
)

// matrix_inbox fields.
const (
	FieldEventID        = "event_id"
	FieldSender         = "sender"
	FieldOriginServerTS = "origin_server_ts"
	FieldSource         = "source"
	FieldStatus         = "status"
	FieldAttempts       = "attempts"
	FieldLastError      = "last_error"
	FieldProcessedAt    = "processed_at"
)

// Inbox ledger values.
const (
	InboxPending    = "pending"
	InboxProcessing = "processing"
	InboxDone       = "done"
	InboxSkipped    = "skipped"
	InboxFailed     = "failed"
)

const (
	InboxSourceSync        = "sync"
	InboxSourceTransaction = "transaction"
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

// bot_outbox fields.
const (
	FieldTxnID         = "txn_id"
	FieldEventType     = "event_type"
	FieldContent       = "content"
	FieldNextAttemptAt = "next_attempt_at"
	FieldCreatedBy     = "created_by"
	FieldSentEventID   = "sent_event_id"
)

const (
	OutboxPending = "pending"
	OutboxSending = "sending"
	OutboxSent    = "sent"
	OutboxFailed  = "failed"
	OutboxDead    = "dead"
)

// feature_settings fields.
const (
	FieldFeature    = "feature"
	FieldTargetType = "target_type"
	FieldTargetID   = "target_id"
	FieldEnabled    = "enabled"
	FieldConfig     = "config"
	FieldChangedBy  = "changed_by"
	FieldChangedAt  = "changed_at"
)

// member_follow_jobs fields. Attempts/Status/LastError/NextAttemptAt are shared.
const (
	FieldJobSpaceID = "space_id"
	FieldJobRoomID  = "room_id"
	FieldJobUserID  = "user_id"
	FieldJobMode    = "mode"
)

const (
	JobPending = "pending"
	JobDone    = "done"
	JobSkipped = "skipped"
	JobFailed  = "failed"
)

// bot_follow_targets fields.
const (
	FieldFollowSpaceID = "space_id"
	FieldFollowRoomID  = "room_id"
	FieldFollowClaimed = "claimed"
)

const (
	RoomTypeRoom  = "room"
	RoomTypeSpace = "space"
	RoomTypeDM    = "dm"
	RoomTypeCall  = "call"
)
