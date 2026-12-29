// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// RemoveSpaceChild removes one m.space.child state event from a parent Space
// by sending the spec-defined empty content object. The local room cache is
// updated immediately after the homeserver accepts the state change so
// follow/cleanup features do not act on stale hierarchy data.
func (b *Bot) RemoveSpaceChild(ctx context.Context, parentID, childID id.RoomID) error {
	if parentID == "" || childID == "" {
		return errors.New("parent and child room IDs are required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := cli.SendStateEvent(sendCtx, parentID, event.StateSpaceChild, string(childID), map[string]any{})
	if err != nil {
		return err
	}
	eventID := id.EventID("")
	if resp != nil {
		eventID = resp.EventID
	}
	stateKey := string(childID)
	content := event.Content{Raw: map[string]any{}, VeryRaw: []byte("{}")}
	_ = content.ParseRaw(event.StateSpaceChild)
	evt := &event.Event{
		ID:        eventID,
		RoomID:    parentID,
		Sender:    b.UserID(),
		StateKey:  &stateKey,
		Type:      event.StateSpaceChild,
		Timestamp: time.Now().UnixMilli(),
		Content:   content,
	}
	b.applyStateGuarded(evt)
	b.publishStateEvent(ctx, evt)
	return nil
}
