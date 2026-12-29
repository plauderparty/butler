// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upReplaceableOutbox, downReplaceableOutbox, "1795890001_replaceable_outbox.go")
}

// upReplaceableOutbox extends the durable outbox with replaceable-message
// metadata. It is deliberately an incremental migration because deployed
// outboxes contain queued user messages that cannot be discarded.
func upReplaceableOutbox(app core.App) error {
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return err
	}
	for _, field := range []core.Field{
		selectOne(pb.FieldMessageOperation, pb.MessageSend, pb.MessageReplaceable, pb.MessageEdit, pb.MessageRedact),
		selectOne(pb.FieldMessageState, pb.MessageOpen, pb.MessageSent, pb.MessageDirect, pb.MessageFinalizing, pb.MessageSettled),
		text(pb.FieldMessageParent, false),
		selectOne(pb.FieldMessageFinalAction, pb.MessageActionReplace, pb.MessageActionRemove),
		jsonField(pb.FieldMessageFinal),
		text(pb.FieldMessageTarget, false),
	} {
		if outbox.Fields.GetByName(field.GetName()) == nil {
			outbox.Fields.Add(field)
		}
	}
	index := "CREATE INDEX `idx_outbox_message_parent` ON `" + pb.CollectionOutbox + "` (`" + pb.FieldMessageParent + "`)"
	if !slices.Contains(outbox.Indexes, index) {
		outbox.Indexes = append(outbox.Indexes, index)
	}
	return app.Save(outbox)
}

func downReplaceableOutbox(app core.App) error {
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return nil
	}
	index := "CREATE INDEX `idx_outbox_message_parent` ON `" + pb.CollectionOutbox + "` (`" + pb.FieldMessageParent + "`)"
	for i := len(outbox.Indexes) - 1; i >= 0; i-- {
		if outbox.Indexes[i] == index {
			outbox.Indexes = append(outbox.Indexes[:i], outbox.Indexes[i+1:]...)
		}
	}
	for _, field := range []string{
		pb.FieldMessageOperation,
		pb.FieldMessageState,
		pb.FieldMessageParent,
		pb.FieldMessageFinalAction,
		pb.FieldMessageFinal,
		pb.FieldMessageTarget,
	} {
		outbox.Fields.RemoveByName(field)
	}
	return app.Save(outbox)
}
