// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

type capturedMatrixRequest struct {
	path string
	body map[string]any
}

type replaceableServer struct {
	mu         sync.Mutex
	requests   []capturedMatrixRequest
	failEdit   bool
	failNotice bool
	server     *httptest.Server
}

func newReplaceableServer(t *testing.T) *replaceableServer {
	t.Helper()
	s := &replaceableServer{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)

		s.mu.Lock()
		s.requests = append(s.requests, capturedMatrixRequest{path: r.URL.Path, body: body})
		n := len(s.requests)
		failEdit := s.failEdit && body["m.new_content"] != nil
		failNotice := s.failNotice && body["msgtype"] == string(event.MsgNotice)
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if failEdit || failNotice {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"no edits"}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"event_id":"$event%d:example.org"}`, n)
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *replaceableServer) snapshot() []capturedMatrixRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]capturedMatrixRequest(nil), s.requests...)
}

func beginTestMessage(t *testing.T, b *Bot, roomID id.RoomID, waiting string) *ReplaceableMessage {
	t.Helper()
	msg, err := b.BeginReplaceableMessage(context.Background(), roomID, waiting, SendOptions{
		Origin:  "assistant",
		ReplyTo: "$question:example.org",
	})
	if err != nil {
		t.Fatalf("begin replaceable message: %v", err)
	}
	return msg
}

func dispatchAll(t *testing.T, b *Bot) {
	t.Helper()
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch outbox: %v", err)
	}
}

func TestReplaceableFinalBeforeDeliverySendsOnlyTheAnswer(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	if err := msg.Replace(context.Background(), "the answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)

	requests := hs.snapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	body := requests[0].body["body"]
	if body != "the answer" {
		t.Fatalf("body = %v, want the final answer", body)
	}
	if requests[0].body["msgtype"] != string(event.MsgText) {
		t.Fatalf("msgtype = %v, want text", requests[0].body["msgtype"])
	}

	record, err := b.app.FindRecordById(pb.CollectionOutbox, msg.ID())
	if err != nil {
		t.Fatalf("find lifecycle: %v", err)
	}
	if got := record.GetString(pb.FieldMessageState); got != pb.MessageSettled {
		t.Fatalf("state = %q, want settled", got)
	}
}

func TestReplaceableSentMessageIsEditedOnce(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Replace(context.Background(), "the answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)

	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want create and edit", len(requests))
	}
	if requests[0].body["msgtype"] != string(event.MsgNotice) {
		t.Fatalf("placeholder msgtype = %v, want notice", requests[0].body["msgtype"])
	}
	relates, _ := requests[1].body["m.relates_to"].(map[string]any)
	if relates["rel_type"] != string(event.RelReplace) || relates["event_id"] != "$event1:example.org" {
		t.Fatalf("edit relation = %#v", relates)
	}
	newContent, _ := requests[1].body["m.new_content"].(map[string]any)
	if newContent["body"] != "the answer" {
		t.Fatalf("edit content = %#v", newContent)
	}
}

func TestReplaceableNoResponseIsRemoved(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Remove(context.Background()); err != nil {
		t.Fatalf("remove: %v", err)
	}
	dispatchAll(t, b)

	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want create and redact", len(requests))
	}
	if !strings.Contains(requests[1].path, "/redact/$event1:example.org/") {
		t.Fatalf("redaction path = %q", requests[1].path)
	}
}

func TestReplaceableRemovedBeforeDeliveryLeavesNoRow(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	if err := msg.Remove(context.Background()); err != nil {
		t.Fatalf("remove: %v", err)
	}
	dispatchAll(t, b)
	if got := len(hs.snapshot()); got != 0 {
		t.Fatalf("requests = %d, want none", got)
	}
	if _, err := b.app.FindRecordById(pb.CollectionOutbox, msg.ID()); err == nil {
		t.Fatal("unsent removed placeholder still has an outbox row")
	}
}

func TestReplaceableFirstDecisionWins(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Replace(context.Background(), "first"); err != nil {
		t.Fatalf("first replace: %v", err)
	}
	if err := msg.Replace(context.Background(), "second"); err != nil {
		t.Fatalf("second replace: %v", err)
	}
	if err := msg.Remove(context.Background()); err != nil {
		t.Fatalf("remove after replace: %v", err)
	}
	dispatchAll(t, b)

	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want create and one edit", len(requests))
	}
	newContent, _ := requests[1].body["m.new_content"].(map[string]any)
	if newContent["body"] != "first" {
		t.Fatalf("settled content = %#v", newContent)
	}
}

func TestReplaceableFailedEditFallsBackToNormalMessage(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	// Let the initial placeholder through, then reject the edit.
	hs.mu.Lock()
	hs.failEdit = true
	hs.mu.Unlock()
	if err := msg.Replace(context.Background(), "answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)
	dispatchAll(t, b)

	requests := hs.snapshot()
	var sawAnswer, sawRedact bool
	for _, request := range requests[2:] {
		if strings.Contains(request.path, "/redact/$event1:example.org/") {
			sawRedact = true
			continue
		}
		if request.body["body"] == "answer" {
			sawAnswer = true
		}
	}
	if !sawAnswer || !sawRedact {
		t.Fatalf("fallback did not send answer and redact placeholder: %#v", requests)
	}
	record, err := b.app.FindRecordById(pb.CollectionOutbox, msg.ID())
	if err != nil {
		t.Fatalf("find lifecycle: %v", err)
	}
	if got := record.GetString(pb.FieldMessageState); got != pb.MessageSettled {
		t.Fatalf("state = %q, want settled", got)
	}
}

func TestReplaceableDeadPlaceholderStillDeliversLateAnswer(t *testing.T) {
	hs := newReplaceableServer(t)
	hs.failNotice = true
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Replace(context.Background(), "late answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)

	var delivered bool
	for _, request := range hs.snapshot() {
		if request.body["body"] == "late answer" {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("late answer was not delivered after placeholder failure: %#v", hs.snapshot())
	}
}

func TestReplaceableAbandonedWaitingMessageIsRemovedOnRecovery(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	b.outbox.reconcileOpenReplaceables(context.Background())
	dispatchAll(t, b)

	requests := hs.snapshot()
	if len(requests) != 2 || !strings.Contains(requests[1].path, "/redact/$event1:example.org/") {
		t.Fatalf("abandoned placeholder was not redacted: %#v", requests)
	}
}

func TestReplaceableEditNeverSendsPlaintextToEncryptedRoom(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	b.rooms[roomID].Encrypted = true
	b.crypto = nil
	if err := msg.Replace(context.Background(), "secret answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)
	dispatchAll(t, b)

	for _, request := range hs.snapshot()[1:] {
		raw, _ := json.Marshal(request.body)
		if strings.Contains(string(raw), "secret answer") {
			t.Fatalf("plaintext answer reached the homeserver: %s", raw)
		}
	}
}

func TestReplaceableProgressIsCoalescedAndFinalWins(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Update(context.Background(), "2 ahead"); err != nil {
		t.Fatalf("first update: %v", err)
	}
	if err := msg.Update(context.Background(), "next"); err != nil {
		t.Fatalf("second update: %v", err)
	}
	dispatchAll(t, b)
	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want create and one coalesced progress edit", len(requests))
	}
	newContent, _ := requests[1].body["m.new_content"].(map[string]any)
	if newContent["body"] != "next" || newContent["msgtype"] != string(event.MsgNotice) {
		t.Fatalf("progress content = %#v", newContent)
	}

	if err := msg.Replace(context.Background(), "the answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if err := msg.Update(context.Background(), "late progress"); err != nil {
		t.Fatalf("late update: %v", err)
	}
	dispatchAll(t, b)
	requests = hs.snapshot()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want progress then final edit", len(requests))
	}
	newContent, _ = requests[2].body["m.new_content"].(map[string]any)
	if newContent["body"] != "the answer" || newContent["msgtype"] != string(event.MsgText) {
		t.Fatalf("final content = %#v", newContent)
	}
	record, err := b.app.FindRecordById(pb.CollectionOutbox, msg.ID())
	if err != nil {
		t.Fatalf("find lifecycle: %v", err)
	}
	if got := record.GetString(pb.FieldMessageState); got != pb.MessageSettled {
		t.Fatalf("state = %q, want settled", got)
	}
}

func TestReplaceableQueuedProgressCoalescesIntoFirstVisibleMessage(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	if err := msg.Update(context.Background(), "2 ahead"); err != nil {
		t.Fatalf("first update: %v", err)
	}
	if err := msg.Update(context.Background(), "thinking"); err != nil {
		t.Fatalf("second update: %v", err)
	}
	dispatchAll(t, b)
	requests := hs.snapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want one visible message", len(requests))
	}
	if requests[0].body["body"] != "thinking" || requests[0].body["msgtype"] != string(event.MsgNotice) {
		t.Fatalf("visible content = %#v", requests[0].body)
	}
}

func TestReplaceableStaleProgressCannotOverwriteFinalAnswer(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	if err := msg.Update(context.Background(), "stale"); err != nil {
		t.Fatalf("update: %v", err)
	}
	// Final is chosen before the pending progress edit is dispatched.
	if err := msg.Replace(context.Background(), "final"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)
	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want create and final only", len(requests))
	}
	newContent, _ := requests[1].body["m.new_content"].(map[string]any)
	if newContent["body"] != "final" {
		t.Fatalf("visible final content = %#v", newContent)
	}
}

func TestReplaceableFailedProgressDoesNotSettleOrRedact(t *testing.T) {
	hs := newReplaceableServer(t)
	b, _ := newMatrixTestBot(t, hs.server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	msg := beginTestMessage(t, b, roomID, "waiting")
	dispatchAll(t, b)
	hs.mu.Lock()
	hs.failEdit = true
	hs.mu.Unlock()
	if err := msg.Update(context.Background(), "2 ahead"); err != nil {
		t.Fatalf("update: %v", err)
	}
	dispatchAll(t, b)
	requests := hs.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, failed progress must not trigger fallback or redaction", len(requests))
	}
	record, err := b.app.FindRecordById(pb.CollectionOutbox, msg.ID())
	if err != nil {
		t.Fatalf("find lifecycle: %v", err)
	}
	if got := record.GetString(pb.FieldMessageState); got != pb.MessageSent {
		t.Fatalf("state = %q, progress must leave lifecycle open", got)
	}
	hs.mu.Lock()
	hs.failEdit = false
	hs.mu.Unlock()
	if err := msg.Replace(context.Background(), "answer"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	dispatchAll(t, b)
	dispatchAll(t, b)
	record, _ = b.app.FindRecordById(pb.CollectionOutbox, msg.ID())
	if got := record.GetString(pb.FieldMessageState); got != pb.MessageSettled {
		t.Fatalf("state after final = %q, want settled", got)
	}
}
