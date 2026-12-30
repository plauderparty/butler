// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"encoding/json"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/plauderparty/butler/internal/pb"
)

func TestRenameTimersMigrationMovesPendingRecords(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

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
	msg.Set(pb.FieldDeliveryFeature, "timers")
	msg.Set(pb.FieldContent, json.RawMessage(`{"msgtype":"m.text","body":"x"}`))
	if err := app.Save(msg); err != nil {
		t.Fatal(err)
	}

	policies, err := app.FindCollectionByNameOrId(pb.CollectionFeaturePolicies)
	if err != nil {
		t.Fatal(err)
	}
	policy := core.NewRecord(policies)
	policy.Set(pb.FieldFeature, "timers")
	policy.Set(pb.FieldPolicyRoomID, "!room:test")
	policy.Set(pb.FieldPolicyAllowed, false)
	policy.Set(pb.FieldPolicyChat, pb.PolicyChatInherit)
	if err := app.Save(policy); err != nil {
		t.Fatal(err)
	}

	if err := upRenameTimersToReminder(app); err != nil {
		t.Fatal(err)
	}
	assertFeatureRecords(t, app, "reminder", 1)
	assertFeatureRecords(t, app, "timers", 0)
	if err := downRenameTimersToReminder(app); err != nil {
		t.Fatal(err)
	}
	assertFeatureRecords(t, app, "timers", 1)
	assertFeatureRecords(t, app, "reminder", 0)
}

func assertFeatureRecords(t *testing.T, app core.App, feature string, want int) {
	t.Helper()
	checks := []struct {
		collection string
		field      string
	}{
		{pb.CollectionScheduled, pb.FieldFeature},
		{pb.CollectionOutbox, pb.FieldDeliveryFeature},
		{pb.CollectionFeaturePolicies, pb.FieldFeature},
	}
	for _, check := range checks {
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
