// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"

	_ "github.com/plauderparty/butler/migrations"
)

func newMatrixTestBot(t *testing.T, homeserver string) (*Bot, *tests.TestApp) {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("test app: %v", err)
	}
	t.Cleanup(app.Cleanup)

	cli, err := mautrix.NewClient(homeserver, "@butler:example.org", "token")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	b := &Bot{
		cfg:         config.Defaults(),
		app:         app,
		log:         zerolog.Nop(),
		cli:         cli,
		settings:    pb.DefaultSettings(config.Defaults()),
		rooms:       map[id.RoomID]*RoomInfo{},
		members:     map[id.RoomID]map[id.UserID]MemberState{},
		intentional: map[id.RoomID]time.Time{},
		quarantined: map[id.RoomID]string{},
	}
	b.outbox = NewOutbox(b)
	b.joins = NewJoinQueue(b)
	b.SetReadyForTest(true)
	return b, app
}

func TestOutboxClassifiesProtocolHTTPErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusRequestEntityTooLarge} {
		err := error(mautrix.HTTPError{Response: &http.Response{StatusCode: status}})
		if !isPermanentSendError(err) {
			t.Fatalf("HTTP %d not classified as permanent", status)
		}
	}
	if isPermanentSendError(mautrix.HTTPError{Response: &http.Response{StatusCode: http.StatusInternalServerError}}) {
		t.Fatal("HTTP 500 classified as permanent")
	}
	header := make(http.Header)
	header.Set("Retry-After", "7")
	delay, ok := retryAfter(error(mautrix.HTTPError{
		Response: &http.Response{StatusCode: http.StatusTooManyRequests, Header: header},
	}))
	if !ok || delay != 7*time.Second {
		t.Fatalf("Retry-After delay = %s, %v; want 7s, true", delay, ok)
	}
	delay, ok = retryAfter(error(mautrix.HTTPError{
		Response:     &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header)},
		ResponseBody: `{"retry_after_ms":2500}`,
	}))
	if !ok || delay != 2500*time.Millisecond {
		t.Fatalf("JSON retry delay = %s, %v; want 2.5s, true", delay, ok)
	}
}

// TestOutboxRefusesPlaintextInEncryptedRoom is the security regression test:
// with E2EE unavailable, the message must be dead-lettered and nothing may
// reach the homeserver.
func TestOutboxRefusesPlaintextInEncryptedRoom(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$sent:example.org"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!secret:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Encrypted: true, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	b.crypto = nil

	if _, err := b.outbox.Enqueue(roomID, event.EventMessage, event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    "hello",
	}, "test"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	if got := requests.Load(); got != 0 {
		t.Fatalf("homeserver received %d request(s); plaintext must never be sent", got)
	}

	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:r}", map[string]any{"r": string(roomID)})
	if err != nil {
		t.Fatalf("outbox record: %v", err)
	}
	if rec.GetString(pb.FieldStatus) != pb.OutboxDead {
		t.Fatalf("status = %q, want dead", rec.GetString(pb.FieldStatus))
	}
	if rec.GetString(pb.FieldLastError) == "" {
		t.Fatal("expected an error reason")
	}
}

// TestOutboxSendsUnencrypted exercises the happy path against a fake server.
func TestOutboxSendsUnencrypted(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$sent:example.org"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	if _, err := b.outbox.Enqueue(roomID, event.EventMessage, event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    "hello",
	}, "test"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("expected one send, got %d", requests.Load())
	}

	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:r}", map[string]any{"r": string(roomID)})
	if err != nil {
		t.Fatalf("outbox record: %v", err)
	}
	if rec.GetString(pb.FieldStatus) != pb.OutboxSent {
		t.Fatalf("status = %q, want sent (%s)", rec.GetString(pb.FieldStatus), rec.GetString(pb.FieldLastError))
	}
}

func TestOutboxReportsSuccessfulDeliveryToInProcessCallbackOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$delivered:example.org"}`))
	}))
	defer server.Close()
	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	var outcomes []DeliveryOutcome
	if _, err := b.SendText(context.Background(), roomID, "warning", SendOptions{OnDelivery: func(outcome DeliveryOutcome) {
		outcomes = append(outcomes, outcome)
	}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if len(outcomes) != 1 || outcomes[0].Err != nil || outcomes[0].Permanent || outcomes[0].EventID != "$delivered:example.org" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("second dispatch: %v", err)
	}
	if len(outcomes) != 1 {
		t.Fatalf("callback ran more than once: %+v", outcomes)
	}
}

func TestOutboxReportsPermanentDeliveryFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"muted"}`))
	}))
	defer server.Close()
	b, _ := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	var outcomes []DeliveryOutcome
	if _, err := b.SendText(context.Background(), roomID, "warning", SendOptions{OnDelivery: func(outcome DeliveryOutcome) {
		outcomes = append(outcomes, outcome)
	}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if len(outcomes) != 1 || outcomes[0].Err == nil || !outcomes[0].Permanent {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

// TestOutboxRetriesServerErrors verifies that a 500 is rescheduled, not lost.
func TestOutboxRetriesServerErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"boom"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)

	if _, err := b.outbox.Enqueue(roomID, event.EventMessage, event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    "hello",
	}, "test"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:r}", map[string]any{"r": string(roomID)})
	if err != nil {
		t.Fatalf("outbox record: %v", err)
	}
	if rec.GetString(pb.FieldStatus) != pb.OutboxFailed {
		t.Fatalf("status = %q, want failed", rec.GetString(pb.FieldStatus))
	}
	if next := pb.TimeOf(rec, pb.FieldNextAttemptAt); !next.After(time.Now()) {
		t.Fatalf("next attempt %s is not in the future", next)
	}
}

// TestOutboxWaitsForReconnect verifies a pending row is not lost or sent while
// the Matrix client is disconnected.
func TestOutboxWaitsForReconnect(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$sent:example.org"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	if _, err := b.outbox.Enqueue(roomID, event.EventMessage, event.MessageEventContent{
		MsgType: event.MsgText,
		Body:    "hello",
	}, "test"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	cli := b.Client()
	b.setClient(nil)
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch with nil client: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("message was sent without a connected client")
	}
	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:r}", map[string]any{"r": string(roomID)})
	if err != nil {
		t.Fatalf("outbox record: %v", err)
	}
	if rec.GetString(pb.FieldStatus) != pb.OutboxPending {
		t.Fatalf("status = %q, want pending", rec.GetString(pb.FieldStatus))
	}
	b.setClient(cli)
	if err := b.outbox.dispatchDue(context.Background()); err != nil {
		t.Fatalf("dispatch after reconnect: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

func TestIsEncryptedFailsClosedForUnknownRooms(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	if !b.IsEncrypted("!unknown:example.org") {
		t.Fatal("unknown room with E2EE unavailable must fail closed")
	}
	roomID := id.RoomID("!open:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	if b.IsEncrypted(roomID) {
		t.Fatal("known unencrypted room was treated as encrypted")
	}
	blockedID := id.RoomID("!blocked:example.org")
	b.rooms[blockedID] = &RoomInfo{RoomID: blockedID, Membership: event.MembershipJoin, BlockedReason: HydrationBlockedReason(errors.New("state unavailable"))}
	b.markRoomMetadataFresh(blockedID)
	b.markMembersComplete(blockedID)
	if !b.IsEncrypted(blockedID) {
		t.Fatal("hydration-blocked room must fail closed")
	}
}

// TestInboxLedgerIsIdempotent makes sure a re-delivered event is processed once.
func TestInboxLedgerIsIdempotent(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	evt := &event.Event{
		ID:     "$event:example.org",
		RoomID: "!room:example.org",
		Sender: "@alice:example.org",
		Type:   event.EventMessage,
		Content: event.Content{
			Raw: map[string]any{"msgtype": "m.text", "body": "hi"},
		},
	}
	evt.Type.Class = event.MessageEventType

	_, fresh, err := b.claimEvent(context.Background(), evt)
	if err != nil || !fresh {
		t.Fatalf("first claim: fresh=%v err=%v", fresh, err)
	}
	b.finishEvent(mustRecord(t, b, evt), "done", "")

	_, fresh, err = b.claimEvent(context.Background(), evt)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if fresh {
		t.Fatal("re-delivered event must not be processed twice")
	}
}

func TestInboxProcessingRetriesAreCapped(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1:1")
	evt := &event.Event{
		ID:     "$poison:example.org",
		RoomID: "!room:example.org",
		Sender: "@alice:example.org",
		Type:   event.EventMessage,
		Content: event.Content{
			Raw: map[string]any{"msgtype": "m.text", "body": "hi"},
		},
	}
	evt.Type.Class = event.MessageEventType
	for attempt := 1; attempt <= inboxMaxAttempts; attempt++ {
		if _, fresh, err := b.claimEvent(context.Background(), evt); err != nil || !fresh {
			t.Fatalf("attempt %d: fresh=%v err=%v", attempt, fresh, err)
		}
	}
	if _, fresh, err := b.claimEvent(context.Background(), evt); err != nil || fresh {
		t.Fatalf("over-limit attempt: fresh=%v err=%v", fresh, err)
	}
}

func mustRecord(t *testing.T, b *Bot, evt *event.Event) *core.Record {
	t.Helper()
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInbox, "event_id = {:id}", map[string]any{"id": string(evt.ID)})
	if err != nil {
		t.Fatalf("lookup inbox: %v", err)
	}
	return rec
}

type deliveryGuardFunc func(context.Context, id.RoomID, id.UserID, string) (bool, string, error)

func (f deliveryGuardFunc) CheckDelivery(ctx context.Context, room id.RoomID, recipient id.UserID, feature string) (bool, string, error) {
	return f(ctx, room, recipient, feature)
}

func TestMentionNotificationEscapesContentAndSettlesWithoutDestination(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$sent:example.org"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	recipient := id.UserID("@alice:example.org")
	if err := b.QueueMentionInTx(app, roomID, recipient, "reminder", "Time's up!", `<a href="https://matrix.to/#/@bob:example.org">@bob</a>`); err != nil {
		t.Fatalf("queue mention: %v", err)
	}
	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:room}", map[string]any{"room": string(roomID)})
	if err != nil {
		t.Fatal(err)
	}
	var content event.MessageEventContent
	recordutil.DecodeJSON(rec, pb.FieldContent, &content)
	if !strings.Contains(content.Body, "@alice Time's up!") || !strings.Contains(content.Body, "@bob</a>") {
		t.Fatalf("plain body = %q", content.Body)
	}
	if strings.Contains(content.FormattedBody, "<a href=\"https://matrix.to/#/@bob") {
		t.Fatalf("content was interpreted as HTML: %q", content.FormattedBody)
	}
	if !strings.Contains(content.FormattedBody, "&lt;a href=") ||
		content.Mentions == nil || len(content.Mentions.UserIDs) != 1 || content.Mentions.UserIDs[0] != recipient {
		t.Fatalf("formatted content or mentions wrong: %q, %+v", content.FormattedBody, content.Mentions)
	}

	b.SetDeliveryGuard(deliveryGuardFunc(func(context.Context, id.RoomID, id.UserID, string) (bool, string, error) {
		return true, "recipient left", nil
	}))
	b.outbox.sendOne(context.Background(), rec)
	if requests.Load() != 0 {
		t.Fatalf("skipped notification reached the homeserver: %d requests", requests.Load())
	}
	if _, err := app.FindRecordById(pb.CollectionOutbox, rec.Id); err == nil {
		t.Fatal("skipped notification was retained")
	}
}

func TestConditionalNotificationRetriesGuardFailure(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"event_id":"$sent:example.org"}`))
	}))
	defer server.Close()

	b, app := newMatrixTestBot(t, server.URL)
	roomID := id.RoomID("!room:example.org")
	b.rooms[roomID] = &RoomInfo{RoomID: roomID, Type: "room", Membership: event.MembershipJoin}
	b.markRoomMetadataFresh(roomID)
	b.markMembersComplete(roomID)
	if err := b.QueueMentionInTx(app, roomID, "@alice:example.org", "reminder", "Time is up", ""); err != nil {
		t.Fatal(err)
	}
	rec, err := app.FindFirstRecordByFilter(pb.CollectionOutbox, "room_id = {:room}", map[string]any{"room": string(roomID)})
	if err != nil {
		t.Fatal(err)
	}
	b.SetDeliveryGuard(deliveryGuardFunc(func(context.Context, id.RoomID, id.UserID, string) (bool, string, error) {
		return false, "", errors.New("homeserver unavailable")
	}))
	b.outbox.sendOne(context.Background(), rec)
	rec, err = app.FindRecordById(pb.CollectionOutbox, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetString(pb.FieldStatus) != pb.OutboxFailed || requests.Load() != 0 {
		t.Fatalf("guard failure status=%q requests=%d", rec.GetString(pb.FieldStatus), requests.Load())
	}
	rec.Set(pb.FieldStatus, pb.OutboxPending)
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	b.SetDeliveryGuard(deliveryGuardFunc(func(context.Context, id.RoomID, id.UserID, string) (bool, string, error) {
		return false, "", nil
	}))
	b.outbox.sendOne(context.Background(), rec)
	if requests.Load() != 1 {
		rec, _ = app.FindRecordById(pb.CollectionOutbox, rec.Id)
		t.Fatalf("retried notification requests = %d; status=%q err=%q", requests.Load(),
			rec.GetString(pb.FieldStatus), rec.GetString(pb.FieldLastError))
	}
}
