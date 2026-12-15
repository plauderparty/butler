// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/plauderparty/butler/internal/pb"
)

// PocketBaseStore stores one encrypted credential in the matrix_auth
// collection. Only the encrypted payload and a revision leave the process.
type PocketBaseStore struct {
	app   core.App
	codec *Codec
}

func NewPocketBaseStore(app core.App, secret []byte) (*PocketBaseStore, error) {
	codec, err := NewCodec(secret)
	if err != nil {
		return nil, err
	}
	return &PocketBaseStore{app: app, codec: codec}, nil
}

func (s *PocketBaseStore) Load(ctx context.Context) (*Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec, err := s.app.FindRecordById(pb.CollectionMatrixAuth, pb.MatrixAuthRecordID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotSignedIn
		}
		return nil, fmt.Errorf("load matrix session: %w", err)
	}
	cred, err := s.codec.Open(rec.GetString(pb.FieldAuthPayload))
	if err != nil {
		return nil, err
	}
	rev := rec.GetInt(pb.FieldAuthRevision)
	if rev <= 0 {
		return nil, fmt.Errorf("stored matrix session has invalid revision %d", rev)
	}
	return &Record{Credential: cred, Revision: int64(rev)}, nil
}

// SaveLogin keeps the immutable identity of an existing session and retries
// the revision compare if the running bot refreshed tokens concurrently.
func (s *PocketBaseStore) SaveLogin(ctx context.Context, cred Credential) (*Record, error) {
	if err := validateCredential(cred); err != nil {
		return nil, err
	}
	if cred.UpdatedAt.IsZero() {
		cred.UpdatedAt = time.Now().UTC()
	}

	for attempt := 0; attempt < 5; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		existing, err := s.Load(ctx)
		if errors.Is(err, ErrNotSignedIn) {
			rec, createErr := s.create(ctx, cred)
			if createErr == nil {
				return rec, nil
			}
			if !errors.Is(createErr, ErrConflict) {
				return nil, createErr
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !existing.Credential.SameIdentity(cred) {
			return nil, fmt.Errorf("%w: stored %s/%s on %s, refusing %s/%s on %s",
				ErrIdentityMismatch,
				existing.Credential.UserID, existing.Credential.DeviceID, existing.Credential.Homeserver,
				cred.UserID, cred.DeviceID, cred.Homeserver)
		}
		rec, err := s.update(ctx, existing.Revision, cred)
		if err == nil {
			return rec, nil
		}
		if !errors.Is(err, ErrConflict) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%w while saving login", ErrConflict)
}

func (s *PocketBaseStore) Update(ctx context.Context, expected int64, cred Credential) (*Record, error) {
	if err := validateCredential(cred); err != nil {
		return nil, err
	}
	if cred.UpdatedAt.IsZero() {
		cred.UpdatedAt = time.Now().UTC()
	}
	return s.update(ctx, expected, cred)
}

func (s *PocketBaseStore) create(ctx context.Context, cred Credential) (*Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	collection, err := s.app.FindCollectionByNameOrId(pb.CollectionMatrixAuth)
	if err != nil {
		return nil, fmt.Errorf("load %s collection: %w", pb.CollectionMatrixAuth, err)
	}
	payload, err := s.codec.Seal(cred)
	if err != nil {
		return nil, err
	}
	rec := core.NewRecord(collection)
	rec.Id = pb.MatrixAuthRecordID
	rec.Set(pb.FieldAuthPayload, payload)
	rec.Set(pb.FieldAuthRevision, 1)
	if err := s.app.Save(rec); err != nil {
		// A concurrent initial login may have won the singleton insert.
		if existing, loadErr := s.Load(ctx); loadErr == nil && existing != nil {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("create matrix session: %w", err)
	}
	return &Record{Credential: cred, Revision: 1}, nil
}

func (s *PocketBaseStore) update(ctx context.Context, expected int64, cred Credential) (*Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if expected <= 0 {
		return nil, fmt.Errorf("invalid expected revision %d", expected)
	}
	payload, err := s.codec.Seal(cred)
	if err != nil {
		return nil, err
	}
	next := expected + 1
	// The revision predicate is the compare-and-swap. PocketBase's record
	// Save only updates by id and would allow an older refresh response to
	// overwrite a newer interactive login.
	query := fmt.Sprintf(
		"UPDATE %s SET payload = {:payload}, revision = {:revision}, updated = {:updated} WHERE id = {:id} AND revision = {:expected}",
		pb.CollectionMatrixAuth)
	res, err := s.app.DB().NewQuery(query).
		Bind(dbx.Params{
			"payload":  payload,
			"revision": next,
			"updated":  types.NowDateTime().String(),
			"id":       pb.MatrixAuthRecordID,
			"expected": expected,
		}).Execute()
	if err != nil {
		return nil, fmt.Errorf("update matrix session: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("check matrix session update: %w", err)
	}
	if rows == 0 {
		return nil, ErrConflict
	}
	return &Record{Credential: cred, Revision: next}, nil
}
