// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
)

// allCollections is the single schema source of truth for fresh databases
// and the idempotent schema-sync migration.
func allCollections() []*core.Collection {
	return []*core.Collection{
		settingsCollection(),
		stateCollection(),
		inboxCollection(),
		outboxCollection(),
		cryptoStatusCollection(),
		featureSettingsCollection(),
		featurePoliciesCollection(),
		featureStateCollection(),
		jobsCollection(),
		scheduledCollection(),
	}
}

func settingsCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionSettings)
	c.Fields.Add(
		number(pb.FieldJoinRate),
		integer(pb.FieldSpaceMaxDepth),
		integer(pb.FieldRetentionHours),
		boolean(pb.FieldDirectoryEnabled),
		integer(pb.FieldDirectoryRefresh),
		integer(pb.FieldDirectoryStale),
		integer(pb.FieldDirectoryMaxEntries),
	)
	return c
}

func stateCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionState)
	c.Fields.Add(text(pb.FieldStateKey, true), jsonField(pb.FieldStateValue))
	c.AddIndex("idx_state_key", true, "key", "")
	return c
}

func inboxCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionInbox)
	c.Fields.Add(
		text(pb.FieldEventID, true),
		text(pb.FieldRoomID, false),
		text(pb.FieldEventType, false),
		text(pb.FieldSender, false),
		integer(pb.FieldOriginServerTS),
		selectOne(pb.FieldSource, pb.InboxSourceSync, pb.InboxSourceTransaction),
		selectOne(pb.FieldStatus, pb.InboxPending, pb.InboxProcessing, pb.InboxDone, pb.InboxSkipped, pb.InboxFailed),
		integer(pb.FieldAttempts),
		longText(pb.FieldLastError),
		date(pb.FieldProcessedAt),
	)
	c.AddIndex("idx_inbox_event_id", true, "event_id", "")
	c.AddIndex("idx_inbox_status", false, "status", "")
	c.AddIndex("idx_inbox_processed", false, "status,processed_at", "")
	return c
}

func outboxCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionOutbox)
	c.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldTxnID, true),
		text(pb.FieldEventType, false),
		jsonField(pb.FieldContent),
		selectOne(pb.FieldStatus, pb.OutboxPending, pb.OutboxSending, pb.OutboxSent, pb.OutboxFailed, pb.OutboxDead),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		longText(pb.FieldLastError),
		text(pb.FieldSentEventID, false),
		text(pb.FieldCreatedBy, false),
		text(pb.FieldDeliveryRecipient, false),
		text(pb.FieldDeliveryFeature, false),
		selectOne(pb.FieldMessageOperation, pb.MessageSend, pb.MessageReplaceable, pb.MessageEdit, pb.MessageRedact),
		selectOne(pb.FieldMessageState, pb.MessageOpen, pb.MessageSent, pb.MessageDirect, pb.MessageFinalizing, pb.MessageSettled),
		text(pb.FieldMessageParent, false),
		selectOne(pb.FieldMessageFinalAction, pb.MessageActionReplace, pb.MessageActionRemove),
		jsonField(pb.FieldMessageFinal),
		text(pb.FieldMessageTarget, false),
	)
	c.AddIndex("idx_outbox_txn", true, "txn_id", "")
	c.AddIndex("idx_outbox_status", false, "status,next_attempt_at", "")
	c.AddIndex("idx_outbox_message_parent", false, pb.FieldMessageParent, "")
	c.AddIndex("idx_outbox_status_created", false, "status,created", "")
	return c
}

func cryptoStatusCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionCryptoStatus)
	c.Fields.Add(
		text(pb.FieldUserID, false),
		text(pb.FieldDeviceID, false),
		text(pb.FieldFingerprint, false),
		text(pb.FieldIdentityKey, false),
		text(pb.FieldSigningKey, false),
		integer(pb.FieldOTKCount),
		date(pb.FieldLastKeySync),
		boolean(pb.FieldE2EEEnabled),
		longText(pb.FieldLastError),
	)
	return c
}

func featureSettingsCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionFeatureSettings)
	c.Fields.Add(
		text(pb.FieldFeature, true),
		selectOne(pb.FieldTargetType, pb.RoomTypeSpace, pb.RoomTypeRoom),
		text(pb.FieldTargetID, true),
		boolean(pb.FieldEnabled),
		jsonField(pb.FieldConfig),
		text(pb.FieldChangedBy, false),
		date(pb.FieldChangedAt),
	)
	c.AddIndex("idx_feature_settings_unique", true, "feature,target_type,target_id", "")
	return c
}

func featurePoliciesCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionFeaturePolicies)
	c.Fields.Add(
		text(pb.FieldFeature, true),
		text(pb.FieldPolicyRoomID, true),
		boolean(pb.FieldPolicyAllowed),
		jsonField(pb.FieldPolicyCommands),
		selectOne(pb.FieldPolicyChat, pb.PolicyChatInherit, pb.PolicyChatAllow, pb.PolicyChatDeny),
		text(pb.FieldChangedBy, false),
		date(pb.FieldChangedAt),
	)
	c.AddIndex("idx_feature_policies_unique", true, "feature,room_id", "")
	c.AddIndex("idx_feature_policies_room", false, "room_id", "")
	return c
}

func featureStateCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionFeatureState)
	c.Fields.Add(
		text(pb.FieldFeature, true),
		text(pb.FieldStateNamespace, true),
		text(pb.FieldStateKey, true),
		jsonField(pb.FieldStateValue),
	)
	c.AddIndex("idx_feature_state_unique", true, "feature,namespace,key", "")
	c.AddIndex("idx_feature_state_namespace", false, "namespace", "")
	c.AddIndex("idx_feature_state_feature_namespace", false, "feature,namespace", "")
	return c
}

func jobsCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionFrameworkJobs)
	c.Fields.Add(
		text(pb.FieldJobFeature, true),
		text(pb.FieldJobQueue, true),
		text(pb.FieldJobKey, true),
		jsonField(pb.FieldJobPayload),
		jsonField(pb.FieldJobResult),
		selectOne(pb.FieldStatus, pb.JobPending, pb.JobProcessing, pb.JobFailed, pb.JobDone, pb.JobSkipped),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		longText(pb.FieldLastError),
	)
	c.AddIndex("idx_framework_jobs_unique", true, "feature,queue,dedupe_key", "")
	c.AddIndex("idx_framework_jobs_due", false, "feature,queue,status,next_attempt_at", "")
	c.AddIndex("idx_framework_jobs_status_updated", false, "status,updated", "")
	return c
}

func scheduledCollection() *core.Collection {
	c := core.NewBaseCollection(pb.CollectionScheduled)
	c.Fields.Add(
		text(pb.FieldFeature, true),
		text(pb.FieldScheduledKey, true),
		text(pb.FieldRoomID, true),
		text(pb.FieldUserID, true),
		date(pb.FieldDueAt),
		text(pb.FieldLead, false),
		longText(pb.FieldText),
	)
	c.AddIndex("idx_framework_scheduled_unique", true, "feature,dedupe_key", "")
	c.AddIndex("idx_framework_scheduled_due", false, "due_at", "")
	return c
}
