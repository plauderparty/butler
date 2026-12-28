// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

const (
	stateSyncNextBatchPrefix = "matrix.sync.next_batch:"
	stateSyncFilterIDPrefix  = "matrix.sync.filter_id:"
)

// persistentSyncStore keeps the /sync cursor and filter ID in bot_state so a
// reconnect or restart does not replay the whole initial sync history.
type persistentSyncStore struct {
	app      core.App
	fallback mautrix.SyncStore
}

func newPersistentSyncStore(app core.App, fallback mautrix.SyncStore) mautrix.SyncStore {
	if fallback == nil {
		fallback = mautrix.NewMemorySyncStore()
	}
	return &persistentSyncStore{app: app, fallback: fallback}
}

func (s *persistentSyncStore) LoadFilterID(ctx context.Context, userID id.UserID) (string, error) {
	var filterID string
	if ok, err := pb.GetState(s.app, stateSyncFilterIDPrefix+string(userID), &filterID); err != nil {
		return "", err
	} else if ok {
		return filterID, nil
	}
	return s.fallback.LoadFilterID(ctx, userID)
}

func (s *persistentSyncStore) SaveFilterID(ctx context.Context, userID id.UserID, filterID string) error {
	if err := s.fallback.SaveFilterID(ctx, userID, filterID); err != nil {
		return err
	}
	return pb.SetState(s.app, stateSyncFilterIDPrefix+string(userID), filterID)
}

func (s *persistentSyncStore) LoadNextBatch(ctx context.Context, userID id.UserID) (string, error) {
	var token string
	if ok, err := pb.GetState(s.app, stateSyncNextBatchPrefix+string(userID), &token); err != nil {
		return "", err
	} else if ok {
		return token, nil
	}
	return s.fallback.LoadNextBatch(ctx, userID)
}

func (s *persistentSyncStore) SaveNextBatch(ctx context.Context, userID id.UserID, token string) error {
	if err := s.fallback.SaveNextBatch(ctx, userID, token); err != nil {
		return err
	}
	return pb.SetState(s.app, stateSyncNextBatchPrefix+string(userID), token)
}
