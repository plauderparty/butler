// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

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
	var raw json.RawMessage
	ok, err := pb.GetState(s.app, key, &raw)
	if err != nil {
		return "", err
	}
	if !ok || len(raw) == 0 {
		return "", nil
	}

	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, nil
	}

	// Older builds let PocketBase normalize string state values that looked
	// like JSON (for example numeric filter IDs or "true") into JSON scalars.
	// Recover their literal text and rewrite the row in the current format.
	value = string(bytes.TrimSpace(raw))
	if err := pb.SetState(s.app, key, value); err != nil {
		return "", fmt.Errorf("repair sync state %q: %w", key, err)
	}
	return value, nil
}
