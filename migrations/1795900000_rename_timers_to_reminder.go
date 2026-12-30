// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upRenameTimersToReminder, downRenameTimersToReminder, "1795900000_rename_timers_to_reminder.go")
}

// Feature-scoped records keep the feature key as plain text. Renaming the
// feature must follow pending notifications, active outbox deliveries and
// configured channel policies instead of stranding or skipping them.
var featureKeyColumns = []struct {
	collection string
	field      string
}{
	{pb.CollectionScheduled, pb.FieldFeature},
	{pb.CollectionFeatureSettings, pb.FieldFeature},
	{pb.CollectionFeaturePolicies, pb.FieldFeature},
	{pb.CollectionFeatureState, pb.FieldFeature},
	{pb.CollectionFrameworkJobs, pb.FieldFeature},
	{pb.CollectionOutbox, pb.FieldDeliveryFeature},
}

func scheduledCollection() *core.Collection {
	scheduled := core.NewBaseCollection(pb.CollectionScheduled)
	scheduled.Fields.Add(
		text(pb.FieldFeature, true),
		text(pb.FieldScheduledKey, true),
		text(pb.FieldRoomID, true),
		text(pb.FieldUserID, true),
		date(pb.FieldDueAt),
		text(pb.FieldLead, false),
		text(pb.FieldText, false),
	)
	scheduled.AddIndex("idx_framework_scheduled_unique", true, "feature,dedupe_key", "")
	scheduled.AddIndex("idx_framework_scheduled_due", false, "due_at", "")
	return scheduled
}

func outboxDeliveryFields() []core.Field {
	return []core.Field{
		text(pb.FieldDeliveryRecipient, false),
		text(pb.FieldDeliveryFeature, false),
	}
}

// ensureScheduledSchema repairs databases that applied an older baseline
// before scheduled reminders and delivery metadata were added. Both schema
// additions are idempotent so upgraded and fresh databases converge.
func ensureScheduledSchema(app core.App) error {
	if err := createCollection(app, scheduledCollection()); err != nil {
		return fmt.Errorf("ensure %s collection: %w", pb.CollectionScheduled, err)
	}
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return fmt.Errorf("find %s collection: %w", pb.CollectionOutbox, err)
	}
	changed := false
	for _, field := range outboxDeliveryFields() {
		if outbox.Fields.GetByName(field.GetName()) == nil {
			outbox.Fields.Add(field)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := app.Save(outbox); err != nil {
		return fmt.Errorf("ensure %s delivery fields: %w", pb.CollectionOutbox, err)
	}
	return nil
}

func removeScheduledSchema(app core.App) error {
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err == nil {
		changed := false
		for _, field := range outboxDeliveryFields() {
			if outbox.Fields.GetByName(field.GetName()) != nil {
				outbox.Fields.RemoveByName(field.GetName())
				changed = true
			}
		}
		if changed {
			if err := app.Save(outbox); err != nil {
				return fmt.Errorf("remove %s delivery fields: %w", pb.CollectionOutbox, err)
			}
		}
	}
	return dropCollection(app, pb.CollectionScheduled)
}

func upRenameTimersToReminder(app core.App) error {
	if err := ensureScheduledSchema(app); err != nil {
		return err
	}
	return renameFeatureKey(app, "timers", "reminder")
}

func downRenameTimersToReminder(app core.App) error {
	if err := renameFeatureKey(app, "reminder", "timers"); err != nil {
		return err
	}
	return removeScheduledSchema(app)
}

func renameFeatureKey(app core.App, from, to string) error {
	for _, column := range featureKeyColumns {
		query := "UPDATE " + column.collection + " SET " + column.field + " = {:to} WHERE " + column.field + " = {:from}"
		if _, err := app.DB().NewQuery(query).Bind(dbx.Params{"from": from, "to": to}).Execute(); err != nil {
			return fmt.Errorf("rename %s.%s from %q to %q: %w", column.collection, column.field, from, to, err)
		}
	}
	return nil
}
