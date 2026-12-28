// SPDX-License-Identifier: GPL-3.0-or-later

// Package migrations contains one clean development baseline. Butler is still
// in development, so schema changes replace this baseline instead of adding
// incremental upgrade migrations.
package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upInitial, downInitial, "1795890000_initial.go")
}

func upInitial(app core.App) error {
	settings := core.NewBaseCollection(pb.CollectionSettings)
	settings.Fields.Add(
		number(pb.FieldJoinRate),
		integer(pb.FieldSpaceMaxDepth),
		integer(pb.FieldRetentionInboxDays),
		boolean(pb.FieldDirectoryEnabled),
		integer(pb.FieldDirectoryRefresh),
		integer(pb.FieldDirectoryStale),
		integer(pb.FieldDirectoryMaxEntries),
	)
	if err := createCollection(app, settings); err != nil {
		return err
	}
	def := config.Defaults()
	rec, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID)
	if err != nil {
		rec = core.NewRecord(settings)
		rec.Id = pb.SettingsRecordID
	}
	rec.Set(pb.FieldJoinRate, def.Matrix.JoinRatePerSecond)
	rec.Set(pb.FieldSpaceMaxDepth, def.Matrix.SpaceMaxDepth)
	rec.Set(pb.FieldRetentionInboxDays, def.Retention.InboxDays)
	rec.Set(pb.FieldDirectoryEnabled, def.Directory.Enabled)
	rec.Set(pb.FieldDirectoryRefresh, def.Directory.RefreshSeconds)
	rec.Set(pb.FieldDirectoryStale, def.Directory.StaleSeconds)
	rec.Set(pb.FieldDirectoryMaxEntries, def.Directory.MaxEntries)
	if err := app.Save(rec); err != nil {
		return err
	}

	state := core.NewBaseCollection(pb.CollectionState)
	state.Fields.Add(text(pb.FieldStateKey, true), jsonField(pb.FieldStateValue))
	state.AddIndex("idx_state_key", true, "key", "")
	if err := createCollection(app, state); err != nil {
		return err
	}

	users := core.NewBaseCollection(pb.CollectionUsers)
	users.Fields.Add(
		text(pb.FieldMXID, true),
		text(pb.FieldDisplayName, false),
		text(pb.FieldAvatarURL, false),
		selectOne(pb.FieldMembership, "join", "leave", "invite", "knock", "ban"),
		date(pb.FieldLastSeen),
	)
	users.AddIndex("idx_users_mxid", true, "mxid", "")
	if err := createCollection(app, users); err != nil {
		return err
	}

	rooms := core.NewBaseCollection(pb.CollectionRooms)
	rooms.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldAlias, false),
		text(pb.FieldName, false),
		longText(pb.FieldTopic),
		selectOne(pb.FieldRoomType, pb.RoomTypeRoom, pb.RoomTypeSpace, pb.RoomTypeDM, pb.RoomTypeCall),
		boolean(pb.FieldIsDirect),
		boolean(pb.FieldEncrypted),
		text(pb.FieldJoinRule, false),
		selectOne(pb.FieldMembership, "join", "leave", "invite", "knock", "ban"),
		integer(pb.FieldBotPowerLevel),
		jsonField(pb.FieldPowerLevels),
		integer(pb.FieldMemberCount),
		jsonField(pb.FieldSpaceChildren),
		jsonField(pb.FieldSpaceParents),
		jsonField(pb.FieldCallMembers),
		text(pb.FieldJoinSource, false),
		text(pb.FieldBlockedReason, false),
		text(pb.FieldTombstoneOf, false),
		text(pb.FieldUpgradedTo, false),
		boolean(pb.FieldOwnerKicked),
		date(pb.FieldLastEventAt),
	)
	rooms.AddIndex("idx_rooms_room_id", true, "room_id", "")
	if err := createCollection(app, rooms); err != nil {
		return err
	}

	members := core.NewBaseCollection(pb.CollectionRoomMembers)
	members.Fields.Add(
		text(pb.FieldRoom, true),
		text(pb.FieldUserID, true),
		selectOne(pb.FieldMembership, "join", "leave", "invite", "knock", "ban"),
		text(pb.FieldDisplayName, false),
		integer(pb.FieldPowerLevel),
	)
	members.AddIndex("idx_room_members_unique", true, "room,user_id", "")
	members.AddIndex("idx_room_members_user", false, "user_id", "")
	if err := createCollection(app, members); err != nil {
		return err
	}

	inbox := core.NewBaseCollection(pb.CollectionInbox)
	inbox.Fields.Add(
		text(pb.FieldEventID, true),
		text(pb.FieldRoomID, false),
		text(pb.FieldEventType, false),
		text(pb.FieldSender, false),
		integer(pb.FieldOriginServerTS),
		jsonField(pb.FieldRaw),
		selectOne(pb.FieldSource, "sync", "transaction", "replay"),
		selectOne(pb.FieldStatus, "pending", "processing", "done", "skipped", "failed"),
		integer(pb.FieldAttempts),
		text(pb.FieldLastError, false),
		date(pb.FieldProcessedAt),
	)
	inbox.AddIndex("idx_inbox_event_id", true, "event_id", "")
	inbox.AddIndex("idx_inbox_status", false, "status", "")
	if err := createCollection(app, inbox); err != nil {
		return err
	}

	outbox := core.NewBaseCollection(pb.CollectionOutbox)
	outbox.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldTxnID, true),
		text(pb.FieldEventType, false),
		jsonField(pb.FieldContent),
		selectOne(pb.FieldStatus, pb.OutboxPending, pb.OutboxSending, pb.OutboxSent, pb.OutboxFailed, pb.OutboxDead),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		text(pb.FieldLastError, false),
		text(pb.FieldSentEventID, false),
		text(pb.FieldCreatedBy, false),
	)
	outbox.AddIndex("idx_outbox_txn", true, "txn_id", "")
	outbox.AddIndex("idx_outbox_status", false, "status,next_attempt_at", "")
	if err := createCollection(app, outbox); err != nil {
		return err
	}

	crypto := core.NewBaseCollection(pb.CollectionCryptoStatus)
	crypto.Fields.Add(
		text(pb.FieldUserID, false),
		text(pb.FieldDeviceID, false),
		text(pb.FieldFingerprint, false),
		text(pb.FieldIdentityKey, false),
		text(pb.FieldSigningKey, false),
		integer(pb.FieldOTKCount),
		date(pb.FieldLastKeySync),
		boolean(pb.FieldE2EEEnabled),
		text(pb.FieldLastError, false),
	)
	if err := createCollection(app, crypto); err != nil {
		return err
	}
	cryptoRec, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID)
	if err != nil {
		cryptoRec = core.NewRecord(crypto)
		cryptoRec.Id = pb.CryptoStatusRecordID
		if err := app.Save(cryptoRec); err != nil {
			return err
		}
	}

	features := core.NewBaseCollection(pb.CollectionFeatureSettings)
	features.Fields.Add(
		text(pb.FieldFeature, true),
		selectOne(pb.FieldTargetType, "space", "room"),
		text(pb.FieldTargetID, true),
		boolean(pb.FieldEnabled),
		jsonField(pb.FieldConfig),
		text(pb.FieldChangedBy, false),
		date(pb.FieldChangedAt),
	)
	features.AddIndex("idx_feature_settings_unique", true, "feature,target_type,target_id", "")
	if err := createCollection(app, features); err != nil {
		return err
	}

	jobs := core.NewBaseCollection(pb.CollectionMemberJobs)
	jobs.Fields.Add(
		text(pb.FieldJobSpaceID, true),
		text(pb.FieldJobRoomID, true),
		text(pb.FieldJobUserID, true),
		selectOne(pb.FieldStatus, pb.JobPending, pb.JobDone, pb.JobSkipped, pb.JobFailed),
		text(pb.FieldJobMode, false),
		integer(pb.FieldAttempts),
		date(pb.FieldNextAttemptAt),
		text(pb.FieldLastError, false),
	)
	jobs.AddIndex("idx_member_jobs_unique", true, "space_id,room_id,user_id", "")
	jobs.AddIndex("idx_member_jobs_due", false, "status,next_attempt_at", "")
	if err := createCollection(app, jobs); err != nil {
		return err
	}

	follow := core.NewBaseCollection(pb.CollectionBotFollow)
	follow.Fields.Add(
		text(pb.FieldFollowSpaceID, true),
		text(pb.FieldFollowRoomID, true),
		boolean(pb.FieldFollowIsSpace),
		jsonField(pb.FieldFollowVia),
		selectOne(pb.FieldFollowStatus, pb.FollowClaimed, pb.FollowNeedsInvite, pb.FollowLeft),
		boolean(pb.FieldFollowClaimed),
		date(pb.FieldFollowUpdated),
	)
	follow.AddIndex("idx_bot_follow_unique", true, "space_id,room_id", "")
	follow.AddIndex("idx_bot_follow_room", false, "room_id", "")
	return createCollection(app, follow)
}

func downInitial(app core.App) error {
	for _, name := range []string{
		pb.CollectionBotFollow,
		pb.CollectionMemberJobs,
		pb.CollectionFeatureSettings,
		pb.CollectionCryptoStatus,
		pb.CollectionOutbox,
		pb.CollectionInbox,
		pb.CollectionRoomMembers,
		pb.CollectionRooms,
		pb.CollectionUsers,
		pb.CollectionState,
		pb.CollectionSettings,
	} {
		if err := dropCollection(app, name); err != nil {
			return err
		}
	}
	return nil
}
