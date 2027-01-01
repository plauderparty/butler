// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

// ReplaceableMessage is a durable message whose first rendering is temporary.
// It can be replaced by the final content or removed. The handle is safe to
// retain across a restart: every decision is stored in the outbox, and only
// the current visible message is ever edited or redacted.
type ReplaceableMessage struct {
	bot  *Bot
	id   string
	opts SendOptions
}

// BeginReplaceableMessage queues a silent waiting message and returns a handle
// for settling it. No homeserver request is made here; delivery and later
// edits use the same durable, encrypted outbox as ordinary messages.
func (b *Bot) BeginReplaceableMessage(
	ctx context.Context,
	roomID id.RoomID,
	text string,
	opts SendOptions,
) (*ReplaceableMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if text == "" {
		return nil, errors.New("replaceable message text is empty")
	}
	content := messageContent(text, opts)
	// The waiting placeholder must not notify users. The final edit changes the
	// message type to an ordinary text message without carrying the placeholder
	// into a push notification.
	content.MsgType = event.MsgNotice
	id, err := b.outbox.enqueueReplaceable(roomID, content, opts.Origin)
	if err != nil {
		return nil, err
	}
	return &ReplaceableMessage{bot: b, id: id, opts: opts}, nil
}

// ID returns the durable lifecycle identifier. It contains no user or room
// metadata and is only used for tests and diagnostics.
func (m *ReplaceableMessage) ID() string {
	if m == nil {
		return ""
	}
	return m.id
}

// Replace records the final text. The first call wins; later calls are ignored
// so the placeholder cannot be mutated by a second response.
func (m *ReplaceableMessage) Replace(ctx context.Context, text string) error {
	if m == nil || m.bot == nil {
		return errors.New("replaceable message is not initialised")
	}
	if text == "" {
		return errors.New("replaceable message text is empty")
	}
	content := messageContent(text, m.opts)
	return m.bot.outbox.settleMessage(ctx, m.id, pb.MessageActionReplace, &content)
}

// Update records progress before the final response. It is silent, coalesced
// and ignored once a final action has been chosen. A progress update never
// prevents the final response from winning.
func (m *ReplaceableMessage) Update(ctx context.Context, text string) error {
	if m == nil || m.bot == nil {
		return errors.New("replaceable message is not initialised")
	}
	if text == "" {
		return errors.New("replaceable message text is empty")
	}
	content := messageContent(text, m.opts)
	// Progress updates must not notify, unlike the final text message.
	content.MsgType = event.MsgNotice
	return m.bot.outbox.updateMessage(ctx, m.id, content)
}

// Remove records that there is no final message. If nothing was delivered yet,
// the queued placeholder is deleted outright and never reaches the room.
func (m *ReplaceableMessage) Remove(ctx context.Context) error {
	if m == nil || m.bot == nil {
		return errors.New("replaceable message is not initialised")
	}
	return m.bot.outbox.settleMessage(ctx, m.id, pb.MessageActionRemove, nil)
}

func (o *Outbox) enqueueReplaceable(roomID id.RoomID, content event.MessageEventContent, origin string) (string, error) {
	rec, err := o.newRecord(o.bot.app, roomID, event.EventMessage, content, origin, pb.MessageReplaceable)
	if err != nil {
		return "", err
	}
	rec.Set(pb.FieldMessageState, pb.MessageOpen)
	if err := o.bot.app.Save(rec); err != nil {
		return "", fmt.Errorf("queue replaceable message: %w", err)
	}
	o.wakeUp()
	return rec.Id, nil
}

