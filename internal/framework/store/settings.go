// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
	"github.com/plauderparty/butler/internal/spaces"
)

// Setting persists one feature setting for a target (Space or room).
type Setting struct {
	Feature    string
	TargetType spaces.Kind
	TargetID   id.RoomID
	Enabled    bool
	Config     json.RawMessage
	ChangedBy  id.UserID
	ChangedAt  string
}

var settingTargetFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldTargetType, "t"),
	pb.Eq(pb.FieldTargetID, "id"),
)

func (s *Store) Get(featureKey string, targetType spaces.Kind, targetID id.RoomID) (Setting, bool, error) {
	rec, err := s.app.FindFirstRecordByFilter(pb.CollectionFeatureSettings, settingTargetFilter,
		map[string]any{"f": featureKey, "t": string(targetType), "id": string(targetID)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Setting{}, false, nil
		}
		return Setting{}, false, err
	}
	return settingFromRecord(rec), true, nil
}

// Set upserts a setting inside a PocketBase transaction so the unique
// (feature,target_type,target_id) index and read-modify-write stay atomic.
func (s *Store) Set(featureKey string, targetType spaces.Kind, targetID id.RoomID, enabled bool, cfg any, actor id.UserID) error {
	return s.app.RunInTransaction(func(txApp core.App) error {
		rec, created, err := recordutil.FindOrNew(txApp, pb.CollectionFeatureSettings, settingTargetFilter,
			dbx.Params{"f": featureKey, "t": string(targetType), "id": string(targetID)})
		if err != nil {
			return err
		}
		if created {
			rec.Set(pb.FieldFeature, featureKey)
			rec.Set(pb.FieldTargetType, string(targetType))
			rec.Set(pb.FieldTargetID, string(targetID))
		}
		rec.Set(pb.FieldEnabled, enabled)
		if cfg != nil {
			if err := recordutil.SetJSON(rec, pb.FieldConfig, cfg); err != nil {
				return err
			}
		}
		rec.Set(pb.FieldChangedBy, string(actor))
		rec.Set(pb.FieldChangedAt, pb.Now())
		return txApp.Save(rec)
	})
}

func (s *Store) List(featureKey string) ([]Setting, error) {
	records, err := listAllRecords(context.Background(), s.app, pb.CollectionFeatureSettings,
		pb.Eq(pb.FieldFeature, "f"), pb.FieldTargetType+","+pb.FieldTargetID, dbx.Params{"f": featureKey})
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(records))
	for _, rec := range records {
		out = append(out, settingFromRecord(rec))
	}
	return out, nil
}

func (s *Store) Enabled(featureKey string) ([]Setting, error) {
	all, err := s.List(featureKey)
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(all))
	for _, st := range all {
		if st.Enabled {
			out = append(out, st)
		}
	}
	return out, nil
}

func settingFromRecord(rec *core.Record) Setting {
	st := Setting{
		Feature:    rec.GetString(pb.FieldFeature),
		TargetType: spaces.Kind(rec.GetString(pb.FieldTargetType)),
		TargetID:   id.RoomID(rec.GetString(pb.FieldTargetID)),
		Enabled:    rec.GetBool(pb.FieldEnabled),
		ChangedBy:  id.UserID(rec.GetString(pb.FieldChangedBy)),
	}
	if data, err := recordutil.FieldJSON(rec, pb.FieldConfig); err == nil {
		st.Config = data
	}
	if at := pb.TimeOf(rec, pb.FieldChangedAt); !at.IsZero() {
		st.ChangedAt = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return st
}

// DecodeConfig decodes a feature's stored JSON config into out.
func (st Setting) DecodeConfig(out any) error {
	if len(st.Config) == 0 {
		return nil
	}
	return json.Unmarshal(st.Config, out)
}
