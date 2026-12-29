// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/testsupport"
)

type rejectingChat struct {
	offers []command.ChatMessage
}

func (c *rejectingChat) Offer(msg command.ChatMessage) bool {
	c.offers = append(c.offers, msg)
	return false
}

func TestClarificationIsBoundedNormalizedAndOneShot(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	room := id.RoomID("!clarify:test")
	owner := id.UserID("@owner:test")
	other := id.UserID("@other:test")
	testsupport.Room(t, h.fx.Bot, room, "Clarify", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100, other: 0})

	msg := chatMsg(t, h, room, owner, "plan a room")
	longQuestion := strings.Repeat("q", 600)
	longRemember := strings.Repeat("r", 600)
	users := "@Alice:test, bob, alice, @carol:test, bob, , @" + strings.Repeat("x", 300) + ", dave"
	if !h.cmd.AskChatQuestion(context.Background(), msg, longQuestion, longRemember, users) {
		t.Fatal("clarifying question was not sent")
	}
	if utf8.RuneCountInString(h.lastReply(t, room)) != command.MaxClarificationQuestionChars {
		t.Fatalf("question length = %d, want %d", utf8.RuneCountInString(h.lastReply(t, room)), command.MaxClarificationQuestionChars)
	}

	// Another actor cannot consume the owner's pending question.
	h.message(t, room, other, "hello there")
	if len(h.chat.offers) != 0 {
		t.Fatalf("other actor consumed pending clarification: %+v", h.chat.offers)
	}

	// A plain group reply from the owner is offered to the model with the
	// bounded, normalized one-shot note.
	h.message(t, room, owner, "Alice and Bob")
	if len(h.chat.offers) != 1 {
		t.Fatalf("plain clarification reply not offered: %+v", h.chat.offers)
	}
	got := h.chat.offers[0]
	if got.FollowUp || got.Clarification == nil {
		t.Fatalf("clarification message metadata = %+v", got)
	}
	if got.Clarification.Question != strings.Repeat("q", command.MaxClarificationQuestionChars) ||
		got.Clarification.Remember != strings.Repeat("r", command.MaxClarificationRememberChars) ||
		got.Clarification.Users != "Alice,bob,carol,dave" {
		t.Fatalf("clarification = %+v", got.Clarification)
	}

	// The pending note is one-shot.
	h.message(t, room, owner, "another unmentioned message")
	if len(h.chat.offers) != 1 {
		t.Fatalf("clarification was offered twice: %+v", h.chat.offers)
	}
}

func TestRejectedClarificationReplyKeepsPendingNote(t *testing.T) {
	h := newHarness(t)
	reject := &rejectingChat{}
	h.cmd.SetChat(reject)
	room := id.RoomID("!clarify-reject:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, h.fx.Bot, room, "Clarify", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	msg := chatMsg(t, h, room, owner, "plan a room")
	if !h.cmd.AskChatQuestion(context.Background(), msg, "Which room?", "keep me", "alice") {
		t.Fatal("question not sent")
	}
	h.message(t, room, owner, "the family room")
	if len(reject.offers) != 1 || reject.offers[0].Clarification == nil {
		t.Fatalf("rejected offer = %+v", reject.offers)
	}
	// Admission failed, so the same note is still available on the next try.
	h.enableChat()
	h.message(t, room, owner, "the family room")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Clarification == nil ||
		h.chat.offers[0].Clarification.Remember != "keep me" {
		t.Fatalf("pending note was lost after admission rejection: %+v", h.chat.offers)
	}
}

func TestClarificationUserListIsCapped(t *testing.T) {
	var parts []string
	for i := range 60 {
		parts = append(parts, "user"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	raw := strings.Join(parts, ",")
	// Exercise normalization through the public question path.
	h := newHarness(t)
	h.enableChat()
	room := id.RoomID("!clarify-cap:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, h.fx.Bot, room, "Clarify", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	if !h.cmd.AskChatQuestion(context.Background(), chatMsg(t, h, room, owner, "x"), "Who?", "", raw) {
		t.Fatal("question not sent")
	}
	h.message(t, room, owner, "reply")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Clarification == nil {
		t.Fatalf("offers = %+v", h.chat.offers)
	}
	users := h.chat.offers[0].Clarification.Users
	if got := len(strings.Split(users, ",")); got != 50 {
		t.Fatalf("saved usernames = %d, want cap 50", got)
	}
}

func TestClarificationRememberCompactsUserIDsBeforeBounding(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	room := id.RoomID("!clarify-remember:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, h.fx.Bot, room, "Clarify", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	var names []string
	for i := range 20 {
		names = append(names, fmt.Sprintf("@guest%d:very-long-matrix-server.example.test", i+1))
	}
	remember := "Invite " + strings.Join(names, ", ")
	if !h.cmd.AskChatQuestion(context.Background(), chatMsg(t, h, room, owner, "x"), "Who?", remember, "") {
		t.Fatal("question not sent")
	}
	h.message(t, room, owner, "reply")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Clarification == nil {
		t.Fatalf("offers = %+v", h.chat.offers)
	}
	got := h.chat.offers[0].Clarification.Remember
	if strings.Contains(got, ":very-long-matrix-server.example.test") {
		t.Fatalf("remember retained Matrix domain: %q", got)
	}
	if utf8.RuneCountInString(got) > command.MaxClarificationRememberChars {
		t.Fatalf("remember length = %d", utf8.RuneCountInString(got))
	}
	if !strings.Contains(got, "guest20") {
		t.Fatalf("username list was truncated before compaction: %q", got)
	}
}

func TestExpiredQueuedClarificationCanRestoreWithoutOverwritingNewerPrompt(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	room := id.RoomID("!clarify-restore:test")
	owner := id.UserID("@owner:test")
	testsupport.Room(t, h.fx.Bot, room, "Clarify", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	msg := chatMsg(t, h, room, owner, "plan a room")
	if !h.cmd.AskChatQuestion(context.Background(), msg, "Which room?", "keep me", "alice") {
		t.Fatal("question not sent")
	}
	h.message(t, room, owner, "the family room")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Clarification == nil {
		t.Fatalf("accepted clarification = %+v", h.chat.offers)
	}
	queued := h.chat.offers[0]
	if !h.cmd.RestoreChatClarification(queued) {
		t.Fatal("unconsumed clarification was not restored")
	}
	h.message(t, room, owner, "the family room again")
	if len(h.chat.offers) != 2 || h.chat.offers[1].Clarification == nil ||
		h.chat.offers[1].Clarification.Remember != "keep me" {
		t.Fatalf("restored note missing: %+v", h.chat.offers)
	}

	// Restoring an old note must never replace a newer pending question.
	latest := h.chat.offers[1]
	if !h.cmd.AskChatQuestion(context.Background(), msg, "Which Space?", "newer", "") {
		t.Fatal("newer question not sent")
	}
	if h.cmd.RestoreChatClarification(latest) {
		t.Fatal("old clarification overwrote a newer pending prompt")
	}
	h.message(t, room, owner, "the new one")
	if len(h.chat.offers) != 3 || h.chat.offers[2].Clarification == nil ||
		h.chat.offers[2].Clarification.Question != "Which Space?" {
		t.Fatalf("newer prompt was not preserved: %+v", h.chat.offers)
	}
}
