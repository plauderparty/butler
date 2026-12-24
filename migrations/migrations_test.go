// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/plauderparty/butler/internal/pb"
)

func TestMigrationsCreateSchemaAndSeeds(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("create test app: %v", err)
	}
	t.Cleanup(app.Cleanup)

	for _, name := range []string{
		pb.CollectionSettings,
		pb.CollectionState,
		pb.CollectionUsers,
		pb.CollectionRooms,
		pb.CollectionRoomMembers,
		pb.CollectionSpaceChildren,
		pb.CollectionEnrollments,
		pb.CollectionEnrollTargets,
		pb.CollectionEnrollJoins,
		pb.CollectionInvites,
		pb.CollectionInbox,
		pb.CollectionCryptoStatus,
		pb.CollectionGroups,
		pb.CollectionGroupMembers,
		pb.CollectionGrants,
		pb.CollectionTools,
		pb.CollectionToolScopes,
		pb.CollectionJobs,
		pb.CollectionOutbox,
		pb.CollectionAudit,
		pb.CollectionNotes,
		pb.CollectionWarnings,
		pb.CollectionDirectoryOverrides,
		pb.CollectionPlugins,
		pb.CollectionPluginScopes,
	} {
		if _, err := app.FindCollectionByNameOrId(name); err != nil {
			t.Errorf("missing collection %s: %v", name, err)
		}
	}

	settings, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID)
	if err != nil {
		t.Fatalf("settings singleton missing: %v", err)
	}
	if settings.GetString(pb.FieldInviteSpaceMode) != "admin" {
		t.Errorf("seeded space mode = %q", settings.GetString(pb.FieldInviteSpaceMode))
	}
	if settings.GetString(pb.FieldInviteRoomMode) != "admin" {
		t.Errorf("seeded room mode = %q", settings.GetString(pb.FieldInviteRoomMode))
	}
	if settings.GetString(pb.FieldInviteDMMode) != "allowlist" {
		t.Errorf("seeded DM mode = %q", settings.GetString(pb.FieldInviteDMMode))
	}

	groups, err := app.FindAllRecords(pb.CollectionGroups)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	if len(groups) != 4 {
		t.Errorf("expected 4 seeded groups, got %d", len(groups))
	}

	grants, err := app.FindAllRecords(pb.CollectionGrants)
	if err != nil {
		t.Fatalf("grants: %v", err)
	}
	if len(grants) == 0 {
		t.Error("expected seeded grants")
	}

	if _, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID); err != nil {
		t.Errorf("crypto status singleton missing: %v", err)
	}
	if _, err := app.FindCollectionByNameOrId("matrix_auth"); err == nil {
		t.Error("legacy matrix_auth collection should be removed")
	}
}

func TestMigrationsAreSuperuserOnly(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("create test app: %v", err)
	}
	t.Cleanup(app.Cleanup)

	for _, name := range []string{pb.CollectionSettings, pb.CollectionGrants, pb.CollectionTools} {
		collection, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if collection.ListRule != nil || collection.ViewRule != nil ||
			collection.CreateRule != nil || collection.UpdateRule != nil || collection.DeleteRule != nil {
			t.Errorf("%s must not expose API rules", name)
		}
	}
}

// TestMigrationsAreIdempotent ensures a database created before a schema
// field was added is upgraded by re-running the migration, instead of failing
// with a duplicate-collection error.
func TestMigrationsAreIdempotent(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("create test app: %v", err)
	}
	t.Cleanup(app.Cleanup)

	for i := 0; i < 2; i++ {
		if err := upCoreCollections(app); err != nil {
			t.Fatalf("upCoreCollections pass %d: %v", i+1, err)
		}
		if err := upPermissionCollections(app); err != nil {
			t.Fatalf("upPermissionCollections pass %d: %v", i+1, err)
		}
		if err := upToolCollections(app); err != nil {
			t.Fatalf("upToolCollections pass %d: %v", i+1, err)
		}
		if err := upInviteSecurity(app); err != nil {
			t.Fatalf("upInviteSecurity pass %d: %v", i+1, err)
		}
		if err := upDirectoryPlugins(app); err != nil {
			t.Fatalf("upDirectoryPlugins pass %d: %v", i+1, err)
		}
		if err := upEnvSeed(app); err != nil {
			t.Fatalf("upEnvSeed pass %d: %v", i+1, err)
		}
		if err := upAppserviceSchema(app); err != nil {
			t.Fatalf("upAppserviceSchema pass %d: %v", i+1, err)
		}
		if err := upSpaceEnrollment(app); err != nil {
			t.Fatalf("upSpaceEnrollment pass %d: %v", i+1, err)
		}
	}

	rooms, err := app.FindCollectionByNameOrId(pb.CollectionRooms)
	if err != nil {
		t.Fatalf("rooms collection: %v", err)
	}
	if rooms.Fields.GetByName(pb.FieldMembership) == nil {
		t.Fatal("membership field was not merged into matrix_rooms")
	}
	if rooms.Fields.GetByName("created") == nil || rooms.Fields.GetByName("updated") == nil {
		t.Fatal("autodate fields are missing")
	}

	invites, err := app.FindCollectionByNameOrId(pb.CollectionInvites)
	if err != nil {
		t.Fatalf("invites collection: %v", err)
	}
	if invites.Fields.GetByName(pb.FieldHandledAt) == nil {
		t.Fatal("handled_at field is missing")
	}
}
