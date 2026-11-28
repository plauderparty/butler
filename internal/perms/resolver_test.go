// SPDX-License-Identifier: GPL-3.0-or-later

package perms

import (
	"context"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"

	_ "github.com/plauderparty/butler/migrations"
)

const (
	roomID  = "!room:example.org"
	spaceID = "!space:example.org"
	alice   = "@alice:example.org"
	bob     = "@bob:example.org"
)

func newTestApp(t *testing.T) *tests.TestApp {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("create test app: %v", err)
	}
	t.Cleanup(app.Cleanup)
	return app
}

func newResolver(t *testing.T, app *tests.TestApp) *Resolver {
	t.Helper()
	cfg := &config.Config{Bot: config.Bot{OwnerMXIDs: []string{"@owner:example.org"}}}
	return New(app, cfg, zerolog.Nop())
}

func baseRequest(actor string, pl int) Request {
	return Request{
		Actor:       actor,
		RoomID:      roomID,
		RoomType:    "room",
		ActorPL:     pl,
		ActorJoined: true,
	}
}

func helpSpec() ToolSpec {
	return ToolSpec{
		Key:           "help",
		Enabled:       true,
		DMAllowed:     true,
		RoomAllowed:   true,
		ThreadAllowed: true,
		DefaultPolicy: pb.PolicyDeny,
	}
}

func joinSpec() ToolSpec {
	return ToolSpec{
		Key:           "join",
		Enabled:       true,
		DMAllowed:     true,
		RoomAllowed:   true,
		ThreadAllowed: true,
		DefaultPolicy: pb.PolicyDeny,
	}
}

func TestEveryoneCanUseHelp(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	decision := r.Resolve(context.Background(), baseRequest(alice, 0), helpSpec())
	if !decision.Allowed {
		t.Fatalf("help should be allowed: %+v", decision)
	}
	if decision.Rule != pb.GroupEveryone {
		t.Fatalf("expected everyone grant, got %+v", decision)
	}
}

func TestPowerLevelGrantsAdminRole(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	admin := r.Resolve(context.Background(), baseRequest(alice, 100), joinSpec())
	if !admin.Allowed {
		t.Fatalf("power level 100 should allow join: %+v", admin)
	}
	roles := admin.Roles
	if !contains(roles, pb.GroupAdmin) || !contains(roles, pb.GroupModerator) {
		t.Fatalf("roles = %v", roles)
	}

	user := r.Resolve(context.Background(), baseRequest(bob, 0), joinSpec())
	if user.Allowed {
		t.Fatalf("power level 0 must not allow join: %+v", user)
	}
}

func TestOwnerFromEnvironment(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	decision := r.Resolve(context.Background(), baseRequest("@owner:example.org", 0), joinSpec())
	if !decision.Allowed {
		t.Fatalf("env owner should be allowed: %+v", decision)
	}
	if !contains(decision.Roles, pb.GroupOwner) {
		t.Fatalf("roles = %v", decision.Roles)
	}
}

func TestDenyWinsAtSameSpecificity(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	group := addGroup(t, app, "blocked-room")
	addMember(t, app, group.Id, pb.SubjectRoom, roomID)
	addGrant(t, app, group.Id, "help", pb.EffectDeny, pb.ScopeGlobal, "", 0)
	r.Invalidate()

	decision := r.Resolve(context.Background(), baseRequest(alice, 0), helpSpec())
	if decision.Allowed {
		t.Fatalf("global deny should win over global allow: %+v", decision)
	}
}

func TestMoreSpecificAllowBeatsGlobalDeny(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	group := addGroup(t, app, "vip")
	addMember(t, app, group.Id, pb.SubjectUser, alice)
	addGrant(t, app, group.Id, "help", pb.EffectAllow, pb.ScopeUser, alice, 0)

	denyGroup := addGroup(t, app, "no-help")
	addMember(t, app, denyGroup.Id, pb.SubjectEveryone, "")
	addGrant(t, app, denyGroup.Id, "help", pb.EffectDeny, pb.ScopeGlobal, "", 0)
	r.Invalidate()

	decision := r.Resolve(context.Background(), baseRequest(alice, 0), helpSpec())
	if !decision.Allowed {
		t.Fatalf("user-scoped allow should beat global deny: %+v", decision)
	}

	other := r.Resolve(context.Background(), baseRequest(bob, 0), helpSpec())
	if other.Allowed {
		t.Fatalf("bob should be denied: %+v", other)
	}
}

func TestRequiredGroupsGate(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	spec := joinSpec()
	spec.RequiredGroups = []string{pb.GroupAdmin}

	admin := r.Resolve(context.Background(), baseRequest(alice, 100), spec)
	if !admin.Allowed {
		t.Fatalf("implicit admin should satisfy required_groups: %+v", admin)
	}

	user := r.Resolve(context.Background(), baseRequest(bob, 0), spec)
	if user.Allowed {
		t.Fatalf("non-admin must not satisfy required_groups: %+v", user)
	}
}

func TestExpiredMembershipIgnored(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	group := addGroup(t, app, "temporary")
	addMemberWithExpiry(t, app, group.Id, pb.SubjectUser, alice, time.Now().Add(-time.Hour))
	addGrant(t, app, group.Id, "join", pb.EffectAllow, pb.ScopeGlobal, "", 0)
	r.Invalidate()

	decision := r.Resolve(context.Background(), baseRequest(alice, 0), joinSpec())
	if decision.Allowed {
		t.Fatalf("expired membership must not grant access: %+v", decision)
	}
}

