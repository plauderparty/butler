// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func TestPersistentSyncStoreSurvivesRestart(t *testing.T) {
	for _, filterID := range []string{"filter-7", "1", "true"} {
		t.Run(filterID, func(t *testing.T) {
			b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
			userID := id.UserID("@butler:example.org")
			ctx := context.Background()
			store := newPersistentSyncStore(b.app)
			if err := store.SaveNextBatch(ctx, userID, "s42"); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveFilterID(ctx, userID, filterID); err != nil {
				t.Fatal(err)
			}
			reloaded := newPersistentSyncStore(b.app)
			if token, err := reloaded.LoadNextBatch(ctx, userID); err != nil || token != "s42" {
				t.Fatalf("LoadNextBatch = %q, %v", token, err)
			}
			if filter, err := reloaded.LoadFilterID(ctx, userID); err != nil || filter != filterID {
				t.Fatalf("LoadFilterID = %q, %v", filter, err)
			}
		})
	}
}

func TestPersistentSyncStoreRepairsLegacyNormalizedState(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	userID := id.UserID("@butler:example.org")
	ctx := context.Background()
	filterKey := stateSyncFilterIDPrefix + string(userID)
	nextBatchKey := stateSyncNextBatchPrefix + string(userID)

	// These are the shapes left behind when an older build let PocketBase
	// normalize JSON-like strings while saving filter IDs and sync tokens.
	if err := pb.SetState(b.app, filterKey, int64(123)); err != nil {
		t.Fatal(err)
	}
	if err := pb.SetState(b.app, nextBatchKey, true); err != nil {
		t.Fatal(err)
	}

	store := newPersistentSyncStore(b.app)
	if filterID, err := store.LoadFilterID(ctx, userID); err != nil || filterID != "123" {
		t.Fatalf("LoadFilterID = %q, %v", filterID, err)
	}
	if token, err := store.LoadNextBatch(ctx, userID); err != nil || token != "true" {
		t.Fatalf("LoadNextBatch = %q, %v", token, err)
	}

	for key, want := range map[string]string{filterKey: "123", nextBatchKey: "true"} {
		var repaired string
		if ok, err := pb.GetState(b.app, key, &repaired); err != nil || !ok || repaired != want {
			t.Fatalf("state %q was not repaired: %q, %v, %v", key, repaired, ok, err)
		}
	}
}
