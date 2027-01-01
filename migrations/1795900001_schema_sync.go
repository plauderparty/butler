// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upSchemaSync, downSchemaSync, "1795900001_schema_sync.go")
}

// upSchemaSync merges the current schema factories into an existing database
// and repairs legacy row values without discarding obligations.
func upSchemaSync(app core.App) error {
	for _, collection := range allCollections() {
		if err := createCollection(app, collection); err != nil {
			return err
		}
	}
	if err := migrateLegacyRetention(app); err != nil {
		return err
	}
	if err := renameFeatureKey(app, "timers", "reminder"); err != nil {
		return err
	}
	for _, legacy := range []string{"matrix_users", "matrix_rooms", "room_members"} {
		if err := dropCollection(app, legacy); err != nil {
			return err
		}
	}
	return nil
}

func downSchemaSync(core.App) error { return nil }

func migrateLegacyRetention(app core.App) error {
	settings, err := app.FindCollectionByNameOrId(pb.CollectionSettings)
	if err != nil {
		return err
	}
	if settings.Fields.GetByName("retention_inbox_days") == nil {
		return nil
	}
	if _, err := app.DB().NewQuery(
		"UPDATE " + pb.CollectionSettings + " SET " + pb.FieldRetentionHours +
			" = CASE WHEN retention_inbox_days > 0 THEN retention_inbox_days * 24 ELSE 24 END" +
			" WHERE COALESCE(" + pb.FieldRetentionHours + ", 0) = 0",
	).Execute(); err != nil {
		return err
	}
	settings.Fields.RemoveByName("retention_inbox_days")
	return app.Save(settings)
}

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

func renameFeatureKey(app core.App, from, to string) error {
	for _, column := range featureKeyColumns {
		query := "UPDATE " + column.collection + " SET " + column.field + " = {:to} WHERE " + column.field + " = {:from}"
		if _, err := app.DB().NewQuery(query).Bind(dbx.Params{"from": from, "to": to}).Execute(); err != nil {
			return fmt.Errorf("rename %s.%s from %q to %q: %w", column.collection, column.field, from, to, err)
		}
	}
	return nil
}

func indexName(index string) string {
	fields := strings.Fields(index)
	for i, field := range fields {
		if strings.EqualFold(field, "INDEX") && i+1 < len(fields) {
			return strings.Trim(fields[i+1], "`\"")
		}
	}
	return ""
}