func TestSpaceScopeMatchesRequest(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	group := addGroup(t, app, "space-team")
	addMember(t, app, group.Id, pb.SubjectSpace, spaceID)
	addGrant(t, app, group.Id, "join", pb.EffectAllow, pb.ScopeSpace, spaceID, 0)
	r.Invalidate()

	req := baseRequest(alice, 0)
	req.Spaces = []string{spaceID}
	if decision := r.Resolve(context.Background(), req, joinSpec()); !decision.Allowed {
		t.Fatalf("space-scoped grant should apply: %+v", decision)
	}

	req.Spaces = nil
	if decision := r.Resolve(context.Background(), req, joinSpec()); decision.Allowed {
		t.Fatalf("space grant must not apply outside the space: %+v", decision)
	}
}

func TestDisabledToolAndContextGate(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	spec := helpSpec()
	spec.Enabled = false
	if decision := r.Resolve(context.Background(), baseRequest(alice, 100), spec); decision.Allowed {
		t.Fatal("disabled tool must be denied")
	}

	dmSpec := helpSpec()
	dmSpec.DMAllowed = false
	req := baseRequest(alice, 100)
	req.IsDM = true
	if decision := r.Resolve(context.Background(), req, dmSpec); decision.Allowed {
		t.Fatal("DM context must be denied when dm_allowed is false")
	}
}

// -- fixtures ---------------------------------------------------------------

func addGroup(t *testing.T, app *tests.TestApp, slug string) *core.Record {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGroups)
	if err != nil {
		t.Fatalf("groups collection: %v", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldName, slug)
	rec.Set(pb.FieldSlug, slug)
	rec.Set(pb.FieldEnabled, true)
	if err := app.Save(rec); err != nil {
		t.Fatalf("save group: %v", err)
	}
	return rec
}

func addMember(t *testing.T, app *tests.TestApp, groupID, subjectType, subjectID string) {
	t.Helper()
	addMemberWithExpiry(t, app, groupID, subjectType, subjectID, time.Time{})
}

func addMemberWithExpiry(t *testing.T, app *tests.TestApp, groupID, subjectType, subjectID string, expires time.Time) {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGroupMembers)
	if err != nil {
		t.Fatalf("members collection: %v", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldGroup, groupID)
	rec.Set(pb.FieldSubjectType, subjectType)
	rec.Set(pb.FieldSubjectID, subjectID)
	if !expires.IsZero() {
		rec.Set(pb.FieldExpiresAt, expires.UTC())
	}
	if err := app.Save(rec); err != nil {
		t.Fatalf("save member: %v", err)
	}
}

func addGrant(t *testing.T, app *tests.TestApp, groupID, tool, effect, scope, scopeID string, priority int) {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGrants)
	if err != nil {
		t.Fatalf("grants collection: %v", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldGroup, groupID)
	rec.Set(pb.FieldTool, tool)
	rec.Set(pb.FieldActions, []string{ActionInvoke})
	rec.Set(pb.FieldEffect, effect)
	rec.Set(pb.FieldScopeType, scope)
	rec.Set(pb.FieldScopeID, scopeID)
	rec.Set(pb.FieldPriority, priority)
	rec.Set(pb.FieldEnabled, true)
	if err := app.Save(rec); err != nil {
		t.Fatalf("save grant: %v", err)
	}
}

func TestWildcardDenyBeatsExactGlobalAllow(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	blocked := addGroup(t, app, "blocked-user")
	addMember(t, app, blocked.Id, pb.SubjectUser, alice)
	addGrant(t, app, blocked.Id, "*", pb.EffectDeny, pb.ScopeUser, alice, 0)
	r.Invalidate()

	decision := r.Resolve(context.Background(), baseRequest(alice, 0), helpSpec())
	if decision.Allowed {
		t.Fatalf("user-scoped wildcard deny must beat the seeded global allow: %+v", decision)
	}

	if other := r.Resolve(context.Background(), baseRequest(bob, 0), helpSpec()); !other.Allowed {
		t.Fatalf("bob should still be allowed: %+v", other)
	}
}

func TestGrantConditions(t *testing.T) {
	app := newTestApp(t)
	r := newResolver(t, app)

	group := addGroup(t, app, "dm-only")
	addMember(t, app, group.Id, pb.SubjectEveryone, "")
	addGrantWithConditions(t, app, group.Id, "join", pb.EffectAllow, map[string]any{"require_dm": true})
	r.Invalidate()

	room := baseRequest(alice, 0)
	if decision := r.Resolve(context.Background(), room, joinSpec()); decision.Allowed {
		t.Fatalf("DM-only grant must not apply in a room: %+v", decision)
	}

	dm := baseRequest(alice, 0)
	dm.IsDM = true
	dm.RoomType = pb.RoomTypeDM
	if decision := r.Resolve(context.Background(), dm, joinSpec()); !decision.Allowed {
		t.Fatalf("DM-only grant should apply in a DM: %+v", decision)
	}
}

func addGrantWithConditions(t *testing.T, app *tests.TestApp, groupID, tool, effect string, conditions map[string]any) {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId(pb.CollectionGrants)
	if err != nil {
		t.Fatalf("grants collection: %v", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldGroup, groupID)
	rec.Set(pb.FieldTool, tool)
	rec.Set(pb.FieldActions, []string{ActionInvoke})
	rec.Set(pb.FieldEffect, effect)
	rec.Set(pb.FieldScopeType, pb.ScopeGlobal)
	rec.Set(pb.FieldConditions, conditions)
	rec.Set(pb.FieldEnabled, true)
	if err := app.Save(rec); err != nil {
		t.Fatalf("save grant: %v", err)
	}
}
