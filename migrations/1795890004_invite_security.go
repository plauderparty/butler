// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upInviteSecurity, downInviteSecurity, "1795890004_invite_security.go")
}

func upInviteSecurity(app core.App) error {
	settingsFields := []core.Field{
		boolean(pb.FieldRequireAdminInvites),
		boolean(pb.FieldAllowRemoteInvites),
		integer(pb.FieldMaxPendingInvites),
		integer(pb.FieldCommandUserPerMinute),
		integer(pb.FieldCommandRoomPerMinute),
		boolean(pb.FieldDirectoryEnabled),
		boolean(pb.FieldDirectoryIncludeRemote),
		boolean(pb.FieldDirectoryRequireJoined),
		boolean(pb.FieldDirectoryShowMemberNames),
		integer(pb.FieldDirectoryRefreshSeconds),
		integer(pb.FieldDirectoryStaleSeconds),
		integer(pb.FieldDirectoryMaxEntries),
	}
	for _, field := range settingsFields {
		if err := addField(app, pb.CollectionSettings, field); err != nil {
			return err
		}
	}

	inviteFields := []core.Field{
		integer(pb.FieldInviterPL),
		boolean(pb.FieldInviterIsAdmin),
		text(pb.FieldInviterAuthority, false),
		boolean(pb.FieldRoomPLKnown),
		text(pb.FieldInvitePlugin, false),
	}
	for _, field := range inviteFields {
		if err := addField(app, pb.CollectionInvites, field); err != nil {
			return err
		}
	}

	// Existing installations predate these security defaults. The value of
	// max_pending_invites is a one-time sentinel: it is zero only before this
	// migration has ever run.
	if rec, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID); err == nil {
		if rec.GetInt(pb.FieldMaxPendingInvites) == 0 {
			rec.Set(pb.FieldRequireAdminInvites, true)
			rec.Set(pb.FieldAllowRemoteInvites, false)
			rec.Set(pb.FieldMaxPendingInvites, 25)
			rec.Set(pb.FieldCommandUserPerMinute, 30)
			rec.Set(pb.FieldCommandRoomPerMinute, 60)
			rec.Set(pb.FieldDirectoryEnabled, true)
			rec.Set(pb.FieldDirectoryIncludeRemote, false)
			rec.Set(pb.FieldDirectoryRequireJoined, false)
			rec.Set(pb.FieldDirectoryShowMemberNames, false)
			rec.Set(pb.FieldDirectoryRefreshSeconds, 120)
			rec.Set(pb.FieldDirectoryStaleSeconds, 600)
			rec.Set(pb.FieldDirectoryMaxEntries, 500)
			if err := app.Save(rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func downInviteSecurity(app core.App) error {
	for _, field := range []string{
		pb.FieldRequireAdminInvites,
		pb.FieldAllowRemoteInvites,
		pb.FieldMaxPendingInvites,
		pb.FieldCommandUserPerMinute,
		pb.FieldCommandRoomPerMinute,
		pb.FieldDirectoryEnabled,
		pb.FieldDirectoryIncludeRemote,
		pb.FieldDirectoryRequireJoined,
		pb.FieldDirectoryShowMemberNames,
		pb.FieldDirectoryRefreshSeconds,
		pb.FieldDirectoryStaleSeconds,
		pb.FieldDirectoryMaxEntries,
	} {
		if err := removeField(app, pb.CollectionSettings, field); err != nil {
			return err
		}
	}
	for _, field := range []string{
		pb.FieldInviterPL,
		pb.FieldInviterIsAdmin,
		pb.FieldInviterAuthority,
		pb.FieldRoomPLKnown,
		pb.FieldInvitePlugin,
	} {
		if err := removeField(app, pb.CollectionInvites, field); err != nil {
			return err
		}
	}
	return nil
}
