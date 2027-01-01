// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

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

func validPolicyChat(value string) bool {
	switch value {
	case "", pb.PolicyChatInherit, pb.PolicyChatAllow, pb.PolicyChatDeny:
		return true
	default:
		return false
	}
}

func writePolicy(tx core.App, rec *core.Record, policy Policy) error {
	if policy.Chat == "" {
		policy.Chat = pb.PolicyChatInherit
	}
	if !validPolicyChat(policy.Chat) {
		return fmt.Errorf("invalid policy chat mode %q", policy.Chat)
	}
	rec.Set(pb.FieldPolicyAllowed, policy.Allowed)
	rec.Set(pb.FieldPolicyChat, policy.Chat)
	if err := recordutil.SetJSON(rec, pb.FieldPolicyCommands, policy.Commands); err != nil {
		return err
	}
	rec.Set(pb.FieldChangedBy, string(policy.ChangedBy))
	rec.Set(pb.FieldChangedAt, pb.Now())
	return tx.Save(rec)
}

func (s *Store) SetPolicy(ctx context.Context, policy Policy) error {
	_, err := s.UpdatePolicy(ctx, policy.Feature, policy.RoomID, policy, func(target *Policy) error {
		*target = policy
		return nil
	})
	return err
}

// UpdatePolicy atomically loads or creates one narrowing policy, applies update
// inside the write transaction, and returns the resulting policy. This avoids
// concurrent commands overwriting independent fields such as chat and allowed.
func (s *Store) UpdatePolicy(
	ctx context.Context,
	feature string,
	roomID id.RoomID,
	initial Policy,
	update func(*Policy) error,
) (Policy, error) {
	var result Policy
	txApp := s.app.WithContext(ctx)
	err := txApp.RunInTransaction(func(tx core.App) error {
		rec, created, err := recordutil.FindOrNew(tx, pb.CollectionFeaturePolicies, policyFilter,
			dbx.Params{"f": feature, "r": string(roomID)})
		if err != nil {
			return err
		}
		var policy Policy
		if created {
			policy = initial
			policy.Feature = feature
			policy.RoomID = roomID
			rec.Set(pb.FieldFeature, feature)
			rec.Set(pb.FieldPolicyRoomID, string(roomID))
		} else {
			policy = policyFromRecord(rec)
		}
		if policy.Chat == "" {
			policy.Chat = pb.PolicyChatInherit
		}
		if update != nil {
			if err := update(&policy); err != nil {
				return err
			}
		}
		policy.Feature = feature
		policy.RoomID = roomID
		if err := writePolicy(tx, rec, policy); err != nil {
			return err
		}
		result = policy
		return nil
	})
	return result, err
}

func (s *Store) DeletePolicy(ctx context.Context, feature string, roomID id.RoomID) error {
	return s.app.WithContext(ctx).RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindFirstRecordByFilter(pb.CollectionFeaturePolicies, policyFilter,
			dbx.Params{"f": feature, "r": string(roomID)})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		return tx.Delete(rec)
	})
}

func (s *Store) ListPolicies(ctx context.Context, feature string) ([]Policy, error) {
	records, err := listAllRecords(ctx, s.app, pb.CollectionFeaturePolicies,
		pb.Eq(pb.FieldFeature, "f"), pb.FieldPolicyRoomID, dbx.Params{"f": feature})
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
		if err := json.Unmarshal(data, &p.Commands); err != nil {
			// A corrupt allowlist must fail closed rather than widening access:
			// keep a non-nil slice that matches no command.
			p.Commands = []string{"__corrupt_policy__"}
		}
	}
	if !validPolicyChat(p.Chat) {
		p.Allowed = false
		p.Commands = []string{"__corrupt_policy__"}
		p.Chat = pb.PolicyChatDeny
	}
	if at := pb.TimeOf(rec, pb.FieldChangedAt); !at.IsZero() {
		p.ChangedAt = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return p
}
