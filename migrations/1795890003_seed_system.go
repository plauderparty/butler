// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upSeedSystem, downSeedSystem, "1795890003_seed_system.go")
}

func upSeedSystem(app core.App) error {
	if err := seedSettings(app); err != nil {
		return err
	}
	if err := seedGroups(app); err != nil {
		return err
	}
	if err := seedGrants(app); err != nil {
		return err
	}
	return seedCryptoStatus(app)
}

func seedSettings(app core.App) error {
	if _, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID); err == nil {
		return nil
	}
	seedCfg := &config.Config{}
	if loaded, err := config.Load(); err == nil {
		seedCfg = loaded
	}
	defaults := pb.DefaultSettings(seedCfg)

	collection, err := app.FindCollectionByNameOrId(pb.CollectionSettings)
	if err != nil {
		return fmt.Errorf("load settings collection: %w", err)
	}
	rec := core.NewRecord(collection)
	rec.Id = pb.SettingsRecordID
	for field, value := range map[string]any{
		pb.FieldCommandPrefixes:     defaults.CommandPrefixes,
		pb.FieldDMPolicy:            defaults.DMPolicy,
		pb.FieldInviteSpaceMode:     defaults.InviteSpaceMode,
		pb.FieldInviteRoomMode:      defaults.InviteRoomMode,
		pb.FieldInviteDMMode:        defaults.InviteDMMode,
		pb.FieldInviteCallMode:      defaults.InviteCallMode,
		pb.FieldAutoJoinAllowlist:   defaults.AutoJoinAllowlist,
		pb.FieldAutoJoinDenylist:    defaults.AutoJoinDenylist,
		pb.FieldAdminRoomID:         defaults.AdminRoomID,
		pb.FieldSpaceAutoJoin:       defaults.SpaceAutoJoin,
		pb.FieldSpaceLeaveChildren:  defaults.SpaceLeaveChildren,
		pb.FieldSpaceMaxDepth:       defaults.SpaceMaxDepth,
		pb.FieldJoinRate:            defaults.JoinRate,
		pb.FieldRetentionInboxDays:  defaults.RetentionInboxDays,
		pb.FieldRetentionAuditDays:  defaults.RetentionAuditDays,
		pb.FieldAdminPowerLevel:     defaults.AdminPowerLevel,
		pb.FieldModeratorPowerLevel: defaults.ModeratorPowerLevel,
		pb.FieldAuditRedactArgs:     defaults.AuditRedactArgs,
	} {
		rec.Set(field, value)
	}
	if err := app.Save(rec); err != nil {
		return fmt.Errorf("seed settings: %w", err)
	}
	return nil
}

func seedGroups(app core.App) error {
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGroups)
	if err != nil {
		return fmt.Errorf("load groups collection: %w", err)
	}
	groups := []struct {
		id       string
		slug     string
		name     string
		desc     string
		priority int
	}{
		{pb.GroupOwnerID, pb.GroupOwner, "Owner", "Full control over the butler. Implicitly includes OWNER_MXIDS.", 1000},
		{pb.GroupAdminID, pb.GroupAdmin, "Administrator", "Room administrators (power level threshold) and explicitly assigned admins.", 800},
		{pb.GroupModeratorID, pb.GroupModerator, "Moderator", "Room moderators (power level threshold) and explicitly assigned moderators.", 600},
		{pb.GroupEveryoneID, pb.GroupEveryone, "Everyone", "Every joined Matrix user. Used for safe, read-only tools.", 0},
	}
	for _, g := range groups {
		if _, err := app.FindRecordById(pb.CollectionGroups, g.id); err == nil {
			continue
		}
		rec := core.NewRecord(collection)
		rec.Id = g.id
		rec.Set(pb.FieldName, g.name)
		rec.Set(pb.FieldSlug, g.slug)
		rec.Set(pb.FieldDescription, g.desc)
		rec.Set(pb.FieldPriority, g.priority)
		rec.Set(pb.FieldIsSystem, true)
		rec.Set(pb.FieldEnabled, true)
		if err := app.Save(rec); err != nil {
			return fmt.Errorf("seed group %s: %w", g.slug, err)
		}
	}
	return nil
}

func seedGrants(app core.App) error {
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGrants)
	if err != nil {
		return fmt.Errorf("load grants collection: %w", err)
	}

	type seed struct {
		group    string
		tools    []string
		actions  []string
		priority int
	}

	seeds := []seed{
		{pb.GroupEveryoneID, []string{"help", "ping", "status", "whoami", "echo"}, []string{"invoke"}, 0},
		{pb.GroupModeratorID, []string{"mod", "note", "warn", "remind", "echo"}, []string{"invoke"}, 100},
		{pb.GroupAdminID, []string{"invite", "join", "leave", "space", "schedule", "profile", "remind", "note", "warn", "mod", "echo"}, []string{"invoke"}, 200},
		{pb.GroupOwnerID, []string{"audit", "config", "reload", "profile", "space", "invite", "schedule"}, []string{"invoke", "configure"}, 300},
	}

	for _, s := range seeds {
		for _, tool := range s.tools {
			if _, err := app.FindFirstRecordByFilter(pb.CollectionGrants,
				"group = {:group} && tool = {:tool} && scope_type = {:scope}",
				map[string]any{"group": s.group, "tool": tool, "scope": pb.ScopeGlobal}); err == nil {
				continue
			}
			rec := core.NewRecord(collection)
			rec.Set(pb.FieldGroup, s.group)
			rec.Set(pb.FieldTool, tool)
			rec.Set(pb.FieldActions, s.actions)
			rec.Set(pb.FieldEffect, pb.EffectAllow)
			rec.Set(pb.FieldScopeType, pb.ScopeGlobal)
			rec.Set(pb.FieldScopeID, "")
			rec.Set(pb.FieldConditions, map[string]any{})
			rec.Set(pb.FieldPriority, s.priority)
			rec.Set(pb.FieldEnabled, true)
			rec.Set(pb.FieldNote, "seeded default")
			if err := app.Save(rec); err != nil {
				return fmt.Errorf("seed grant %s/%s: %w", s.group, tool, err)
			}
		}
	}
	return nil
}

func seedCryptoStatus(app core.App) error {
	if _, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID); err == nil {
		return nil
	}
	collection, err := app.FindCollectionByNameOrId(pb.CollectionCryptoStatus)
	if err != nil {
		return fmt.Errorf("load crypto status collection: %w", err)
	}
	rec := core.NewRecord(collection)
	rec.Id = pb.CryptoStatusRecordID
	rec.Set(pb.FieldE2EEEnabled, false)
	if err := app.Save(rec); err != nil {
		return fmt.Errorf("seed crypto status: %w", err)
	}
	return nil
}

func downSeedSystem(app core.App) error {
	if collection, err := app.FindCollectionByNameOrId(pb.CollectionGrants); err == nil {
		records, _ := app.FindAllRecords(collection)
		for _, rec := range records {
			_ = app.Delete(rec)
		}
	}
	if collection, err := app.FindCollectionByNameOrId(pb.CollectionGroups); err == nil {
		records, _ := app.FindAllRecords(collection)
		for _, rec := range records {
			_ = app.Delete(rec)
		}
	}
	for _, id := range []string{pb.SettingsRecordID, pb.CryptoStatusRecordID} {
		if rec, err := app.FindRecordById(pb.CollectionSettings, id); err == nil {
			_ = app.Delete(rec)
		}
		if rec, err := app.FindRecordById(pb.CollectionCryptoStatus, id); err == nil {
			_ = app.Delete(rec)
		}
	}
	return nil
}
