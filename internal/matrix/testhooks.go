// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"sync"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// AttachClientForTest installs a client without running the connection loop.
// It exists for framework integration tests that need a fake homeserver.
func (b *Bot) AttachClientForTest(cli *mautrix.Client) { b.setClient(cli) }

// RecordEvent feeds a synthetic event into the normal handler for tests.
func (b *Bot) RecordEvent(ctx context.Context, evt *event.Event) { b.handleEvent(ctx, evt) }

// RunJoinQueueForTest starts the rate-limited join worker used by features.
func (b *Bot) RunJoinQueueForTest(ctx context.Context) { go b.joins.Run(ctx) }

// SetReadyForTest marks the connection caches ready without running a
// connection loop.
func (b *Bot) SetReadyForTest(ready bool) { b.cacheReady.Store(ready) }

type testEventSeeder func(roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any)

var testEventSeeders sync.Map

// SetTestEventSeeder installs the test-only hook that mirrors seeded events
// into a fake homeserver.
func (b *Bot) SetTestEventSeeder(seeder func(roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any)) {
	if seeder == nil {
		testEventSeeders.Delete(b)
		return
	}
	testEventSeeders.Store(b, testEventSeeder(seeder))
}

// SeedTestEvent mirrors a seeded state event to an attached fake homeserver.
func (b *Bot) SeedTestEvent(roomID id.RoomID, typ event.Type, stateKey string, sender id.UserID, content map[string]any) {
	if value, ok := testEventSeeders.Load(b); ok {
		value.(testEventSeeder)(roomID, typ, stateKey, sender, content)
	}
}

// SetCachedMembershipForTest updates only the local projection membership for
// tests that simulate a stale cache without changing the fake homeserver.
func (b *Bot) SetCachedMembershipForTest(roomID id.RoomID, userID id.UserID, membership event.Membership) {
	b.applyMemberSnapshot(roomID, userID, MemberState{Membership: membership}, true)
}

// MarkRoomStateCompleteForTest marks a seeded room's membership and metadata
// as complete for tests that bypass the homeserver bootstrap.
func (b *Bot) MarkRoomStateCompleteForTest(roomID id.RoomID) {
	b.markMembersComplete(roomID)
	b.markRoomMetadataFresh(roomID)
}
