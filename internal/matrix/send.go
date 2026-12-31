// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// SendOptions customises an outgoing message.
type SendOptions struct {
	HTML       string
	Mentions   []id.UserID
	Origin     string
	Notice     bool
	ReplyTo    id.EventID
	ThreadRoot id.EventID
	// OnDelivery reports the terminal delivery result to an in-process caller.
	// It is not persisted and is lost on restart.
	OnDelivery func(DeliveryOutcome)
}

// SendText queues a plain text message in the outbox and returns its
// transaction ID. Delivery happens asynchronously and retries survive restarts.
func (b *Bot) SendText(ctx context.Context, roomID id.RoomID, text string, opts ...SendOptions) (string, error) {
	o := SendOptions{}
	if len(opts) > 0 {
		o = opts[0]
	}
	content := messageContent(text, o)
	origin := o.Origin
	if origin == "" {
		origin = "bot"
	}
	return b.outbox.Enqueue(roomID, event.EventMessage, content, origin, EnqueueOptions{onDelivery: o.OnDelivery})
}

func messageContent(text string, o SendOptions) event.MessageEventContent {
	content := event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    text,
	}
	if o.Notice {
		content.MsgType = event.MsgNotice
	}
	if o.HTML != "" {
		content.Format = event.FormatHTML
		content.FormattedBody = o.HTML
	}
	if len(o.Mentions) > 0 {
		content.Mentions = &event.Mentions{UserIDs: o.Mentions}
	}
	if o.ThreadRoot != "" {
		content.RelatesTo = &event.RelatesTo{
			Type:      event.RelThread,
			EventID:   o.ThreadRoot,
			InReplyTo: &event.InReplyTo{EventID: o.ReplyTo},
		}
		if o.ReplyTo == "" {
			content.RelatesTo.InReplyTo = nil
		}
	} else if o.ReplyTo != "" {
		content.RelatesTo = &event.RelatesTo{InReplyTo: &event.InReplyTo{EventID: o.ReplyTo}}
	}
	return content
}

// Reply sends a threaded-free reply to an event.
func (b *Bot) Reply(ctx context.Context, evt *event.Event, text string, opts ...SendOptions) (string, error) {
	o := SendOptions{}
	if len(opts) > 0 {
		o = opts[0]
	}
	o.ReplyTo = evt.ID
	return b.SendText(ctx, evt.RoomID, text, o)
}
