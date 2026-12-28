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
)

// JSONValue converts a Go value into the generic JSON shape PocketBase stores
// in JSON fields.
func JSONValue(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SetJSON stores value in a JSON field. A nil value leaves the field untouched.
func SetJSON(rec *core.Record, field string, value any) error {
	if value == nil {
		return nil
	}
	converted, err := JSONValue(value)
	if err != nil {
		return err
	}
	rec.Set(field, converted)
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
