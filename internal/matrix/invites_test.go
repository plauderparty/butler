// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// TestDashboardInviteDecisionJoinsRoom verifies that changing status in the
// dashboard (without a handled_at stamp) is picked up and executed.
func TestDashboardInviteDecisionJoinsRoom(t *testing.T) {
	var joins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.member/") {
			_, _ = w.Write([]byte(`{"membership":"join"}`))
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/state/m.room.power_levels") {
			_, _ = w.Write([]byte(`{"users":{"@inviter:test":100}}`))
			return
		}
		if r.Method == http.MethodPost && (strings.Contains(r.URL.Path, "/join/") || strings.HasSuffix(r.URL.Path, "/join")) {
			joins.Add(1)
			_, _ = w.Write([]byte(`{"room_id":"!invited:test"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!invited:test")

	collection, err := app.FindCollectionByNameOrId(pb.CollectionInvites)
	if err != nil {
		t.Fatalf("invites collection: %v", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, string(roomID))
	rec.Set(pb.FieldStatus, pb.InviteStatusAccepted)
	rec.Set(pb.FieldRoomType, pb.RoomTypeRoom)
	rec.Set(pb.FieldInviter, "@inviter:test")
	rec.Set(pb.FieldRoomPLKnown, true)
	rec.Set(pb.FieldInviterIsAdmin, true)
	if err := app.Save(rec); err != nil {
		t.Fatalf("save invite: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.joins.Start(ctx)
	defer func() {
		cancel()
		b.joins.Wait()
	}()

	b.ProcessInviteDecisions(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if joins.Load() > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if joins.Load() == 0 {
		t.Fatal("bot did not join the invited room")
	}

	stored, err := app.FindRecordById(pb.CollectionInvites, rec.Id)
	if err != nil {
		t.Fatalf("reload invite: %v", err)
	}
	if pb.TimeOf(stored, pb.FieldHandledAt).IsZero() {
		t.Fatal("handled_at was not stamped, the poller would repeat the action")
	}
	if info, ok := b.RoomInfo(roomID); !ok || info.Membership != event.MembershipJoin {
		t.Fatalf("room not mirrored as joined: %+v", info)
	}
}

// TestInviteDecisionIsNotRepeated ensures handled rows are ignored.
func TestInviteDecisionIsNotRepeated(t *testing.T) {
	var joins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			joins.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"room_id":"!invited:test"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	collection, _ := app.FindCollectionByNameOrId(pb.CollectionInvites)
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, "!invited:test")
	rec.Set(pb.FieldStatus, pb.InviteStatusAccepted)
	rec.Set(pb.FieldHandledAt, time.Now().UTC())
	if err := app.Save(rec); err != nil {
		t.Fatalf("save invite: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.joins.Start(ctx)
	defer func() {
		cancel()
		b.joins.Wait()
	}()

	b.ProcessInviteDecisions(ctx)
	if joins.Load() != 0 {
		t.Fatal("handled invite must not be processed again")
	}
}
