// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upEnvSeed, downEnvSeed, "1795890006_env_seed.go")
}

// upEnvSeed adds the final invite-claim field and applies environment defaults
// to the policy fields introduced by earlier migrations exactly once. The
// sentinel keeps dashboard changes safe on later restarts/upgrades.
func upEnvSeed(app core.App) error {
	if err := addField(app, pb.CollectionInvites, text(pb.FieldInvitePlugin, false)); err != nil {
		return err
	}

	var seeded string
	if exists, _ := pb.GetState(app, "settings_env_seeded_v1", &seeded); exists {
		return nil
	}
	rec, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID)
	if err != nil {
		return nil
	}
	seedCfg := &config.Config{}
	if loaded, err := config.Load(); err == nil {
		seedCfg = loaded
	}
	defaults := pb.DefaultSettings(seedCfg)
	rec.Set(pb.FieldRequireAdminInvites, defaults.RequireAdminInvites)
	rec.Set(pb.FieldAllowRemoteInvites, defaults.AllowRemoteInvites)
	rec.Set(pb.FieldMaxPendingInvites, defaults.MaxPendingInvites)
	rec.Set(pb.FieldCommandUserPerMinute, defaults.CommandUserPerMinute)
	rec.Set(pb.FieldCommandRoomPerMinute, defaults.CommandRoomPerMinute)
	rec.Set(pb.FieldDirectoryEnabled, defaults.DirectoryEnabled)
	rec.Set(pb.FieldDirectoryIncludeRemote, defaults.DirectoryIncludeRemote)
	rec.Set(pb.FieldDirectoryRequireJoined, defaults.DirectoryRequireJoined)
	rec.Set(pb.FieldDirectoryShowMemberNames, defaults.DirectoryShowMemberNames)
	rec.Set(pb.FieldDirectoryRefreshSeconds, defaults.DirectoryRefreshSeconds)
	rec.Set(pb.FieldDirectoryStaleSeconds, defaults.DirectoryStaleSeconds)
	rec.Set(pb.FieldDirectoryMaxEntries, defaults.DirectoryMaxEntries)
	if err := app.Save(rec); err != nil {
		return err
	}
	return pb.SetState(app, "settings_env_seeded_v1", "1")
}

func downEnvSeed(app core.App) error {
	if err := removeField(app, pb.CollectionInvites, pb.FieldInvitePlugin); err != nil {
		return err
	}
	if rec, err := app.FindFirstRecordByFilter(pb.CollectionState,
		"key = {:key}", map[string]any{"key": "settings_env_seeded_v1"}); err == nil {
		_ = app.Delete(rec)
	}
	return nil
}
