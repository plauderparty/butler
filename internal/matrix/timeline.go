// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// TimelineEvent is a transient, decrypted view of one timeline event. It is
// intentionally never persisted: Matrix remains the source of truth and a
// caller must treat a missing or unreadable room as unavailable.
type TimelineEvent struct {
	ID        id.EventID
	Sender    id.UserID
	Type      string
	Timestamp time.Time
	Content   json.RawMessage
	Redacted  bool
}

// Timeline is one bounded backwards scan of room history. Complete is false
// when the configured event or page budget prevented reaching the start.
type Timeline struct {
	Events   []TimelineEvent
	Complete bool
}

// RoomTimeline reads recent room history and decrypts encrypted events when
// E2EE is available. It does not persist or cache the result.
func (b *Bot) RoomTimeline(ctx context.Context, roomID id.RoomID, maxEvents int) (Timeline, error) {
	if roomID == "" {
		return Timeline{}, errors.New("room is required")
	}
	if maxEvents <= 0 {
		maxEvents = 10000
	}
	if maxEvents > 20000 {
		maxEvents = 20000
	}
	cli := b.Client()
	if cli == nil {
		return Timeline{}, errors.New("matrix client is not connected")
	}
	const pageSize = 100
	const maxPages = 100
	from := ""
	out := make([]TimelineEvent, 0, min(maxEvents, 1000))
	for page := 0; page < maxPages && len(out) < maxEvents; page++ {
		if err := ctx.Err(); err != nil {
			return Timeline{Events: out}, err
		}
		callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		resp, err := cli.Messages(callCtx, roomID, from, "", mautrix.DirectionBackward, nil, pageSize)
		cancel()
		if err != nil {
			return Timeline{Events: out}, err
		}
		if resp == nil {
			break
		}
		if len(resp.Chunk) == 0 {
			return Timeline{Events: out, Complete: resp.End == "" || resp.End == from}, nil
		}
		for _, evt := range resp.Chunk {
			if evt == nil {
				continue
			}
			if evt.RoomID == "" {
				evt.RoomID = roomID
			}
			if evt.Type == event.EventEncrypted {
				b.cryptoMu.RLock()
				helper := b.crypto
				b.cryptoMu.RUnlock()
				if helper != nil {
					if decrypted, derr := helper.Decrypt(ctx, evt); derr == nil && decrypted != nil {
						evt = decrypted
					}
				}
			}
			var content json.RawMessage
			if evt.Content.Raw != nil {
				if encoded, err := json.Marshal(evt.Content.Raw); err == nil {
					content = encoded
				}
			}
			out = append(out, TimelineEvent{
				ID:        evt.ID,
				Sender:    evt.Sender,
				Type:      evt.Type.Type,
				Timestamp: time.UnixMilli(evt.Timestamp),
				Content:   content,
				Redacted:  evt.Unsigned.RedactedBecause != nil,
			})
			if len(out) >= maxEvents {
				return Timeline{Events: out, Complete: false}, nil
			}
		}
		if resp.End == "" || resp.End == from {
			return Timeline{Events: out, Complete: true}, nil
		}
		from = resp.End
	}
	return Timeline{Events: out, Complete: false}, nil
}
