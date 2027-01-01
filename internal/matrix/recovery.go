// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"sort"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
)

// Ready reports whether the room and member caches were reconciled for the
// current homeserver connection. Features must not serve cached room state
// until it is true.
func (b *Bot) Ready() bool { return b.cacheReady.Load() }

// RoomMetadataFresh reports whether room metadata was loaded from the current
// homeserver connection. A false result fails closed for consumers such as the
// public directory.
func (b *Bot) RoomMetadataFresh(roomID id.RoomID) bool {
	if roomID == "" || !b.cacheReady.Load() {
		return false
	}
	b.roomsMu.RLock()
	_, known := b.rooms[roomID]
	fresh := b.metadataFresh[roomID]
	b.roomsMu.RUnlock()
	return known && fresh
}

func (b *Bot) markRoomMetadataStale(roomID id.RoomID) {
	if roomID == "" {
		return
	}
	b.roomsMu.Lock()
	if b.metadataFresh == nil {
		b.metadataFresh = make(map[id.RoomID]bool)
	}
	b.metadataFresh[roomID] = false
	b.roomsMu.Unlock()
}

func (b *Bot) markRoomMetadataFresh(roomID id.RoomID) {
	if roomID == "" {
		return
	}
	b.roomsMu.Lock()
	if b.metadataFresh == nil {
		b.metadataFresh = make(map[id.RoomID]bool)
	}
	b.metadataFresh[roomID] = true
	b.roomsMu.Unlock()
}

func (b *Bot) staleRoomMetadataIDs() []id.RoomID {
	b.roomsMu.RLock()
	out := make([]id.RoomID, 0)
	for roomID, info := range b.rooms {
		if info != nil && info.Membership == event.MembershipJoin && !b.metadataFresh[roomID] {
			out = append(out, roomID)
		}
	}
	b.roomsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// retryStaleRoomMetadata periodically retries metadata hydration failures. The
// homeserver remains the source of truth; a successful retry restores the room
// and publishes a metadata event so snapshots and features re-evaluate it.
func (b *Bot) retryStaleRoomMetadata(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !b.cacheReady.Load() || b.Client() == nil {
				continue
			}
			b.refreshStaleRoomMetadata(ctx)
		}
	}
}

func (b *Bot) refreshStaleRoomMetadata(ctx context.Context) {
	for _, roomID := range b.staleRoomMetadataIDs() {
		if ctx.Err() != nil {
			return
		}
		if b.Client() == nil {
			return
		}
		info, ok := b.RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			b.dropRoom(roomID)
			continue
		}
		if err := b.RefreshRoomMetadata(ctx, roomID); err != nil {
			continue
		}
		b.publishMetadataRecovered(ctx, roomID)
	}
}

func (b *Bot) publishMetadataRecovered(ctx context.Context, roomID id.RoomID) {
	if b.bus == nil || b.IsProtectedRoom(roomID) {
		return
	}
	b.bus.Publish(ctx, events.Event{
		Kind:      events.KindRoomMetadata,
		RoomID:    roomID,
		Timestamp: time.Now(),
	})
}
