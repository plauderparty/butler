// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"
)

func TestJoinQueueUpgradesPendingRequestToInviteVerification(t *testing.T) {
	q := NewJoinQueue(&Bot{log: zerolog.Nop()})
	ctx := context.Background()
	roomID := id.RoomID("!room:example.org")
	inviter := id.UserID("@admin:example.org")

	if !q.Enqueue(JoinRequest{RoomID: roomID, Source: "space", ParentSpace: "!space:example.org", Via: []string{"example.org"}}) {
		t.Fatal("initial queue request was rejected")
	}
	if !q.Enqueue(JoinRequest{RoomID: roomID, Source: "invite", Inviter: inviter, Reason: "verify"}) {
		t.Fatal("invite request was rejected")
	}

	req, version, ok := q.pop(ctx)
	if !ok {
		t.Fatal("queue did not yield a request")
	}
	if req.Source != "invite" || req.Inviter != inviter {
		t.Fatalf("merged request = %+v, want invite verification", req)
	}
	if req.ParentSpace != "!space:example.org" || len(req.Via) != 1 {
		t.Fatalf("merged request lost space hints: %+v", req)
	}

	// A verification request arriving while the plain join is in flight must
	// keep the pending room and run a second pass instead of being dropped.
	q.Enqueue(JoinRequest{RoomID: roomID, Source: "invite", Inviter: "@other:example.org", Reason: "reverify"})
	q.finishProcess(roomID, version)
	if _, exists := q.pending[roomID]; !exists {
		t.Fatal("upgraded in-flight request was not retained")
	}
	second, _, ok := q.pop(ctx)
	if !ok {
		t.Fatal("queue did not yield the upgraded pass")
	}
	if second.Source != "invite" || second.Inviter != "@other:example.org" {
		t.Fatalf("second pass = %+v, want newer verification", second)
	}
}

func TestJoinQueueDoesNotDowngradeInviteVerification(t *testing.T) {
	q := NewJoinQueue(&Bot{log: zerolog.Nop()})
	roomID := id.RoomID("!room:example.org")
	inviter := id.UserID("@admin:example.org")

	q.Enqueue(JoinRequest{RoomID: roomID, Source: "invite", Inviter: inviter, Reason: "verify"})
	q.Enqueue(JoinRequest{RoomID: roomID, Source: "space", ParentSpace: "!space:example.org"})

	req, _, ok := q.pop(context.Background())
	if !ok {
		t.Fatal("queue did not yield a request")
	}
	if req.Source != "invite" || req.Inviter != inviter {
		t.Fatalf("request was downgraded: %+v", req)
	}
	if req.ParentSpace != "!space:example.org" {
		t.Fatalf("space hint was not retained: %+v", req)
	}
}

func TestJoinQueueRetainsEveryUniqueRoomRequest(t *testing.T) {
	q := NewJoinQueue(&Bot{log: zerolog.Nop()})
	const want = 100
	for i := 0; i < want; i++ {
		room := id.RoomID(fmt.Sprintf("!room-%d:example.org", i))
		if !q.Enqueue(JoinRequest{RoomID: room, Source: "space"}) {
			t.Fatalf("request %d was rejected", i)
		}
	}
	q.mu.Lock()
	pending := len(q.pending)
	queued := len(q.order)
	q.mu.Unlock()
	if pending != want || queued != want {
		t.Fatalf("pending=%d queued=%d, want %d", pending, queued, want)
	}
}
