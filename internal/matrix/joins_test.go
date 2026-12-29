// SPDX-License-Identifier: GPL-3.0-or-later

package matrix_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestJoinQueueReportsUnresolvableFailure(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	room := id.RoomID("!unknown:test")
	hs.SetJoinResponseFor(room, http.StatusNotFound, "M_NOT_FOUND", "Room is unknown to this server")

	fx.Bot.RunJoinQueueForTest(t.Context())
	result := make(chan error, 1)
	if !fx.Bot.EnqueueJoin(matrix.JoinRequest{
		RoomID: room,
		Source: "test",
		OnFailure: func(err error) {
			result <- err
		},
	}) {
		t.Fatal("failed to enqueue join")
	}
	select {
	case err := <-result:
		if !matrix.IsRoomUnresolvableError(err) {
			t.Fatalf("join failure not classified as unresolvable: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("join failure callback was not invoked")
	}
}

func TestJoinQueueDoesNotCallFailureCallbackOnSuccess(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	room := id.RoomID("!public:test")
	hs.SetRoomState(room, testsupport.FakeStateEvent{Type: "m.room.create", Content: map[string]any{}})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fx.Bot.RunJoinQueueForTest(ctx)
	called := make(chan error, 1)
	fx.Bot.EnqueueJoin(matrix.JoinRequest{
		RoomID: room,
		Source: "test",
		OnFailure: func(err error) {
			called <- err
		},
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if info, ok := fx.Bot.RoomInfo(room); ok && info.Membership == "join" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case err := <-called:
		t.Fatalf("failure callback called on successful join: %v", err)
	default:
	}
}
