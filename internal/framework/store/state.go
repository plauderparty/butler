// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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
		if err := recordutil.SetJSON(rec, pb.FieldStateValue, value); err != nil {
			return err
		}
		return tx.Save(rec)
	})
}

func (s *Store) DeleteDocument(ctx context.Context, feature, namespace, key string) error {
	rec, err := s.app.WithContext(ctx).FindFirstRecordByFilter(pb.CollectionFeatureState, documentFilter,
		dbx.Params{"f": feature, "n": namespace, "k": key})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return s.app.WithContext(ctx).Delete(rec)
}

func (s *Store) ListDocuments(ctx context.Context, feature, namespace string) ([]Document, error) {
	records, err := s.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionFeatureState,
		pb.And(pb.Eq(pb.FieldFeature, "f"), pb.Eq(pb.FieldStateNamespace, "n")),
		pb.FieldStateKey, 10000, 0, dbx.Params{"f": feature, "n": namespace})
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
