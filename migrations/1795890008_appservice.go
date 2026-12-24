// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

const legacyMatrixAuthCollection = "matrix_auth"

func init() {
	m.Register(upAppserviceSchema, downAppserviceSchema, "1795890008_appservice.go")
}

// upAppserviceSchema adds the room-admin invite mode to existing databases and
// removes the legacy interactive login credential collection.
func upAppserviceSchema(app core.App) error {
	for _, field := range []string{
		pb.FieldInviteSpaceMode,
		pb.FieldInviteRoomMode,
		pb.FieldInviteDMMode,
		pb.FieldInviteCallMode,
	} {
		if err := addSelectValue(app, pb.CollectionSettings, field, "admin"); err != nil {
			return err
		}
	}
	if err := addSelectValue(app, pb.CollectionInbox, pb.FieldSource, "transaction"); err != nil {
		return err
	}
	return dropCollection(app, legacyMatrixAuthCollection)
}

func downAppserviceSchema(app core.App) error {
	for _, field := range []string{
		pb.FieldInviteSpaceMode,
		pb.FieldInviteRoomMode,
		pb.FieldInviteDMMode,
		pb.FieldInviteCallMode,
	} {
		if err := removeSelectValue(app, pb.CollectionSettings, field, "admin"); err != nil {
			return err
		}
	}
	if err := removeSelectValue(app, pb.CollectionInbox, pb.FieldSource, "transaction"); err != nil {
		return err
	}
	return nil
}

func addSelectValue(app core.App, collection, field, value string) error {
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return err
	}
	f, ok := c.Fields.GetByName(field).(*core.SelectField)
	if !ok || f == nil || slices.Contains(f.Values, value) {
		return nil
	}
	f.Values = append(f.Values, value)
	return app.Save(c)
}

func removeSelectValue(app core.App, collection, field, value string) error {
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return err
	}
	f, ok := c.Fields.GetByName(field).(*core.SelectField)
	if !ok || f == nil {
		return nil
	}
	idx := slices.Index(f.Values, value)
	if idx < 0 {
		return nil
	}
	f.Values = slices.Delete(f.Values, idx, idx+1)
	return app.Save(c)
}
