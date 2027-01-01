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
	CollectionInbox           = "matrix_inbox"
	CollectionOutbox          = "bot_outbox"
	CollectionCryptoStatus    = "bot_crypto_status"
	CollectionFeatureSettings = "feature_settings"
	CollectionFeaturePolicies = "feature_policies"
	CollectionFeatureState    = "feature_state"
	CollectionFrameworkJobs   = "framework_jobs"
	CollectionScheduled       = "framework_scheduled"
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
	FieldRetentionHours      = "retention_hours"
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

// Shared Matrix identifiers used by durable protocol rows.
const (
	FieldRoomID = "room_id"
	FieldUserID = "user_id"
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

	// Conditional notification delivery. Ordinary replies leave both empty.
	FieldDeliveryRecipient = "delivery_recipient"
	FieldDeliveryFeature   = "delivery_feature"

	// Replaceable-message lifecycle. Ordinary outbox rows leave these empty.
	FieldMessageOperation   = "message_operation"
	FieldMessageState       = "message_state"
	FieldMessageParent      = "message_parent"
	FieldMessageFinalAction = "message_final_action"
	FieldMessageFinal       = "message_final_content"
	FieldMessageTarget      = "message_target_event_id"
)

const (
	OutboxPending = "pending"
	OutboxSending = "sending"
	OutboxSent    = "sent"
	OutboxFailed  = "failed"
	OutboxDead    = "dead"
)

// Outbox message operations. An empty operation on legacy rows means send.
const (
	MessageSend        = "send"
	MessageReplaceable = "replaceable"
	MessageEdit        = "edit"
	MessageRedact      = "redact"
)

// Replaceable-message states.
const (
	MessageOpen       = "open"
	MessageSent       = "sent"
	MessageDirect     = "direct"
	MessageFinalizing = "finalizing"
	MessageSettled    = "settled"
)

const (
	MessageActionReplace = "replace"
	MessageActionRemove  = "remove"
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

// feature_policies fields.
const (
	FieldPolicyRoomID   = "room_id"
	FieldPolicyAllowed  = "allowed"
	FieldPolicyCommands = "commands"
	FieldPolicyChat     = "chat"
)

const (
	PolicyChatInherit = "inherit"
	PolicyChatAllow   = "allow"
	PolicyChatDeny    = "deny"
)

// feature_state fields.
const (
	FieldStateNamespace = "namespace"
)

// framework_jobs fields.
const (
	FieldJobFeature = "feature"
	FieldJobQueue   = "queue"
	FieldJobKey     = "dedupe_key"
	FieldJobPayload = "payload"
	FieldJobResult  = "result"
)

const (
	JobPending    = "pending"
	JobProcessing = "processing"
	JobDone       = "done"
	JobSkipped    = "skipped"
	JobFailed     = "failed"
)

// framework_scheduled fields. Rows are pending obligations only and disappear
// when dispatched to the outbox or removed.
const (
	FieldScheduledKey = "dedupe_key"
	FieldDueAt        = "due_at"
	FieldLead         = "lead"
	FieldText         = "text"
)

const (
	RoomTypeRoom  = "room"
	RoomTypeSpace = "space"
	RoomTypeDM    = "dm"
	RoomTypeCall  = "call"
)
