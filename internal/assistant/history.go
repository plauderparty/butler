// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"sync"
	"time"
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

// conversationHistory is bounded, in-memory follow-up context keyed by the
// framework's conversation scope. Originator features get an actor-scoped
// key; features that explicitly opt into shared chat get a room/feature key.
type conversationHistory struct {
	mu       sync.Mutex
	convos   map[string][]exchange
	now      func() time.Time
	capacity int
}

func newConversationHistory() *conversationHistory {
	return &conversationHistory{convos: make(map[string][]exchange), now: time.Now, capacity: historyMaxRooms}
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

func (h *conversationHistory) Record(conversation, userText, botText string) {
	if conversation == "" || userText == "" || botText == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	items := append(h.convos[conversation], exchange{
		user: truncateRunes(userText, historyTextChars),
		bot:  truncateRunes(botText, historyTextChars),
		at:   now,
	})
	if len(items) > historyMaxExchanges {
		items = items[len(items)-historyMaxExchanges:]
	}
	items = trimHistoryChars(items)
	h.convos[conversation] = items
	for len(h.convos) > h.capacity {
		oldestKey := ""
		var oldest time.Time
		for key, exchanges := range h.convos {
			if key == conversation || len(exchanges) == 0 {
				continue
			}
			last := exchanges[len(exchanges)-1].at
			if oldestKey == "" || last.Before(oldest) {
				oldestKey, oldest = key, last
			}
		}
		if oldestKey == "" {
			break
		}
		delete(h.convos, oldestKey)
	}
}

func (h *conversationHistory) Snapshot(conversation string) []exchange {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(h.now())
	items := h.convos[conversation]
	if len(items) == 0 {
		return nil
	}
	items = trimHistoryChars(items)
	out := make([]exchange, len(items))
	copy(out, items)
	return out
}

func (h *conversationHistory) pruneLocked(now time.Time) {
	for key, items := range h.convos {
		kept := items[:0]
		for _, item := range items {
			if now.Sub(item.at) <= historyTTL {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(h.convos, key)
			continue
		}
		h.convos[key] = kept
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
