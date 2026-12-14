// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upDirectoryPlugins, downDirectoryPlugins, "1795890005_directory_plugins.go")
}

func upDirectoryPlugins(app core.App) error {
	overrides := core.NewBaseCollection(pb.CollectionDirectoryOverrides)
	overrides.Fields.Add(
		selectOne(pb.FieldSubjectType, pb.RoomTypeSpace, pb.RoomTypeRoom),
		text(pb.FieldSubjectID, true),
		boolean(pb.FieldHidden),
		boolean(pb.FieldShowMembers),
		text(pb.FieldUpdatedBy, false),
		longText(pb.FieldNote),
	)
	overrides.AddIndex("idx_directory_overrides_subject", true, "subject_id", "")
	if err := createCollection(app, overrides); err != nil {
		return err
	}

	plugins := core.NewBaseCollection(pb.CollectionPlugins)
	plugins.Fields.Add(
		text(pb.FieldPluginKey, true),
		text(pb.FieldName, true),
		text(pb.FieldVersion, false),
		longText(pb.FieldDescription),
		boolean(pb.FieldEnabled),
		boolean(pb.FieldBuiltin),
		jsonField(pb.FieldPluginConfig),
	)
	plugins.AddIndex("idx_plugins_key", true, "key", "")
	if err := createCollection(app, plugins); err != nil {
		return err
	}

	pluginRel, err := relation(app, pb.FieldPlugin, pb.CollectionPlugins, 1, true)
	if err != nil {
		return err
	}
	scopes := core.NewBaseCollection(pb.CollectionPluginScopes)
	scopes.Fields.Add(
		pluginRel,
		selectOne(pb.FieldScopeType, pb.ScopeGlobal, pb.ScopeSpace, pb.ScopeRoom, pb.ScopeUser, "dm"),
		text(pb.FieldScopeID, false),
		boolean(pb.FieldEnabled),
		jsonField(pb.FieldConfig),
		longText(pb.FieldNote),
	)
	scopes.AddIndex("idx_plugin_scopes_unique", true, "plugin,scope_type,scope_id", "")
	if err := createCollection(app, scopes); err != nil {
		return err
	}

	if err := addField(app, pb.CollectionTools, text(pb.FieldPlugin, false)); err != nil {
		return err
	}
	if scopesCol, err := app.FindCollectionByNameOrId(pb.CollectionToolScopes); err == nil {
		indexExists := false
		for _, idx := range scopesCol.Indexes {
			if strings.Contains(idx, "idx_tool_scopes_tool") {
				indexExists = true
				break
			}
		}
		if !indexExists {
			scopesCol.Indexes = append(scopesCol.Indexes, "CREATE INDEX idx_tool_scopes_tool ON tool_scopes (tool)")
			if err := app.Save(scopesCol); err != nil {
				return err
			}
		}
	}

	return seedDirectoryGrant(app)
}

func seedDirectoryGrant(app core.App) error {
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGrants)
	if err != nil {
		return err
	}
	for _, group := range []string{pb.GroupAdminID, pb.GroupOwnerID} {
		if _, err := app.FindFirstRecordByFilter(pb.CollectionGrants,
			"group = {:group} && tool = {:tool} && scope_type = {:scope}",
			map[string]any{"group": group, "tool": "directory", "scope": pb.ScopeGlobal}); err == nil {
			continue
		}
		rec := core.NewRecord(collection)
		rec.Set(pb.FieldGroup, group)
		rec.Set(pb.FieldTool, "directory")
		rec.Set(pb.FieldActions, []string{"invoke"})
		rec.Set(pb.FieldEffect, pb.EffectAllow)
		rec.Set(pb.FieldScopeType, pb.ScopeGlobal)
		rec.Set(pb.FieldScopeID, "")
		rec.Set(pb.FieldConditions, map[string]any{})
		rec.Set(pb.FieldPriority, 250)
		rec.Set(pb.FieldEnabled, true)
		rec.Set(pb.FieldNote, "public directory management")
		if err := app.Save(rec); err != nil {
			return err
		}
	}
	return nil
}

func downDirectoryPlugins(app core.App) error {
	if err := removeField(app, pb.CollectionTools, pb.FieldPlugin); err != nil {
		return err
	}
	for _, name := range []string{
		pb.CollectionPluginScopes,
		pb.CollectionPlugins,
		pb.CollectionDirectoryOverrides,
	} {
		if err := dropCollection(app, name); err != nil {
			return err
		}
	}
	return nil
}
