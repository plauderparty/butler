// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upPermissionCollections, downPermissionCollections, "1764300001_permission_collections.go")
}

func upPermissionCollections(app core.App) error {
	groups := core.NewBaseCollection(pb.CollectionGroups)
	groups.Fields.Add(
		text(pb.FieldName, true),
		text(pb.FieldSlug, true),
		longText(pb.FieldDescription),
		integer(pb.FieldPriority),
		boolean(pb.FieldIsSystem),
		boolean(pb.FieldEnabled),
	)
	groups.AddIndex("idx_groups_slug", true, "slug", "")
	if err := createCollection(app, groups); err != nil {
		return err
	}

	groupRel, err := relation(app, pb.FieldGroup, pb.CollectionGroups, 1, true)
	if err != nil {
		return err
	}
	members := core.NewBaseCollection(pb.CollectionGroupMembers)
	members.Fields.Add(
		groupRel,
		selectOne(pb.FieldSubjectType, pb.SubjectUser, pb.SubjectRoom, pb.SubjectSpace, pb.SubjectEveryone),
		text(pb.FieldSubjectID, false),
		date(pb.FieldExpiresAt),
		longText(pb.FieldNote),
	)
	members.AddIndex("idx_group_members_unique", true, "group,subject_type,subject_id", "")
	members.AddIndex("idx_group_members_subject", false, "subject_type,subject_id", "")
	if err := createCollection(app, members); err != nil {
		return err
	}

	grantGroupRel, err := relation(app, pb.FieldGroup, pb.CollectionGroups, 1, true)
	if err != nil {
		return err
	}
	grants := core.NewBaseCollection(pb.CollectionGrants)
	grants.Fields.Add(
		grantGroupRel,
		text(pb.FieldTool, true),
		jsonField(pb.FieldActions),
		selectOne(pb.FieldEffect, pb.EffectAllow, pb.EffectDeny),
		selectOne(pb.FieldScopeType, pb.ScopeGlobal, pb.ScopeSpace, pb.ScopeRoom, pb.ScopeUser),
		text(pb.FieldScopeID, false),
		jsonField(pb.FieldConditions),
		integer(pb.FieldPriority),
		boolean(pb.FieldEnabled),
		longText(pb.FieldNote),
	)
	grants.AddIndex("idx_grants_tool", false, "tool", "")
	grants.AddIndex("idx_grants_group", false, "group", "")
	if err := createCollection(app, grants); err != nil {
		return err
	}

	return nil
}

func downPermissionCollections(app core.App) error {
	for _, name := range []string{
		pb.CollectionGrants,
		pb.CollectionGroupMembers,
		pb.CollectionGroups,
	} {
		if err := dropCollection(app, name); err != nil {
			return err
		}
	}
	return nil
}