// settleMessage records the terminal intent for a replaceable message. The
// transaction coordinates with outbox delivery so exactly one of these happens:
// an unsent placeholder is rewritten, a sent placeholder is edited/redacted,
// or a dead placeholder is bypassed with a normal final message.
func (o *Outbox) settleMessage(
	ctx context.Context,
	messageID, action string,
	content *event.MessageEventContent,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	queued := false
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, messageID)
		if err != nil {
			return fmt.Errorf("find replaceable message: %w", err)
		}
		if rec.GetString(pb.FieldMessageOperation) != pb.MessageReplaceable {
			return errors.New("outbox row is not a replaceable message")
		}
		state := rec.GetString(pb.FieldMessageState)
		if state == pb.MessageSettled || state == pb.MessageFinalizing {
			return nil
		}
		// A response is immutable. Once a terminal action has been chosen,
		// a later cleanup call must not replace or delete the delivered answer.
		if rec.GetString(pb.FieldMessageFinalAction) != "" {
			return nil
		}

		rec.Set(pb.FieldMessageFinalAction, action)
		if content != nil {
			if err := recordutil.SetJSON(rec, pb.FieldMessageFinal, content); err != nil {
				return fmt.Errorf("encode final message: %w", err)
			}
		}

		status := rec.GetString(pb.FieldStatus)
		untouched := rec.GetInt(pb.FieldAttempts) == 0 && status == pb.OutboxPending
		switch {
		case action == pb.MessageActionRemove && untouched:
			// Nothing reached the room, so there is no placeholder to redact.
			return tx.Delete(rec)
		case status == pb.OutboxDead:
			if action == pb.MessageActionReplace && content != nil {
				if err := o.enqueueFinalFallback(tx, rec, *content); err != nil {
					return err
				}
				queued = true
			}
			rec.Set(pb.FieldMessageState, pb.MessageSettled)
		case status == pb.OutboxSent:
			if err := o.enqueueSettlement(tx, rec); err != nil {
				return err
			}
			rec.Set(pb.FieldMessageState, pb.MessageFinalizing)
			queued = true
		case action == pb.MessageActionReplace && untouched && state == pb.MessageOpen:
			// The placeholder has never been attempted. Replace its outgoing
			// payload so the room only ever sees the final response.
			if err := recordutil.SetJSON(rec, pb.FieldContent, *content); err != nil {
				return fmt.Errorf("encode direct final message: %w", err)
			}
			rec.Set(pb.FieldMessageState, pb.MessageDirect)
		default:
			// A send attempt may have reached the homeserver even though this
			// process saw an error. Wait for the idempotent retry to reveal the
			// event ID, then settle against the real placeholder.
		}
		return tx.Save(rec)
	})
	if err != nil {
		return err
	}
	if queued {
		o.wakeUp()
	}
	return nil
}

// updateMessage stores a non-terminal rendering. Before the first send it can
// replace the queued payload directly. Once delivered, a pending progress edit
// is coalesced so at most one unsent update exists per message.
func (o *Outbox) updateMessage(ctx context.Context, messageID string, content event.MessageEventContent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	queued := false
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, messageID)
		if err != nil {
			return fmt.Errorf("find replaceable message: %w", err)
		}
		if rec.GetString(pb.FieldMessageOperation) != pb.MessageReplaceable {
			return errors.New("outbox row is not a replaceable message")
		}
		state := rec.GetString(pb.FieldMessageState)
		if rec.GetString(pb.FieldMessageFinalAction) != "" ||
			(state != pb.MessageOpen && state != pb.MessageSent) {
			return nil
		}
		if state == pb.MessageOpen {
			// The dispatcher may already have claimed the row. In that case an
			// event ID is not known yet, so wait for the next status change.
			if rec.GetString(pb.FieldStatus) != pb.OutboxPending || rec.GetInt(pb.FieldAttempts) != 0 {
				return nil
			}
			if err := recordutil.SetJSON(rec, pb.FieldContent, content); err != nil {
				return fmt.Errorf("encode progress message: %w", err)
			}
			return tx.Save(rec)
		}
		if rec.GetString(pb.FieldSentEventID) == "" {
			return nil
		}
		children, err := tx.FindRecordsByFilter(
			pb.CollectionOutbox,
			pb.FieldMessageParent+" = {:parent} && "+pb.FieldMessageOperation+" = {:edit} && ("+
				pb.Eq(pb.FieldStatus, "pending")+" || "+pb.Eq(pb.FieldStatus, "failed")+")",
			"-"+pb.FieldCreated,
			1,
			0,
			map[string]any{
				"parent":  messageID,
				"edit":    pb.MessageEdit,
				"pending": pb.OutboxPending,
				"failed":  pb.OutboxFailed,
			},
		)
		if err != nil {
			return fmt.Errorf("find progress message: %w", err)
		}
		for i := len(children) - 1; i >= 0; i-- {
			child := children[i]
			switch child.GetString(pb.FieldStatus) {
			case pb.OutboxPending, pb.OutboxFailed:
				if err := recordutil.SetJSON(child, pb.FieldContent, content); err != nil {
					return fmt.Errorf("encode progress message: %w", err)
				}
				return tx.Save(child)
			}
		}
		if err := o.enqueueChild(tx, rec, pb.MessageEdit, &content, id.EventID(rec.GetString(pb.FieldSentEventID))); err != nil {
			return err
		}
		queued = true
		return nil
	})
	if err != nil {
		return err
	}
	if queued {
		o.wakeUp()
	}
	return nil
}

