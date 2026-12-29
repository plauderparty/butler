// SPDX-License-Identifier: GPL-3.0-or-later

package forcedjoin_test

import (
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestAvailabilityRequiresAdminEndpoint(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	ok, err := svc.Availability(t.Context())
	if ok || err == nil || !forcedjoin.IsCapabilityError(err) {
		t.Fatalf("unavailable admin API = %v, %v", ok, err)
	}
}

func TestJoinAuthFailureIsCapabilityFailure(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	hs.SetAdminJoinStatus(403)
	err := svc.JoinLocalUser(t.Context(), id.RoomID("!room:test"), fx.Bot.UserID())
	if err == nil || !forcedjoin.IsCapabilityError(err) {
		t.Fatalf("auth failure not classified as capability failure: %v", err)
	}
}
