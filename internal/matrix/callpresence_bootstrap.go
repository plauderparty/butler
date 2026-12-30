// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

const (
	rtcBootstrapBatchSize = 50
	rtcBootstrapTimeout   = 15 * time.Second
)

// bootstrapRoomRTC performs a bounded initial-sync read for one room.
// MatrixRTC memberships are sticky events rather than room state, so /state
// cannot restore existing participants; the sticky section of an initial sync
// can. Only sticky events are processed and the stored sync token is not
// advanced.
func (b *Bot) bootstrapRoomRTC(ctx context.Context, roomID id.RoomID) {
	if roomID == "" {
		return
	}
	b.bootstrapRoomsRTC(ctx, []id.RoomID{roomID})
}

// bootstrapRoomsRTC restores sticky MatrixRTC membership for several rooms in
// bounded batches. Each batch is one filtered sync with no timeline, state or
// ephemeral payload.
func (b *Bot) bootstrapRoomsRTC(ctx context.Context, roomIDs []id.RoomID) {
	cli := b.Client()
	if cli == nil || len(roomIDs) == 0 {
		return
	}
	roomIDs = uniqueSortedRoomIDs(roomIDs)
	for start := 0; start < len(roomIDs); start += rtcBootstrapBatchSize {
		if ctx.Err() != nil {
			return
		}
		end := min(start+rtcBootstrapBatchSize, len(roomIDs))
		b.bootstrapRTCRoomBatch(ctx, cli, roomIDs[start:end])
	}
}

func uniqueSortedRoomIDs(roomIDs []id.RoomID) []id.RoomID {
	seen := make(map[id.RoomID]struct{}, len(roomIDs))
	out := make([]id.RoomID, 0, len(roomIDs))
	for _, roomID := range roomIDs {
		if roomID == "" {
			continue
		}
		if _, exists := seen[roomID]; exists {
			continue
		}
		seen[roomID] = struct{}{}
		out = append(out, roomID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (b *Bot) bootstrapRTCRoomBatch(ctx context.Context, cli *mautrix.Client, roomIDs []id.RoomID) {
	rooms := make([]string, len(roomIDs))
	requested := make(map[id.RoomID]struct{}, len(roomIDs))
	for i, roomID := range roomIDs {
		rooms[i] = string(roomID)
		requested[roomID] = struct{}{}
	}
	filterJSON, err := json.Marshal(map[string]any{
		"room": map[string]any{
			"rooms":        rooms,
			"timeline":     map[string]any{"limit": 0},
			"state":        map[string]any{"limit": 0},
			"ephemeral":    map[string]any{"limit": 0},
			"account_data": map[string]any{"limit": 0},
		},
		"presence":     map[string]any{"limit": 0},
		"account_data": map[string]any{"limit": 0},
	})
	if err != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, rtcBootstrapTimeout)
	defer cancel()
	resp, err := cli.SyncRequest(syncCtx, 0, "", string(filterJSON), false, "")
	if err != nil {
		b.log.Debug().Err(err).Int("rooms", len(roomIDs)).Msg("failed to bootstrap MatrixRTC presence")
		return
	}
	if resp == nil {
		return
	}
	for roomID, roomData := range resp.Rooms.Join {
		if _, ok := requested[roomID]; !ok {
			continue
		}
		for _, evt := range roomData.Sticky.Events {
			b.handleBootstrapRTCEvent(ctx, roomID, evt)
		}
	}
}

func (b *Bot) handleBootstrapRTCEvent(ctx context.Context, roomID id.RoomID, evt *event.Event) {
	if evt == nil {
		return
	}
	if evt.RoomID == "" {
		evt.RoomID = roomID
	}
	prepareTransactionEvent(evt, false)
	if evt.Type == event.EventEncrypted {
		if helper := b.Crypto(); helper != nil {
			helper.HandleEncrypted(ctx, evt)
			return
		}
	}
	b.handleEvent(ctx, evt)
}

// refreshStartupCallPresence re-reads the sticky MatrixRTC section for rooms
// that already carry call state. This restores calls that were active while
// Butler was offline or upgraded, without waiting for clients to renew their
// membership.
func (b *Bot) refreshStartupCallPresence(ctx context.Context) {
	roomIDs := b.callPresenceRefreshRooms()
	if len(roomIDs) == 0 {
		return
	}
	b.bootstrapRoomsRTC(ctx, roomIDs)
}

func (b *Bot) callPresenceRefreshRooms() []id.RoomID {
	b.roomsMu.RLock()
	roomIDs := make([]id.RoomID, 0)
	for roomID, info := range b.rooms {
		if info == nil || info.Membership != event.MembershipJoin {
			continue
		}
		if info.Kind() == pb.RoomTypeCall || len(info.CallSlots) > 0 {
			roomIDs = append(roomIDs, roomID)
		}
	}
	b.roomsMu.RUnlock()
	filtered := roomIDs[:0]
	for _, roomID := range roomIDs {
		if !b.IsProtectedRoom(roomID) {
			filtered = append(filtered, roomID)
		}
	}
	return filtered
}