// messageSent completes a successful dispatch and advances the lifecycle.
func (o *Outbox) messageSent(recID string, eventID id.EventID) error {
	queued := false
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, recID)
		if err != nil {
			return err
		}
		rec.Set(pb.FieldStatus, pb.OutboxSent)
		rec.Set(pb.FieldSentEventID, string(eventID))
		rec.Set(pb.FieldLastError, "")
		switch rec.GetString(pb.FieldMessageOperation) {
		case pb.MessageReplaceable:
			if rec.GetString(pb.FieldMessageState) == pb.MessageDirect {
				rec.Set(pb.FieldMessageState, pb.MessageSettled)
				break
			}
			rec.Set(pb.FieldMessageState, pb.MessageSent)
			if rec.GetString(pb.FieldMessageFinalAction) != "" {
				if err := o.enqueueSettlement(tx, rec); err != nil {
					return err
				}
				rec.Set(pb.FieldMessageState, pb.MessageFinalizing)
				queued = true
			}
		case pb.MessageEdit:
			kind, err := o.classifyEdit(tx, rec)
			if err != nil {
				return err
			}
			if kind == editFinal {
				if err := o.settleParent(tx, rec, pb.MessageSettled); err != nil {
					return err
				}
			}
		case pb.MessageRedact:
			if err := o.settleParent(tx, rec, pb.MessageSettled); err != nil {
				return err
			}
		}
		return tx.Save(rec)
	})
	if err != nil {
		return err
	}
	if queued {
		o.wakeUp()
	}
	return nil
}

// messageDead handles permanent dispatch exhaustion without losing the final
// answer: a failed edit is delivered as an ordinary message and the stale
// placeholder is redacted independently.
func (o *Outbox) messageDead(recID string) {
	queued := false
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, recID)
		if err != nil {
			return err
		}
		op := rec.GetString(pb.FieldMessageOperation)
		switch op {
		case pb.MessageReplaceable:
			action := rec.GetString(pb.FieldMessageFinalAction)
			if action == pb.MessageActionReplace {
				var final event.MessageEventContent
				recordutil.DecodeJSON(rec, pb.FieldMessageFinal, &final)
				if final.Body != "" {
					if err := o.enqueueFinalFallback(tx, rec, final); err != nil {
						return err
					}
					queued = true
				}
			}
			if action != "" {
				rec.Set(pb.FieldMessageState, pb.MessageSettled)
			}
			return tx.Save(rec)
		case pb.MessageEdit:
			kind, err := o.classifyEdit(tx, rec)
			if err != nil {
				return err
			}
			if kind != editFinal {
				// Progress is best-effort. A failed status edit must never
				// trigger the final-answer fallback or redact the placeholder.
				return nil
			}
			parent, err := tx.FindRecordById(pb.CollectionOutbox, rec.GetString(pb.FieldMessageParent))
			if err != nil {
				return err
			}
			var answer event.MessageEventContent
			recordutil.DecodeJSON(parent, pb.FieldMessageFinal, &answer)
			if answer.Body != "" {
				if err := o.enqueueFinalFallback(tx, parent, answer); err != nil {
					return err
				}
				queued = true
			}
			if target := parent.GetString(pb.FieldSentEventID); target != "" {
				if err := o.enqueueRedaction(tx, parent, id.EventID(target)); err != nil {
					return err
				}
				queued = true
			}
			parent.Set(pb.FieldMessageState, pb.MessageSettled)
			return tx.Save(parent)
		case pb.MessageRedact:
			parent, err := tx.FindRecordById(pb.CollectionOutbox, rec.GetString(pb.FieldMessageParent))
			if err != nil {
				return err
			}
			parent.Set(pb.FieldMessageState, pb.MessageSettled)
			return tx.Save(parent)
		}
		return nil
	})
	if err != nil {
		o.log.Warn().Err(err).Str("outbox_id", recID).Msg("failed to settle dead replaceable message")
	}
	if queued {
		o.wakeUp()
	}
}

