// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/plauderparty/butler/internal/pb"
)

func TestBaselineSchema(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	for _, name := range []string{
		pb.CollectionSettings, pb.CollectionState, pb.CollectionInbox,
		pb.CollectionOutbox, pb.CollectionCryptoStatus,
		pb.CollectionFeatureSettings, pb.CollectionFeaturePolicies, pb.CollectionFeatureState, pb.CollectionFrameworkJobs,
		pb.CollectionScheduled,
	} {
		if _, err := app.FindCollectionByNameOrId(name); err != nil {
			t.Errorf("missing collection %s: %v", name, err)
		}
	}
	for _, name := range []string{"matrix_users", "matrix_rooms", "room_members"} {
		if _, err := app.FindCollectionByNameOrId(name); err == nil {
			t.Errorf("legacy Matrix mirror collection %s still exists", name)
		}
	}
	outbox, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		pb.FieldMessageOperation, pb.FieldMessageState, pb.FieldMessageParent,
		pb.FieldMessageFinalAction, pb.FieldMessageFinal, pb.FieldMessageTarget,
		pb.FieldDeliveryRecipient, pb.FieldDeliveryFeature,
	} {
		if outbox.Fields.GetByName(field) == nil {
			t.Errorf("outbox is missing replaceable-message field %s", field)
		}
	}
	for _, name := range []string{
		pb.CollectionSettings, pb.CollectionState, pb.CollectionInbox, pb.CollectionOutbox,
		pb.CollectionCryptoStatus, pb.CollectionFeatureSettings, pb.CollectionFeaturePolicies,
		pb.CollectionFeatureState, pb.CollectionFrameworkJobs, pb.CollectionScheduled,
	} {
		c, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			t.Fatal(err)
		}
		if c.ListRule != nil || c.ViewRule != nil || c.CreateRule != nil || c.UpdateRule != nil || c.DeleteRule != nil {
			t.Errorf("%s must be superuser-only", name)
		}
	}
}
