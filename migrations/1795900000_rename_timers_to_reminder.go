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

func upRenameTimersToReminder(app core.App) error {
	return renameFeatureKey(app, "timers", "reminder")
}

func downRenameTimersToReminder(app core.App) error {
	return renameFeatureKey(app, "reminder", "timers")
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
