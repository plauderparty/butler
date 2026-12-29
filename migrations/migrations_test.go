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
		pb.CollectionSettings, pb.CollectionState, pb.CollectionUsers,
		pb.CollectionRooms, pb.CollectionRoomMembers, pb.CollectionInbox,
		pb.CollectionOutbox, pb.CollectionCryptoStatus,
		pb.CollectionFeatureSettings, pb.CollectionFeaturePolicies, pb.CollectionFeatureState, pb.CollectionFrameworkJobs,
	} {
		if _, err := app.FindCollectionByNameOrId(name); err != nil {
			t.Errorf("missing collection %s: %v", name, err)
		}
	}
	for _, name := range []string{pb.CollectionSettings, pb.CollectionFeatureSettings, pb.CollectionFeaturePolicies, pb.CollectionFeatureState, pb.CollectionFrameworkJobs} {
		c, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			t.Fatal(err)
		}
		if c.ListRule != nil || c.ViewRule != nil || c.CreateRule != nil || c.UpdateRule != nil || c.DeleteRule != nil {
			t.Errorf("%s must be superuser-only", name)
		}
	}
}
