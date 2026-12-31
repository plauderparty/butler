// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"html"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// DeliveryGuard decides whether a conditional notification may still be sent.
// A nil error with skip=true settles the obligation without sending. An error
// means eligibility cannot be established right now and the outbox retries.
type DeliveryGuard interface {
	CheckDelivery(ctx context.Context, roomID id.RoomID, recipient id.UserID, feature string) (skip bool, reason string, err error)
}

// SetDeliveryGuard installs the framework's conditional-delivery check. It is
// called once during startup before the outbox begins dispatching.
func (b *Bot) SetDeliveryGuard(guard DeliveryGuard) {
	b.deliveryMu.Lock()
	b.delivery = guard
	b.deliveryMu.Unlock()
}

func (b *Bot) deliveryGuard() DeliveryGuard {
	b.deliveryMu.RLock()
	defer b.deliveryMu.RUnlock()
	return b.delivery
}

// CurrentMembership reads one membership directly from the homeserver. A
// forbidden or missing state means the room or membership is unavailable;
// network and server failures remain errors so callers can retry.
func (b *Bot) CurrentMembership(ctx context.Context, roomID id.RoomID, userID id.UserID) (event.Membership, bool, error) {
	cli := b.Client()
	if cli == nil {
		return "", false, errors.New("matrix client is not connected")
	}
	var content event.MemberEventContent
	if err := cli.StateEvent(ctx, roomID, event.StateMember, string(userID), &content); err != nil {
		if errors.Is(err, mautrix.MNotFound) || errors.Is(err, mautrix.MForbidden) {
			return "", false, nil
		}
		return "", false, err
	}
	if content.Membership == "" {
		return "", false, errors.New("homeserver returned an empty membership state")
	}
	return content.Membership, true, nil
}

// QueueMentionInTx transfers one feature notification into the outbox inside
// the caller's transaction. The feature supplies only plain text; Butler owns
// the mention markup and the m.mentions target so content can never ping
// another user or inject HTML.
func mentionContent(recipient id.UserID, lead, text string) event.MessageEventContent {
	localpart, _, _ := strings.Cut(strings.TrimPrefix(string(recipient), "@"), ":")
	mention := "@" + localpart
	body := mention
	formatted := `<a href="https://matrix.to/#/` + html.EscapeString(string(recipient)) + `">` +
		html.EscapeString(mention) + `</a>`
	if lead != "" {
		body += " " + lead
		formatted += " " + html.EscapeString(lead)
	}
	if text != "" {
		body += "\n\n" + text
		formatted += "<br><br>" + html.EscapeString(text)
	}
	return event.MessageEventContent{
		MsgType:       event.MsgText,
		Body:          body,
		Format:        event.FormatHTML,
		FormattedBody: formatted,
		Mentions:      &event.Mentions{UserIDs: []id.UserID{recipient}},
	}
}

func (b *Bot) QueueMentionInTx(
	tx core.App,
	roomID id.RoomID,
	recipient id.UserID,
	feature, lead, text string,
) error {
	content := mentionContent(recipient, lead, text)
	_, err := b.outbox.EnqueueInTx(tx, roomID, event.EventMessage, content, "scheduled", EnqueueOptions{
		Recipient: recipient,
		Feature:   feature,
	})
	return err
}

// SendMention queues a plain feature message that directly mentions one
// recipient. HTML and m.mentions are built here so callers cannot inject
// mention markup or ping another account.
func (b *Bot) SendMention(
	ctx context.Context,
	roomID id.RoomID,
	recipient id.UserID,
	lead, text string,
	onDelivery func(DeliveryOutcome),
) (string, error) {
	content := mentionContent(recipient, lead, text)
	return b.outbox.Enqueue(roomID, event.EventMessage, content, "feature", EnqueueOptions{onDelivery: onDelivery})
}

// WakeOutbox asks the dispatcher to look for new rows immediately.
func (b *Bot) WakeOutbox() {
	if b.outbox != nil {
		b.outbox.wakeUp()
	}
}
