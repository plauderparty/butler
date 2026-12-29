// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

const replaceableOutboxParentIndex = "idx_outbox_message_parent"

func init() {
	m.Register(upReplaceableOutbox, downReplaceableOutbox, "1795890001_replaceable_outbox.go")
}

func replaceableOutboxFields() []core.Field {
	return []core.Field{
		selectOne(pb.FieldMessageOperation, pb.MessageSend, pb.MessageReplaceable, pb.MessageEdit, pb.MessageRedact),
		selectOne(pb.FieldMessageState, pb.MessageOpen, pb.MessageSent, pb.MessageDirect, pb.MessageFinalizing, pb.MessageSettled),
		text(pb.FieldMessageParent, false),
		selectOne(pb.FieldMessageFinalAction, pb.MessageActionReplace, pb.MessageActionRemove),
		jsonField(pb.FieldMessageFinal),
		text(pb.FieldMessageTarget, false),
	}
}

// upReplaceableOutbox extends the durable outbox with replaceable-message
// metadata. It is deliberately an incremental migration because deployed
// outboxes contain queued user messages that cannot be discarded.
func upReplaceableOutbox(app core.App) error {
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return err
	}
	for _, field := range replaceableOutboxFields() {
		if outbox.Fields.GetByName(field.GetName()) == nil {
			outbox.Fields.Add(field)
		}
	}
	outbox.AddIndex(replaceableOutboxParentIndex, false, pb.FieldMessageParent, "")
	return app.Save(outbox)
}

func downReplaceableOutbox(app core.App) error {
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return nil
	}
	outbox.RemoveIndex(replaceableOutboxParentIndex)
	for _, field := range replaceableOutboxFields() {
		outbox.Fields.RemoveByName(field.GetName())
	}
	return app.Save(outbox)
}
