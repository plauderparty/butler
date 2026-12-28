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
// reconnect or restart does not replay the whole initial sync history. It is
// the single source of truth for sync state.
type persistentSyncStore struct {
	app core.App
}

func newPersistentSyncStore(app core.App) mautrix.SyncStore {
	return &persistentSyncStore{app: app}
}

func (s *persistentSyncStore) LoadFilterID(_ context.Context, userID id.UserID) (string, error) {
	return s.load(stateSyncFilterIDPrefix + string(userID))
}

func (s *persistentSyncStore) SaveFilterID(_ context.Context, userID id.UserID, filterID string) error {
	return pb.SetState(s.app, stateSyncFilterIDPrefix+string(userID), filterID)
}

func (s *persistentSyncStore) LoadNextBatch(_ context.Context, userID id.UserID) (string, error) {
	return s.load(stateSyncNextBatchPrefix + string(userID))
}

func (s *persistentSyncStore) SaveNextBatch(_ context.Context, userID id.UserID, token string) error {
	return pb.SetState(s.app, stateSyncNextBatchPrefix+string(userID), token)
}

func (s *persistentSyncStore) load(key string) (string, error) {
	var value string
	if _, err := pb.GetState(s.app, key, &value); err != nil {
		return "", err
	}
	return value, nil
}
