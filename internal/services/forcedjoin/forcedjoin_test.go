// SPDX-License-Identifier: GPL-3.0-or-later

package forcedjoin_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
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
	hs.SetAdminProbeStatus(http.StatusForbidden)
	hs.SetAdminJoinStatus(http.StatusForbidden)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	err := svc.JoinLocalUser(t.Context(), id.RoomID("!room:test"), fx.Bot.UserID())
	if err == nil || !forcedjoin.IsCapabilityError(err) {
		t.Fatalf("auth failure not classified as capability failure: %v", err)
	}
}

func TestJoinForwardsViaServers(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	room := id.RoomID("!remote:remote.test")
	err := svc.JoinLocalUser(t.Context(), room, fx.Bot.UserID(), " remote.test ", "other.test", "", "remote.test")
	if err != nil {
		t.Fatal(err)
	}
	calls := hs.AdminJoinCalls()
	if len(calls) != 1 {
		t.Fatalf("admin join calls = %d, want 1", len(calls))
	}
	if calls[0].RoomID != room || calls[0].UserID != fx.Bot.UserID() {
		t.Fatalf("admin join call = %+v", calls[0])
	}
	if want := []string{"remote.test", "other.test"}; !slices.Equal(calls[0].ServerName, want) {
		t.Fatalf("server_name = %#v, want %#v", calls[0].ServerName, want)
	}
}

func TestJoinRoomNotFoundIsRoomSpecificFailure(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	room := id.RoomID("!unknown:remote.test")
	hs.SetAdminJoinResponseFor(room, http.StatusNotFound, "M_NOT_FOUND", "Room is unknown to this server")
	err := svc.JoinLocalUser(t.Context(), room, fx.Bot.UserID())
	if err == nil || forcedjoin.IsCapabilityError(err) {
		t.Fatalf("room resolution failure classified as capability failure: %v", err)
	}
	if !matrix.IsRoomUnresolvableError(err) {
		t.Fatalf("room resolution failure not classified as unresolvable: %v", err)
	}
}

func TestRoomExistsClassifiesMissingExistingAndUnsupported(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)

	present := id.RoomID("!present:test")
	missing := id.RoomID("!missing:test")
	unsupported := id.RoomID("!unsupported:test")
	forbidden := id.RoomID("!forbidden:test")
	hs.SetRoomState(present, testsupport.FakeStateEvent{Type: "m.room.create", Content: map[string]any{}})
	hs.SetAdminRoomResponseFor(unsupported, http.StatusNotFound, "M_UNRECOGNIZED", "unsupported")
	hs.SetAdminRoomResponseFor(forbidden, http.StatusForbidden, "M_FORBIDDEN", "denied")

	if exists, err := svc.RoomExists(t.Context(), present); err != nil || !exists {
		t.Fatalf("present room = %v, %v", exists, err)
	}
	if exists, err := svc.RoomExists(t.Context(), missing); err != nil || exists {
		t.Fatalf("missing room = %v, %v", exists, err)
	}
	if _, err := svc.RoomExists(t.Context(), unsupported); !errors.Is(err, forcedjoin.ErrUnsupported) {
		t.Fatalf("unsupported lookup = %v", err)
	}
	if _, err := svc.RoomExists(t.Context(), forbidden); !errors.Is(err, forcedjoin.ErrNotServerAdmin) {
		t.Fatalf("forbidden lookup = %v", err)
	}
}

func TestJoinForbiddenWithWorkingAdminIsRoomSpecificFailure(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	room := id.RoomID("!banned:test")
	hs.SetAdminJoinResponseFor(room, http.StatusForbidden, "M_FORBIDDEN", "You are banned from the room.")
	err := svc.JoinLocalUser(t.Context(), room, fx.Bot.UserID())
	if err == nil || forcedjoin.IsCapabilityError(err) {
		t.Fatalf("room-specific forbidden error classified as capability failure: %v", err)
	}
}

func TestMakeRoomAdminGrantsRequestedUser(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = true
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	svc := forcedjoin.New(fx.Bot)
	room := id.RoomID("!space:test")
	hs.SetRoomState(room, testsupport.FakeStateEvent{
		Type: "m.room.power_levels", Content: map[string]any{"users": map[string]any{}},
	})
	if err := svc.MakeRoomAdmin(t.Context(), room, fx.Bot.UserID()); err != nil {
		t.Fatal(err)
	}
	calls := hs.AdminRoomAdminCalls()
	if len(calls) != 1 || calls[0].RoomID != room || calls[0].UserID != fx.Bot.UserID() {
		t.Fatalf("make_room_admin calls = %+v", calls)
	}
}

func TestMakeRoomAdminClassifiesCapabilityFailures(t *testing.T) {
	t.Run("unsupported", func(t *testing.T) {
		fx := testsupport.NewBot(t)
		hs := testsupport.NewFakeHomeserver(t)
		hs.ForceAvailable = true
		testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
		room := id.RoomID("!space:test")
		hs.SetAdminRoomAdminResponseFor(room, http.StatusNotFound, "M_UNRECOGNIZED", "unsupported")
		err := forcedjoin.New(fx.Bot).MakeRoomAdmin(t.Context(), room, fx.Bot.UserID())
		if !errors.Is(err, forcedjoin.ErrUnsupported) {
			t.Fatalf("unsupported grant error = %v", err)
		}
	})
	t.Run("not server admin", func(t *testing.T) {
		fx := testsupport.NewBot(t)
		hs := testsupport.NewFakeHomeserver(t)
		hs.ForceAvailable = true
		hs.SetAdminProbeStatus(http.StatusForbidden)
		testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
		room := id.RoomID("!space:test")
		hs.SetAdminRoomAdminResponseFor(room, http.StatusForbidden, "M_FORBIDDEN", "denied")
		err := forcedjoin.New(fx.Bot).MakeRoomAdmin(t.Context(), room, fx.Bot.UserID())
		if !errors.Is(err, forcedjoin.ErrNotServerAdmin) {
			t.Fatalf("admin grant error = %v", err)
		}
	})
	t.Run("room specific", func(t *testing.T) {
		fx := testsupport.NewBot(t)
		hs := testsupport.NewFakeHomeserver(t)
		hs.ForceAvailable = true
		testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
		room := id.RoomID("!unknown:test")
		hs.SetAdminRoomAdminResponseFor(room, http.StatusNotFound, "M_NOT_FOUND", "Room not found")
		err := forcedjoin.New(fx.Bot).MakeRoomAdmin(t.Context(), room, fx.Bot.UserID())
		if err == nil || forcedjoin.IsCapabilityError(err) {
			t.Fatalf("room-specific grant error = %v", err)
		}
	})
}
