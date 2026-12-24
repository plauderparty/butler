// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upCoreCollections, downCoreCollections, "1795890000_core_collections.go")
}

func upCoreCollections(app core.App) error {
	settings := core.NewBaseCollection(pb.CollectionSettings)
	settings.Fields.Add(
		jsonField(pb.FieldCommandPrefixes),
		selectOne(pb.FieldDMPolicy, "allow", "deny"),
		selectOne(pb.FieldInviteSpaceMode, "auto_accept", "allowlist", "admin", "manual", "deny"),
		selectOne(pb.FieldInviteRoomMode, "auto_accept", "allowlist", "admin", "manual", "deny"),
		selectOne(pb.FieldInviteDMMode, "auto_accept", "allowlist", "admin", "manual", "deny"),
		selectOne(pb.FieldInviteCallMode, "auto_accept", "allowlist", "admin", "manual", "deny"),
		jsonField(pb.FieldAutoJoinAllowlist),
		jsonField(pb.FieldAutoJoinDenylist),
		text(pb.FieldAdminRoomID, false),
		boolean(pb.FieldSpaceAutoJoin),
		boolean(pb.FieldSpaceLeaveChildren),
		integer(pb.FieldSpaceMaxDepth),
		number(pb.FieldJoinRate),
		integer(pb.FieldRetentionInboxDays),
		integer(pb.FieldRetentionAuditDays),
		integer(pb.FieldAdminPowerLevel),
		integer(pb.FieldModeratorPowerLevel),
		boolean(pb.FieldAuditRedactArgs),
	)
	if err := createCollection(app, settings); err != nil {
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
		date(pb.FieldFirstSeen),
		date(pb.FieldLastSeen),
		boolean(pb.FieldNotifyDM),
		boolean(pb.FieldIgnored),
		boolean(pb.FieldBanned),
		longText(pb.FieldNote),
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
		selectOne(pb.FieldJoinSource, "invite", "space", "allowlist", "manual", "rejoin", "direct", "other"),
		text(pb.FieldBlockedReason, false),
		text(pb.FieldTombstoneOf, false),
		text(pb.FieldUpgradedTo, false),
		boolean(pb.FieldAutoRejoin),
		date(pb.FieldLastEventAt),
		integer(pb.FieldMemberCount),
		text(pb.FieldParentSpace, false),
	)
	rooms.AddIndex("idx_rooms_room_id", true, "room_id", "")
	rooms.AddIndex("idx_rooms_parent_space", false, "parent_space", "")
	if err := createCollection(app, rooms); err != nil {
		return err
	}

	roomRel := text(pb.FieldRoomID, true)
	members := core.NewBaseCollection(pb.CollectionRoomMembers)
	members.Fields.Add(
		roomRel,
		text(pb.FieldUserID, true),
		selectOne(pb.FieldMembership, "join", "leave", "invite", "knock", "ban"),
		integer(pb.FieldPowerLevel),
		text(pb.FieldDisplayName, false),
	)
	members.AddIndex("idx_room_members_unique", true, "room_id,user_id", "")
	members.AddIndex("idx_room_members_user", false, "user_id", "")
	if err := createCollection(app, members); err != nil {
		return err
	}

	children := core.NewBaseCollection(pb.CollectionSpaceChildren)
	children.Fields.Add(
		text(pb.FieldSpaceID, true),
		text(pb.FieldChildID, true),
		selectOne(pb.FieldChildType, pb.RoomTypeRoom, pb.RoomTypeSpace),
		jsonField(pb.FieldVia),
		boolean(pb.FieldSuggested),
		text(pb.FieldOrderKey, false),
		selectOne(pb.FieldJoinStatus,
			pb.JoinStatusPending, pb.JoinStatusJoining, pb.JoinStatusJoined,
			pb.JoinStatusNeedsInvite, pb.JoinStatusKnocked, pb.JoinStatusForbidden,
			pb.JoinStatusFailed, pb.JoinStatusLeft),
		text(pb.FieldLastError, false),
		integer(pb.FieldAttempts),
	)
	children.AddIndex("idx_space_children_unique", true, "space_id,child_id", "")
	children.AddIndex("idx_space_children_status", false, "join_status", "")
	if err := createCollection(app, children); err != nil {
		return err
	}

	invites := core.NewBaseCollection(pb.CollectionInvites)
	invites.Fields.Add(
		text(pb.FieldRoomID, true),
		text(pb.FieldName, false),
		selectOne(pb.FieldRoomType, pb.RoomTypeRoom, pb.RoomTypeSpace, pb.RoomTypeDM, pb.RoomTypeCall),
		text(pb.FieldInviter, false),
		text(pb.FieldJoinRule, false),
		boolean(pb.FieldIsDirect),
		jsonField(pb.FieldStripped),
		selectOne(pb.FieldStatus,
			pb.InviteStatusPending, pb.InviteStatusAccepted, pb.InviteStatusDenied,
			pb.InviteStatusBlocked, pb.InviteStatusFailed),
		text(pb.FieldDecidedBy, false),
		date(pb.FieldDecidedAt),
		date(pb.FieldHandledAt),
		text(pb.FieldError, false),
		integer(pb.FieldAttempts),
	)
	invites.AddIndex("idx_invites_room_id", true, "room_id", "")
	invites.AddIndex("idx_invites_status", false, "status", "")
	if err := createCollection(app, invites); err != nil {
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

	return nil
}

func downCoreCollections(app core.App) error {
	for _, name := range []string{
		pb.CollectionCryptoStatus,
		pb.CollectionInbox,
		pb.CollectionInvites,
		pb.CollectionSpaceChildren,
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
