// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func messageEvent(idValue, roomID string, content map[string]any) *event.Event {
	return &event.Event{
		ID: id.EventID(idValue), RoomID: id.RoomID(roomID), Sender: "@alice:test",
		Type: event.EventMessage, Content: event.Content{Raw: content},
	}
}

func TestObserveMatrixMessageExtractsTextAndStripsReplyFallback(t *testing.T) {
	evt := messageEvent("$one:test", "!r:test", map[string]any{
		"msgtype": "m.text",
		"body":    "> <@bob:test> quoted line\n> second\n\n  hello   world  ",
		"m.relates_to": map[string]any{
			"m.in_reply_to": map[string]any{"event_id": "$parent:test"},
		},
	})
	got, ok := observeMatrixMessage(evt, time.Unix(100, 0))
	if !ok {
		t.Fatal("text message was ignored")
	}
	if got.Body != "hello   world" {
		t.Fatalf("body = %q", got.Body)
	}
	if got.RoomID != "!r:test" || got.Sender != "@alice:test" || !got.ReceivedAt.Equal(time.Unix(100, 0)) {
		t.Fatalf("unexpected observation: %+v", got)
	}
}

func TestObserveMatrixMessageUsesReplacementContentForEdits(t *testing.T) {
	evt := messageEvent("$edit:test", "!r:test", map[string]any{
		"msgtype": "m.text",
		"body":    "* replaced",
		"m.new_content": map[string]any{
			"msgtype": "m.text", "body": "replaced content",
		},
		"m.relates_to": map[string]any{
			"rel_type": "m.replace", "event_id": "$original:test",
		},
	})
	got, ok := observeMatrixMessage(evt, time.Now())
	if !ok {
		t.Fatal("edit was ignored")
	}
	if got.EditTarget != "$original:test" || got.Body != "replaced content" {
		t.Fatalf("edit observation = %+v", got)
	}
}

func TestObserveMatrixMessageExtractsEncryptedMediaWithoutBody(t *testing.T) {
	evt := messageEvent("$file:test", "!r:test", map[string]any{
		"msgtype": "m.file",
		"body":    "private-name.pdf",
		"file":    map[string]any{"url": "mxc://test/encrypted"},
		"info":    map[string]any{"mimetype": "application/pdf", "size": float64(4096)},
	})
	got, ok := observeMatrixMessage(evt, time.Now())
	if !ok || got.Body != "" || len(got.Media) != 1 {
		t.Fatalf("media observation = %+v, ok=%v", got, ok)
	}
	media := got.Media[0]
	if media.Size != 4096 || media.MIME != "application/pdf" || !media.Encrypted {
		t.Fatalf("media = %+v", media)
	}
}

func TestObserveMatrixMessageRejectsUnsupportedAndEmptyContent(t *testing.T) {
	if _, ok := observeMatrixMessage(messageEvent("$one:test", "!r:test", map[string]any{
		"msgtype": "m.text", "body": "   ",
	}), time.Now()); ok {
		t.Fatal("empty text message was accepted")
	}
	if _, ok := observeMatrixMessage(messageEvent("$two:test", "!r:test", map[string]any{
		"msgtype": "m.sticker", "body": "sticker",
	}), time.Now()); ok {
		t.Fatal("unsupported message type was accepted")
	}
	state := messageEvent("$three:test", "!r:test", map[string]any{"msgtype": "m.text", "body": "x"})
	state.StateKey = new(string)
	if _, ok := observeMatrixMessage(state, time.Now()); ok {
		t.Fatal("state event was accepted as a message")
	}
}

func TestRegistryDeliversLiveMessageToObserversAndContainsPanics(t *testing.T) {
	r := NewRegistry()
	var got []ObservedMessage
	r.AddMessageObserver("first", func(_ context.Context, message ObservedMessage) {
		got = append(got, message)
	})
	r.AddMessageObserver("second", func(context.Context, ObservedMessage) { panic("observer bug") })
	r.AddMessageObserver("third", func(_ context.Context, message ObservedMessage) {
		got = append(got, message)
	})
	r.ObserveMessage(context.Background(), messageEvent("$one:test", "!r:test", map[string]any{
		"msgtype": "m.text", "body": "hello",
	}))
	if len(got) != 2 {
		t.Fatalf("observers received %d messages, want 2", len(got))
	}
}
