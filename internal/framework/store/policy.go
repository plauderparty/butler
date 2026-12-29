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
)

// Policy narrows what an enabled feature may do in one channel. It can never
// grant permissions: Matrix room power levels remain authoritative.
type Policy struct {
	Feature   string
	RoomID    id.RoomID
	Allowed   bool
	Commands  []string // nil/empty means all commands
	Chat      string   // inherit | allow | deny
	ChangedBy id.UserID
	ChangedAt string
}

var policyFilter = pb.And(
	pb.Eq(pb.FieldFeature, "f"),
	pb.Eq(pb.FieldPolicyRoomID, "r"),
)

func (s *Store) GetPolicy(ctx context.Context, feature string, roomID id.RoomID) (Policy, bool, error) {
	rec, err := s.app.WithContext(ctx).FindFirstRecordByFilter(pb.CollectionFeaturePolicies, policyFilter,
		dbx.Params{"f": feature, "r": string(roomID)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Policy{}, false, nil
		}
		return Policy{}, false, err
	}
	return policyFromRecord(rec), true, nil
}

func (s *Store) SetPolicy(ctx context.Context, policy Policy) error {
	if policy.Chat == "" {
		policy.Chat = pb.PolicyChatInherit
	}
	txApp := s.app.WithContext(ctx)
	return txApp.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, pb.CollectionFeaturePolicies, policyFilter,
			dbx.Params{"f": policy.Feature, "r": string(policy.RoomID)})
		if err != nil {
			return err
		}
		if created {
			rec.Set(pb.FieldFeature, policy.Feature)
			rec.Set(pb.FieldPolicyRoomID, string(policy.RoomID))
		}
		rec.Set(pb.FieldPolicyAllowed, policy.Allowed)
		rec.Set(pb.FieldPolicyChat, policy.Chat)
		if err := recordutil.SetJSON(rec, pb.FieldPolicyCommands, policy.Commands); err != nil {
			return err
		}
		rec.Set(pb.FieldChangedBy, string(policy.ChangedBy))
		rec.Set(pb.FieldChangedAt, pb.Now())
		return tx.Save(rec)
	})
}

func (s *Store) DeletePolicy(ctx context.Context, feature string, roomID id.RoomID) error {
	rec, err := s.app.WithContext(ctx).FindFirstRecordByFilter(pb.CollectionFeaturePolicies, policyFilter,
		dbx.Params{"f": feature, "r": string(roomID)})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return s.app.WithContext(ctx).Delete(rec)
}

func (s *Store) ListPolicies(ctx context.Context, feature string) ([]Policy, error) {
	records, err := s.app.WithContext(ctx).FindRecordsByFilter(pb.CollectionFeaturePolicies,
		pb.Eq(pb.FieldFeature, "f"), pb.FieldPolicyRoomID, 1000, 0, dbx.Params{"f": feature})
	if err != nil {
		return nil, err
	}
	out := make([]Policy, 0, len(records))
	for _, rec := range records {
		out = append(out, policyFromRecord(rec))
	}
	return out, nil
}

func policyFromRecord(rec *core.Record) Policy {
	p := Policy{
		Feature:   rec.GetString(pb.FieldFeature),
		RoomID:    id.RoomID(rec.GetString(pb.FieldPolicyRoomID)),
		Allowed:   rec.GetBool(pb.FieldPolicyAllowed),
		Chat:      rec.GetString(pb.FieldPolicyChat),
		ChangedBy: id.UserID(rec.GetString(pb.FieldChangedBy)),
	}
	if data, err := recordutil.FieldJSON(rec, pb.FieldPolicyCommands); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &p.Commands)
	}
	if at := pb.TimeOf(rec, pb.FieldChangedAt); !at.IsZero() {
		p.ChangedAt = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return p
}
