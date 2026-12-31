// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const maxObservedBodyRunes = 4096

// ObservedMedia is the attachment metadata visible without downloading or
// decrypting the media itself. Size is the server-declared byte length.
type ObservedMedia struct {
	Type      string
	MIME      string
	Size      int64
	Encrypted bool
}

// ObservedMessage is one live message handed to a feature. It is disposable
// observation: callers may keep bounded in-memory windows, but must not copy
// it into PocketBase or another durable cache.
type ObservedMessage struct {
	EventID    id.EventID
	RoomID     id.RoomID
	Sender     id.UserID
	ReceivedAt time.Time
	Body       string
	Media      []ObservedMedia
	EditTarget id.EventID
}

// MessageObserver consumes live messages. It runs synchronously on the sync
// path, so implementations must be fast, bounded and must not perform network
// or database I/O.
type MessageObserver func(context.Context, ObservedMessage)

type registeredMessageObserver struct {
	feature  string
	observer MessageObserver
}

// ObserveMessages registers one live-message observer for this feature.
func (h *Host) ObserveMessages(observer MessageObserver) {
	if h == nil || h.registry == nil || observer == nil {
		return
	}
	h.registry.AddMessageObserver(h.key, observer)
}

func (r *Registry) AddMessageObserver(feature string, observer MessageObserver) {
	if observer == nil {
		return
	}
	r.mu.Lock()
	r.messageObservers = append(r.messageObservers, registeredMessageObserver{feature: feature, observer: observer})
	r.mu.Unlock()
}

// ObserveMessage is installed on the Matrix dispatcher by the composition
// root. It converts one decrypted Matrix event into the neutral framework view
// and offers it to every feature observer. No storage or network work occurs
// here.
func (r *Registry) ObserveMessage(ctx context.Context, evt *event.Event) {
	observation, ok := observeMatrixMessage(evt, time.Now().UTC())
	if !ok {
		return
	}
	r.mu.RLock()
	observers := append([]registeredMessageObserver(nil), r.messageObservers...)
	r.mu.RUnlock()
	for _, item := range observers {
		func() {
			defer func() {
				_ = recover()
			}()
			item.observer(ctx, observation)
		}()
	}
}

func observeMatrixMessage(evt *event.Event, received time.Time) (ObservedMessage, bool) {
	if evt == nil || evt.Type != event.EventMessage || evt.StateKey != nil || evt.RoomID == "" || evt.Sender == "" || evt.ID == "" {
		return ObservedMessage{}, false
	}
	raw := map[string]any(evt.Content.Raw)
	if len(raw) == 0 {
		return ObservedMessage{}, false
	}
	rel, _ := raw["m.relates_to"].(map[string]any)
	editTarget := id.EventID("")
	if relType, _ := rel["rel_type"].(string); relType == "m.replace" {
		if rawID, _ := rel["event_id"].(string); rawID != "" {
			editTarget = id.EventID(rawID)
		}
		if replacement, ok := raw["m.new_content"].(map[string]any); ok {
			raw = replacement
		}
	}
	msgType, _ := raw["msgtype"].(string)
	observation := ObservedMessage{
		EventID: evt.ID, RoomID: evt.RoomID, Sender: evt.Sender,
		ReceivedAt: received, EditTarget: id.EventID(editTarget),
	}
	switch msgType {
	case "m.text", "m.notice", "m.emote":
		body, _ := raw["body"].(string)
		if rel != nil {
			if _, isReply := rel["m.in_reply_to"]; isReply {
				body = stripReplyFallback(body)
			}
		}
		observation.Body = truncateRunes(strings.TrimSpace(body), maxObservedBodyRunes)
	case "m.image", "m.file", "m.audio", "m.video":
		if _, hasURL := raw["url"]; !hasURL {
			if _, hasFile := raw["file"]; !hasFile {
				return ObservedMessage{}, false
			}
		}
		media := ObservedMedia{Type: msgType}
		if _, encrypted := raw["file"]; encrypted {
			media.Encrypted = true
		}
		if info, ok := raw["info"].(map[string]any); ok {
			media.MIME, _ = info["mimetype"].(string)
			media.Size = jsonInt64(info["size"])
		}
		observation.Media = []ObservedMedia{media}
	default:
		return ObservedMessage{}, false
	}
	if observation.Body == "" && len(observation.Media) == 0 {
		return ObservedMessage{}, false
	}
	return observation, true
}

func stripReplyFallback(body string) string {
	lines := strings.Split(body, "\n")
	for len(lines) > 0 {
		trimmed := strings.TrimSpace(lines[0])
		if strings.HasPrefix(trimmed, ">") {
			lines = lines[1:]
			continue
		}
		if trimmed == "" {
			lines = lines[1:]
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func jsonInt64(value any) int64 {
	switch v := value.(type) {
	case nil:
		return 0
	case json.Number:
		n, _ := v.Int64()
		return n
	case float64:
		if v < 0 {
			return 0
		}
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	default:
		return 0
	}
}
