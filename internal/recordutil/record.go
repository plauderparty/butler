// SPDX-License-Identifier: GPL-3.0-or-later

// Package recordutil contains small helpers for PocketBase record JSON fields
// and find-or-create upserts. It keeps the not-found distinction consistent so
// database errors are never silently turned into new rows.
package recordutil

import (
	"database/sql"
	"encoding/json"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// SetJSON stores value in a JSON field. A nil value leaves the field untouched.
// It writes the encoded bytes directly so PocketBase's JSON field does not
// normalize plain strings that look like JSON (for example numeric filter IDs
// or the literals "true" and "null") into non-string JSON values.
func SetJSON(rec *core.Record, field string, value any) error {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	rec.SetRaw(field, types.JSONRaw(raw))
	return nil
}

// FieldJSON serialises the value of one record field as JSON.
func FieldJSON(rec *core.Record, field string) ([]byte, error) {
	raw := rec.Get(field)
	if raw == nil {
		return nil, nil
	}
	return json.Marshal(raw)
}

// DecodeJSON decodes a JSON field into out, ignoring empty or malformed values
// so callers keep their zero/default value.
func DecodeJSON(rec *core.Record, field string, out any) {
	data, err := FieldJSON(rec, field)
	if err != nil || len(data) == 0 {
		return
	}
	_ = json.Unmarshal(data, out)
}

// FindOrNew returns the matching record, or a new unsaved record for the
// collection when no row matches. Real database errors are returned unchanged.
func FindOrNew(app core.App, collection, filter string, params dbx.Params) (rec *core.Record, created bool, err error) {
	rec, err = app.FindFirstRecordByFilter(collection, filter, params)
	if err == nil {
		return rec, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return nil, false, err
	}
	return core.NewRecord(coll), true, nil
}
