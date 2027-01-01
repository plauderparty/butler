// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"sync"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	stickyDecryptCacheLimit = 512
	stickyDecryptCacheTTL   = 2 * time.Minute
)

type stickyDecryptEntry struct {
	sticky *event.Sticky
	at     time.Time
}

// stickyDecryptCache preserves the outer MSC4354 sticky duration across
// protocol decryption. The dependency builds a new decrypted event and copies
// unsigned data but not the top-level sticky field.
type stickyDecryptCache struct {
	mu      sync.Mutex
	entries map[id.EventID]stickyDecryptEntry
}

func (c *stickyDecryptCache) stash(evt *event.Event) {
	if evt == nil || evt.ID == "" || evt.Sticky == nil || evt.Type.Type != event.EventEncrypted.Type {
		return
	}
	sticky := *evt.Sticky
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[id.EventID]stickyDecryptEntry)
	}
	now := time.Now()
	if len(c.entries) >= stickyDecryptCacheLimit {
		for eventID, entry := range c.entries {
			if now.Sub(entry.at) > stickyDecryptCacheTTL {
				delete(c.entries, eventID)
			}
		}
		if len(c.entries) >= stickyDecryptCacheLimit {
			clear(c.entries)
		}
	}
	c.entries[evt.ID] = stickyDecryptEntry{sticky: &sticky, at: now}
}

func (c *stickyDecryptCache) restore(evt *event.Event) {
	if evt == nil || evt.ID == "" {
		return
	}
	c.mu.Lock()
	entry, ok := c.entries[evt.ID]
	if ok {
		delete(c.entries, evt.ID)
	}
	c.mu.Unlock()
	if ok && evt.Sticky == nil {
		sticky := *entry.sticky
		evt.Sticky = &sticky
	}
}
