// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/plauderparty/butler/internal/pb"
)

func TestSchemaSyncRepairsOlderSchemaAndPreservesRows(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	if err := dropCollection(app, pb.CollectionScheduled); err != nil {
		t.Fatal(err)
	}
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{pb.FieldDeliveryRecipient, pb.FieldDeliveryFeature, pb.FieldMessageOperation, pb.FieldLastError} {
		outbox.Fields.RemoveByName(name)
	}
	if err := app.Save(outbox); err != nil {
		t.Fatal(err)
	}
	settings, err := app.FindCollectionByNameOrId(pb.CollectionSettings)
	if err != nil {
		t.Fatal(err)
	}
	settings.Fields.Add(integer("retention_inbox_days"))
	settings.Fields.GetByName(pb.FieldRetentionHours).(*core.NumberField).Name = "retention_hours_placeholder"
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(settings)
	rec.Id = pb.SettingsRecordID
	rec.Set("retention_inbox_days", 2)
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}

	seedTimersFeatureRows(t, app)
	msg := core.NewRecord(outbox)
	msg.Set(pb.FieldRoomID, "!room:test")
	msg.Set(pb.FieldTxnID, "legacy-outbox-row")
	msg.Set(pb.FieldEventType, "m.room.message")
	msg.Set(pb.FieldStatus, pb.OutboxPending)
	msg.Set(pb.FieldContent, json.RawMessage(`{"msgtype":"m.text","body":"legacy"}`))
	if err := app.Save(msg); err != nil {
		t.Fatal(err)
	}

	if err := upSchemaSync(app); err != nil {
		t.Fatal(err)
	}
	scheduled, err := app.FindCollectionByNameOrId(pb.CollectionScheduled)
	if err != nil {
		t.Fatalf("scheduled collection was not repaired: %v", err)
	}
	indexes := strings.Join(scheduled.Indexes, "\n")
	for _, index := range []string{"idx_framework_scheduled_unique", "idx_framework_scheduled_due"} {
		if !strings.Contains(indexes, index) {
			t.Errorf("scheduled collection is missing index %s", index)
		}
	}
	outbox, err = app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{pb.FieldDeliveryRecipient, pb.FieldDeliveryFeature, pb.FieldMessageOperation, pb.FieldLastError} {
		if outbox.Fields.GetByName(name) == nil {
			t.Errorf("outbox collection is missing field %s", name)
		}
	}
	if _, err := app.FindRecordById(pb.CollectionOutbox, msg.Id); err != nil {
		t.Fatalf("repairing outbox schema lost existing rows: %v", err)
	}
	settings, err = app.FindCollectionByNameOrId(pb.CollectionSettings)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Fields.GetByName("retention_inbox_days") != nil {
		t.Fatal("legacy retention field was not removed")
	}
	settingsRec, err := app.FindRecordById(pb.CollectionSettings, pb.SettingsRecordID)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingsRec.GetInt(pb.FieldRetentionHours); got != 48 {
		t.Fatalf("retention hours = %d, want 48", got)
	}
	assertTimersFeatureRows(t, app, "reminder", 1)
	assertTimersFeatureRows(t, app, "timers", 0)
	if err := upSchemaSync(app); err != nil {
		t.Fatalf("schema sync must be idempotent: %v", err)
	}
	assertTimersFeatureRows(t, app, "reminder", 1)
	assertTimersFeatureRows(t, app, "timers", 0)
}

func seedTimersRecords(t *testing.T, app core.App) {
	t.Helper()
	scheduled, err := app.FindCollectionByNameOrId(pb.CollectionScheduled)
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(scheduled)
	rec.Set(pb.FieldFeature, "timers")
	rec.Set(pb.FieldScheduledKey, "@alice:test")
	rec.Set(pb.FieldRoomID, "!room:test")
	rec.Set(pb.FieldUserID, "@alice:test")
	rec.Set(pb.FieldDueAt, time.Now().UTC().Add(time.Minute))
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	msg := core.NewRecord(outbox)
	msg.Set(pb.FieldRoomID, "!room:test")
	msg.Set(pb.FieldTxnID, "rename-migration-test")
	msg.Set(pb.FieldEventType, "m.room.message")
	msg.Set(pb.FieldStatus, pb.OutboxPending)
	msg.Set(pb.FieldContent, json.RawMessage(`{"msgtype":"m.text","body":"x"}`))
	if err := app.Save(msg); err != nil {
		t.Fatal(err)
	}
	seedTimersFeatureRows(t, app)
}

func seedTimersFeatureRows(t *testing.T, app core.App) {
	t.Helper()
	seedFeatureRecord(t, app, pb.CollectionFeatureSettings, map[string]any{
		pb.FieldFeature: "timers", pb.FieldTargetType: pb.RoomTypeRoom, pb.FieldTargetID: "!room:test", pb.FieldEnabled: true,
	})
	seedFeatureRecord(t, app, pb.CollectionFeaturePolicies, map[string]any{
		pb.FieldFeature: "timers", pb.FieldPolicyRoomID: "!room:test", pb.FieldPolicyAllowed: false, pb.FieldPolicyChat: pb.PolicyChatInherit,
	})
	seedFeatureRecord(t, app, pb.CollectionFeatureState, map[string]any{
		pb.FieldFeature: "timers", pb.FieldStateNamespace: "test", pb.FieldStateKey: "key",
	})
	seedFeatureRecord(t, app, pb.CollectionFrameworkJobs, map[string]any{
		pb.FieldJobFeature: "timers", pb.FieldJobQueue: "test", pb.FieldJobKey: "key", pb.FieldStatus: pb.JobPending,
	})
}

func assertTimersFeatureRows(t *testing.T, app core.App, feature string, want int) {
	t.Helper()
	for _, collection := range []string{
		pb.CollectionFeatureSettings, pb.CollectionFeaturePolicies,
		pb.CollectionFeatureState, pb.CollectionFrameworkJobs,
	} {
		records, err := app.FindRecordsByFilter(collection, pb.FieldFeature+" = {:feature}", "", 0, 0,
			map[string]any{"feature": feature})
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != want {
			t.Fatalf("%s rows for %q = %d, want %d", collection, feature, len(records), want)
		}
	}
}

func seedFeatureRecord(t *testing.T, app core.App, collection string, values map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(c)
	for field, value := range values {
		rec.Set(field, value)
	}
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func assertFeatureRecords(t *testing.T, app core.App, feature string, want int) {
	t.Helper()
	for _, check := range []struct {
		collection string
		field      string
	}{
		{pb.CollectionScheduled, pb.FieldFeature},
		{pb.CollectionOutbox, pb.FieldDeliveryFeature},
		{pb.CollectionFeatureSettings, pb.FieldFeature},
		{pb.CollectionFeaturePolicies, pb.FieldFeature},
		{pb.CollectionFeatureState, pb.FieldFeature},
		{pb.CollectionFrameworkJobs, pb.FieldFeature},
	} {
		records, err := app.FindRecordsByFilter(check.collection, check.field+" = {:feature}", "", 0, 0,
			map[string]any{"feature": feature})
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != want {
			t.Fatalf("%s rows for %q = %d, want %d", check.collection, feature, len(records), want)
		}
	}
}
