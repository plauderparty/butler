// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

// Document is one namespaced JSON state record owned by a feature. Features
// never touch PocketBase records directly.
type Document struct {
	Key   string
	Value json.RawMessage
}

var documentFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldStateNamespace, "n"),
	pb.Eq(pb.FieldStateKey, "k"),
)

func (s *Store) GetDocument(ctx context.Context, feature, namespace, key string) (json.RawMessage, bool, error) {
	rec, err := s.app.WithContext(ctx).FindFirstRecordByFilter(pb.CollectionFeatureState, documentFilter,
		dbx.Params{"f": feature, "n": namespace, "k": key})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	data, err := recordutil.FieldJSON(rec, pb.FieldStateValue)
	return data, true, err
}

func (s *Store) PutDocument(ctx context.Context, feature, namespace, key string, value any) error {
	txApp := s.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, pb.CollectionFeatureState, documentFilter,
			dbx.Params{"f": feature, "n": namespace, "k": key})
		if err != nil {
			return err
		}
		if created {
			rec.Set(pb.FieldFeature, feature)
			rec.Set(pb.FieldStateNamespace, namespace)
			rec.Set(pb.FieldStateKey, key)
		}
		if value == nil {
			rec.SetRaw(pb.FieldStateValue, types.JSONRaw("null"))
		} else if err := recordutil.SetJSON(rec, pb.FieldStateValue, value); err != nil {
			return err
		}
		return tx.Save(rec)
	})
}

// DocumentUpdate mutates one document inside a serialized transaction. The
// callback receives the current JSON value and whether the document exists.
// Returning write=false leaves the row untouched; a non-nil error aborts the
// transaction.
type DocumentUpdate func(current json.RawMessage, exists bool) (value any, write bool, err error)

// UpdateDocument atomically reads, mutates and writes one document. Callers
// must not perform external I/O inside the callback because it runs inside the
// database transaction.
func (s *Store) UpdateDocument(ctx context.Context, feature, namespace, key string, update DocumentUpdate) error {
	txApp := s.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, pb.CollectionFeatureState, documentFilter,
			dbx.Params{"f": feature, "n": namespace, "k": key})
		if err != nil {
			return err
		}
		var current json.RawMessage
		if !created {
			data, err := recordutil.FieldJSON(rec, pb.FieldStateValue)
			if err != nil {
				return err
			}
			current = data
		}
		value, write, err := update(current, !created)
		if err != nil || !write {
			return err
		}
		if created {
			rec.Set(pb.FieldFeature, feature)
			rec.Set(pb.FieldStateNamespace, namespace)
			rec.Set(pb.FieldStateKey, key)
		}
		if value == nil {
			rec.SetRaw(pb.FieldStateValue, types.JSONRaw("null"))
		} else if err := recordutil.SetJSON(rec, pb.FieldStateValue, value); err != nil {
			return err
		}
		return tx.Save(rec)
	})
}

// DocumentMatch decides whether an existing document should be deleted.
type DocumentMatch func(current json.RawMessage) (bool, error)

// DeleteDocumentIf deletes a document only when match returns true inside the
// same transaction. Missing rows are a successful no-op.
func (s *Store) DeleteDocumentIf(
	ctx context.Context,
	feature, namespace, key string,
	match DocumentMatch,
) (bool, error) {
	deleted := false
	txApp := s.app.WithContext(ctx)
	err := txApp.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionFeatureState, documentFilter,
			dbx.Params{"f": feature, "n": namespace, "k": key})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		data, err := recordutil.FieldJSON(rec, pb.FieldStateValue)
		if err != nil {
			return err
		}
		remove, err := match(data)
		if err != nil || !remove {
			return err
		}
		if err := tx.Delete(rec); err != nil {
			return err
		}
		deleted = true
		return nil
	})
	return deleted, err
}

func (s *Store) DeleteDocument(ctx context.Context, feature, namespace, key string) error {
	return s.app.WithContext(ctx).RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionFeatureState, documentFilter,
			dbx.Params{"f": feature, "n": namespace, "k": key})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		return tx.Delete(rec)
	})
}

func (s *Store) ListDocuments(ctx context.Context, feature, namespace string) ([]Document, error) {
	records, err := listAllRecords(ctx, s.app, pb.CollectionFeatureState,
		pb.And(pb.Eq(pb.FieldFeature, "f"), pb.Eq(pb.FieldStateNamespace, "n")),
		pb.FieldStateKey, dbx.Params{"f": feature, "n": namespace})
	if err != nil {
		return nil, err
	}
	out := make([]Document, 0, len(records))
	for _, rec := range records {
		data, err := recordutil.FieldJSON(rec, pb.FieldStateValue)
		if err != nil {
			return nil, err
		}
		out = append(out, Document{Key: rec.GetString(pb.FieldStateKey), Value: data})
	}
	return out, nil
}
