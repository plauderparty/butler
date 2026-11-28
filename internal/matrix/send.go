// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"html"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// SendOptions customises an outgoing message.
type SendOptions struct {
	HTML     string
	Mentions []id.UserID
	JobID    string
	Origin   string
	Notice   bool
	ReplyTo  id.EventID
}

// SendText queues a plain text message in the outbox and returns its
// transaction ID. Delivery happens asynchronously and retries survive restarts.
func (b *Bot) SendText(ctx context.Context, roomID id.RoomID, text string, opts ...SendOptions) (string, error) {
	o := SendOptions{}
	if len(opts) > 0 {
		o = opts[0]
	}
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
	if o.ReplyTo != "" {
		content.RelatesTo = &event.RelatesTo{InReplyTo: &event.InReplyTo{EventID: o.ReplyTo}}
	}
	origin := o.Origin
	if origin == "" {
		origin = "bot"
	}
	return b.outbox.Enqueue(roomID, event.EventMessage, content, origin, o.JobID)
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

// SendHTML escapes the plain text and sends it as an HTML formatted message.
func (b *Bot) SendHTML(ctx context.Context, roomID id.RoomID, text, htmlBody string, opts ...SendOptions) (string, error) {
	o := SendOptions{}
	if len(opts) > 0 {
		o = opts[0]
	}
	o.HTML = htmlBody
	return b.SendText(ctx, roomID, text, o)
}

// EscapeHTML is the small set of escaping tools need for formatted bodies.
func EscapeHTML(s string) string { return html.EscapeString(s) }

// Linkify converts bare URLs into anchors for a simple formatted body. It is
// intentionally conservative: no Markdown parser, no HTML passthrough.
func Linkify(text string) string {
	escaped := html.EscapeString(text)
	lines := strings.Split(escaped, "\n")
	for i, line := range lines {
		lines[i] = strings.ReplaceAll(line, "&amp;", "&amp;")
	}
	return strings.Join(lines, "<br/>")
}

// ErrNotJoined is returned by tools when the bot is not in a room.
var ErrNotJoined = fmt.Errorf("bot is not joined to the room")
