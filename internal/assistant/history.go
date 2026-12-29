// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"sync"
	"time"

	"maunium.net/go/mautrix/id"
)

const (
	historyTTL          = 5 * time.Minute
	historyMaxExchanges = 2
	historyMaxRooms     = 256
	historyMaxChars     = 1400
	historyTextChars    = 400
	maxReplyChars       = 400
)

type exchange struct {
	user string
	bot  string
	at   time.Time
}

func (e exchange) chars() int {
	return len([]rune(e.user)) + len([]rune(e.bot))
}

// roomHistory is a bounded, in-memory follow-up context keyed only by room ID.
// It is shared by eligible members of that room, never persisted and never
// seeded from ordinary room traffic.
type roomHistory struct {
	mu    sync.Mutex
	rooms map[id.RoomID][]exchange
	now   func() time.Time
}

func newRoomHistory() *roomHistory {
	return &roomHistory{rooms: make(map[id.RoomID][]exchange), now: time.Now}
}

func truncateRunes(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	return string(r[:limit])
}

func (h *roomHistory) Record(room id.RoomID, userText, botText string) {
	if room == "" || userText == "" || botText == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	items := append(h.rooms[room], exchange{
		user: truncateRunes(userText, historyTextChars),
		bot:  truncateRunes(botText, historyTextChars),
		at:   now,
	})
	if len(items) > historyMaxExchanges {
		items = items[len(items)-historyMaxExchanges:]
	}
	items = trimHistoryChars(items)
	h.rooms[room] = items
	for len(h.rooms) > historyMaxRooms {
		oldestRoom := id.RoomID("")
		var oldest time.Time
		for candidate, exchanges := range h.rooms {
			if candidate == room || len(exchanges) == 0 {
				continue
			}
			last := exchanges[len(exchanges)-1].at
			if oldestRoom == "" || last.Before(oldest) {
				oldestRoom, oldest = candidate, last
			}
		}
		if oldestRoom == "" {
			break
		}
		delete(h.rooms, oldestRoom)
	}
}

// Snapshot returns prior exchanges for a room. The current message is not yet
// recorded, so it never appears in its own follow-up context.
func (h *roomHistory) Snapshot(room id.RoomID) []exchange {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(h.now())
	items := h.rooms[room]
	if len(items) == 0 {
		return nil
	}
	items = trimHistoryChars(items)
	out := make([]exchange, len(items))
	copy(out, items)
	return out
}

func (h *roomHistory) pruneLocked(now time.Time) {
	for room, items := range h.rooms {
		kept := items[:0]
		for _, item := range items {
			if now.Sub(item.at) <= historyTTL {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(h.rooms, room)
			continue
		}
		h.rooms[room] = kept
	}
}

func trimHistoryChars(items []exchange) []exchange {
	total := 0
	for _, item := range items {
		total += item.chars()
	}
	for len(items) > 1 && total > historyMaxChars {
		total -= items[0].chars()
		items = items[1:]
	}
	return items
}