// reconcileOpenReplaceables removes placeholders whose interaction ended with
// the previous process. A turn cannot resume after restart, so an open
// lifecycle can never receive a real response. Lifecycles already finalising
// retain their saved answer and continue through the normal outbox path.
func (o *Outbox) reconcileOpenReplaceables(ctx context.Context) {
	for {
		records, err := o.bot.app.FindRecordsByFilter(
			pb.CollectionOutbox,
			pb.Eq(pb.FieldMessageOperation, "replaceable")+" && ("+
				pb.Eq(pb.FieldMessageState, "open")+" || "+pb.Eq(pb.FieldMessageState, "sent")+")"+
				" && "+pb.FieldMessageFinalAction+" = ''",
			pb.FieldCreated,
			100,
			0,
			map[string]any{
				"replaceable": pb.MessageReplaceable,
				"open":        pb.MessageOpen,
				"sent":        pb.MessageSent,
			},
		)
		if err != nil {
			o.log.Warn().Err(err).Msg("failed to find abandoned temporary messages")
			return
		}
		if len(records) == 0 {
			return
		}
		for _, rec := range records {
			if err := o.settleMessage(ctx, rec.Id, pb.MessageActionRemove, nil); err != nil {
				o.log.Warn().Err(err).Str("outbox_id", rec.Id).Msg("failed to remove abandoned temporary message")
				return
			}
		}
	}
}

func (o *Outbox) enqueueSettlement(tx core.App, root *core.Record) error {
	target := root.GetString(pb.FieldSentEventID)
	if target == "" {
		return errors.New("replaceable message has no sent event ID")
	}
	switch root.GetString(pb.FieldMessageFinalAction) {
	case pb.MessageActionReplace:
		var final event.MessageEventContent
		recordutil.DecodeJSON(root, pb.FieldMessageFinal, &final)
		if final.Body == "" {
			return errors.New("replaceable message has no final content")
		}
		return o.enqueueChild(tx, root, pb.MessageEdit, &final, id.EventID(target))
	case pb.MessageActionRemove:
		return o.enqueueChild(tx, root, pb.MessageRedact, nil, id.EventID(target))
	default:
		return errors.New("replaceable message has no final action")
	}
}

func (o *Outbox) enqueueChild(
	tx core.App,
	root *core.Record,
	operation string,
	content *event.MessageEventContent,
	target id.EventID,
) error {
	if target == "" {
		return errors.New("replaceable message target is empty")
	}
	evtType := event.EventRedaction
	if operation == pb.MessageEdit {
		if content == nil {
			return errors.New("edit has no content")
		}
		evtType = event.EventMessage
	}
	rec, err := o.newRecord(
		tx,
		id.RoomID(root.GetString(pb.FieldRoomID)),
		evtType,
		content,
		root.GetString(pb.FieldCreatedBy),
		operation,
	)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldMessageParent, root.Id)
	rec.Set(pb.FieldMessageTarget, string(target))
	return tx.Save(rec)
}

func (o *Outbox) enqueueRedaction(tx core.App, root *core.Record, target id.EventID) error {
	return o.enqueueChild(tx, root, pb.MessageRedact, nil, target)
}

func (o *Outbox) enqueueFinalFallback(tx core.App, root *core.Record, content event.MessageEventContent) error {
	rec, err := o.newRecord(
		tx,
		id.RoomID(root.GetString(pb.FieldRoomID)),
		event.EventMessage,
		content,
		root.GetString(pb.FieldCreatedBy),
		pb.MessageSend,
	)
	if err != nil {
		return err
	}
	return tx.Save(rec)
}

// editKind classifies an edit against its parent's chosen final action. The
// parent is authoritative, so a late progress retry can never be mistaken for
// the answer or overwrite a final replacement/removal.
type editKind uint8

const (
	editProgress editKind = iota
	editFinal
	editSuperseded
)

func (o *Outbox) classifyEdit(tx core.App, child *core.Record) (editKind, error) {
	parent, err := tx.FindRecordById(pb.CollectionOutbox, child.GetString(pb.FieldMessageParent))
	if err != nil {
		return editProgress, err
	}
	switch parent.GetString(pb.FieldMessageFinalAction) {
	case "":
		return editProgress, nil
	case pb.MessageActionReplace:
		var want, got event.MessageEventContent
		recordutil.DecodeJSON(parent, pb.FieldMessageFinal, &want)
		recordutil.DecodeJSON(child, pb.FieldContent, &got)
		if want.Body != "" && want.Body == got.Body && want.MsgType == got.MsgType {
			return editFinal, nil
		}
		return editSuperseded, nil
	default:
		return editSuperseded, nil
	}
}

func (o *Outbox) settleParent(tx core.App, child *core.Record, state string) error {
	parentID := child.GetString(pb.FieldMessageParent)
	if parentID == "" {
		return nil
	}
	parent, err := tx.FindRecordById(pb.CollectionOutbox, parentID)
	if err != nil {
		return err
	}
	parent.Set(pb.FieldMessageState, state)
	return tx.Save(parent)
}
