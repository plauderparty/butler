// SPDX-License-Identifier: GPL-3.0-or-later

// Package migrations contains one clean development baseline plus an
// idempotent schema-sync migration for existing databases.
package migrations

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upInitial, downInitial, "1795890000_initial.go")
}

func upInitial(app core.App) error {
	for _, collection := range allCollections() {
		if err := createCollection(app, collection); err != nil {
			return err
		}
	}
	if _, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		coll, err := app.FindCollectionByNameOrId(pb.CollectionCryptoStatus)
		if err != nil {
			return err
		}
		rec := core.NewRecord(coll)
		rec.Id = pb.CryptoStatusRecordID
		if err := app.Save(rec); err != nil {
			return err
		}
	}
	return nil
}

func downInitial(app core.App) error {
	for _, collection := range allCollections() {
		if err := dropCollection(app, collection.Name); err != nil {
			return err
		}
	}
	return nil
}
