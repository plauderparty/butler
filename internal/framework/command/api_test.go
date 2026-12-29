// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/testsupport"
)

func addSpace(t *testing.T, h *harness, spaceID id.RoomID, name string, owner id.UserID) {
	t.Helper()
	testsupport.Room(t, h.fx.Bot, spaceID, name, "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
}

func addRoomUnder(t *testing.T, h *harness, roomID id.RoomID, name string, parent id.RoomID, owner id.UserID) {
	t.Helper()
	testsupport.Room(t, h.fx.Bot, roomID, name, "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, h.fx.Bot, parent, roomID, true)
}

func addDM(t *testing.T, h *harness, dm id.RoomID, actor id.UserID) {
	t.Helper()
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, actor, map[id.UserID]int{actor: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
}

func promptChoiceFor(t *testing.T, prompt string, roomID id.RoomID) string {
	t.Helper()
	for _, line := range strings.Split(prompt, "\n") {
		if !strings.Contains(line, string(roomID)) {
			continue
		}
		number, rest, ok := strings.Cut(line, ". ")
		if !ok || rest == "" {
			continue
		}
		if _, err := strconv.Atoi(number); err != nil {
			continue
		}
		return number
	}
	t.Fatalf("target %s not found in prompt:\n%s", roomID, prompt)
	return ""
}

func chatViewCommand(view command.ChatView, feature, name string) (command.ChatCommand, bool) {
	for _, item := range view.Commands {
		if item.Feature == feature && item.Command == name {
			return item, true
		}
	}
	return command.ChatCommand{}, false
}

func TestSpaceOwnerScopeIsBoundToLocationButNotInDM(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	parent := id.RoomID("!parent:test")
	s1 := id.RoomID("!s1:test")
	s2 := id.RoomID("!s2:test")
	child := id.RoomID("!child:test")
	addSpace(t, h, parent, "Parent", owner)
	addSpace(t, h, s1, "Space One", owner)
	addSpace(t, h, s2, "Space Two", owner)
	addRoomUnder(t, h, child, "Child", s1, owner)
	testsupport.Child(t, h.fx.Bot, parent, s1, true)

	// In a Space, only that Space is in scope, even if it is nested and the
	// actor owns its parent.
	view := h.cmd.ChatView(command.ChatMessage{RoomID: s1, Actor: owner, IsDM: false})
	spaceShow, ok := chatViewCommand(view, "probe", "spaceshow")
	if !ok || !strings.Contains(spaceShow.Where, "this Space") {
		t.Fatalf("space command not advertised for its Space: %+v", view.Commands)
	}
	if _, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, s1, owner, "scan"), command.ToolCall{Feature: "probe", Command: "spaceshow"}); !sent {
		t.Fatal("Space tool call was not answered")
	}
	if len(h.probe.spaceCalls) != 1 || h.probe.spaceCalls[0].Target.ID != s1 {
		t.Fatalf("Space tool target = %+v", h.probe.spaceCalls)
	}
	before := len(h.probe.spaceCalls)
	h.message(t, s1, owner, "!butler probe spaceshow --space "+string(s2))
	if len(h.probe.spaceCalls) != before || !contains(h.lastReply(t, s1), "outside this conversation") {
		t.Fatalf("Space conversation reached another Space: %+v reply=%q", h.probe.spaceCalls, h.lastReply(t, s1))
	}
	h.message(t, s1, owner, "!butler probe spaceshow --space "+string(parent))
	if len(h.probe.spaceCalls) != before || !contains(h.lastReply(t, s1), "outside this conversation") {
		t.Fatalf("Space conversation reached its parent: %+v reply=%q", h.probe.spaceCalls, h.lastReply(t, s1))
	}

	// In a room, the enclosing Space is available for Space commands, but an
	// unrelated owned Space remains unreachable.
	roomView := h.cmd.ChatView(command.ChatMessage{RoomID: child, Actor: owner, IsDM: false})
	roomSpace, ok := chatViewCommand(roomView, "probe", "spaceshow")
	if !ok || !strings.Contains(roomSpace.Where, "enclosing this room") {
		t.Fatalf("space command missing in child room: %+v", roomView.Commands)
	}
	if _, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, child, owner, "scan"), command.ToolCall{Feature: "probe", Command: "spaceshow"}); !sent {
		t.Fatal("child-room tool call was not answered")
	}
	if len(h.probe.spaceCalls) != 2 || h.probe.spaceCalls[1].Target.ID != s1 {
		t.Fatalf("child room tool target = %+v", h.probe.spaceCalls)
	}
	before = len(h.probe.spaceCalls)
	h.message(t, child, owner, "!butler probe spaceshow --space "+string(s2))
	if len(h.probe.spaceCalls) != before || !contains(h.lastReply(t, child), "outside this conversation") {
		t.Fatalf("child room reached unrelated Space: reply=%q", h.lastReply(t, child))
	}
	h.message(t, child, owner, "!butler probe spaceshow --space "+string(s1))
	if len(h.probe.spaceCalls) != before+1 || h.probe.spaceCalls[len(h.probe.spaceCalls)-1].Target.ID != s1 {
		t.Fatalf("explicit enclosing Space was not accepted: %+v reply=%q", h.probe.spaceCalls, h.lastReply(t, child))
	}

	// A DM is unbound and lets the same owner choose among authorized Spaces
	// through a framework-owned prompt, never a model-supplied target.
	dm := id.RoomID("!dm:test")
	addDM(t, h, dm, owner)
	prompt, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, dm, owner, "scan"), command.ToolCall{Feature: "probe", Command: "spaceshow"})
	if !sent || !contains(prompt, string(s1)) || !contains(prompt, string(s2)) {
		t.Fatalf("DM prompt did not list authorized Spaces: sent=%v prompt=%q", sent, prompt)
	}
	choice := promptChoiceFor(t, prompt, s2)
	reply := chatMsg(t, h, dm, owner, choice)
	if !h.cmd.HandleChatFollowUp(context.Background(), reply) {
		t.Fatal("DM target choice was not consumed")
	}
	if len(h.probe.spaceCalls) != before+2 || h.probe.spaceCalls[len(h.probe.spaceCalls)-1].Target.ID != s2 {
		t.Fatalf("DM choice did not target selected Space: %+v", h.probe.spaceCalls)
	}
}

func TestGroupTargetChoiceIsServerOwnedAndSurvivesNoMention(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	other := id.UserID("@other:test")
	a := id.RoomID("!a:test")
	b := id.RoomID("!b:test")
	room := id.RoomID("!both:test")
	addSpace(t, h, a, "A", owner)
	addSpace(t, h, b, "B", owner)
	addRoomUnder(t, h, room, "Both", a, owner)
	testsupport.Child(t, h.fx.Bot, b, room, true)

	prompt, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, room, owner, "scan"), command.ToolCall{Feature: "probe", Command: "spaceshow"})
	if !sent || !contains(prompt, string(a)) || !contains(prompt, string(b)) {
		t.Fatalf("multi-parent prompt missing: sent=%v prompt=%q", sent, prompt)
	}
	if len(h.probe.spaceCalls) != 0 {
		t.Fatal("ambiguous target executed without a choice")
	}
	// A different actor cannot answer the prompt and acquires no follow-up.
	h.message(t, room, other, "1")
	if len(h.chat.offers) != 0 {
		t.Fatalf("another actor was offered a follow-up: %+v", h.chat.offers)
	}
	// The owner can answer with a bare number in the group because a
	// framework-owned prompt is pending.
	h.message(t, room, owner, "1")
	if len(h.chat.offers) != 1 || !h.chat.offers[0].FollowUp || h.chat.offers[0].Body != "1" {
		t.Fatalf("bare group target reply was not routed as a follow-up: %+v", h.chat.offers)
	}
	msg := h.chat.offers[0]
	if !h.cmd.HandleChatFollowUp(context.Background(), msg) {
		t.Fatal("offered follow-up was not consumed")
	}
	if len(h.probe.spaceCalls) != 1 || h.probe.spaceCalls[0].Target.ID != a {
		t.Fatalf("first choice target = %+v", h.probe.spaceCalls)
	}
}

func TestGroupConfirmationConsumesPlainReplyAndRechecksEverything(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	spaceID := id.RoomID("!space:test")
	addSpace(t, h, spaceID, "Space", owner)
	msg := chatMsg(t, h, spaceID, owner, "change")
	preview, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{Feature: "probe", Command: "spacechange"})
	if !sent || !contains(preview, "Reply yes") || len(h.probe.spaceChanges) != 0 {
		t.Fatalf("preview failed: sent=%v preview=%q calls=%d", sent, preview, len(h.probe.spaceChanges))
	}
	// Plain text without a mention is routed to the following flush, not the
	// model, and an unexpected answer is consumed without executing.
	h.message(t, spaceID, owner, "what?")
	if len(h.chat.offers) != 1 || !h.chat.offers[0].FollowUp {
		t.Fatalf("confirmation reply not routed as follow-up: %+v", h.chat.offers)
	}
	unexpected := h.chat.offers[0]
	if !h.cmd.HandleChatFollowUp(context.Background(), unexpected) {
		t.Fatal("unexpected confirmation answer was not consumed")
	}
	if len(h.probe.spaceChanges) != 0 || !contains(h.lastReply(t, spaceID), "reply yes") {
		t.Fatalf("unexpected answer executed or escaped confirmation: calls=%d reply=%q", len(h.probe.spaceChanges), h.lastReply(t, spaceID))
	}
	h.message(t, spaceID, owner, "yes")
	if len(h.chat.offers) != 2 {
		t.Fatalf("second confirmation reply not routed: %+v", h.chat.offers)
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), h.chat.offers[1]) {
		t.Fatal("confirmation was not consumed")
	}
	if len(h.probe.spaceChanges) != 1 || h.probe.spaceChanges[0].Target.ID != spaceID {
		t.Fatalf("confirmed change target = %+v", h.probe.spaceChanges)
	}
}

func TestCommandCooldownIsSharedAcrossSurfacesAndPerActor(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	now := time.Unix(2000, 0)
	h.cmd.SetNow(func() time.Time { return now })
	room := id.RoomID("!room:test")
	owner := id.UserID("@owner:test")
	admin := id.UserID("@admin:test")
	testsupport.Room(t, h.fx.Bot, room, "Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100, admin: 50})
	msg := chatMsg(t, h, room, owner, "show")
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{Feature: "probe", Command: "show"}); !sent || len(h.probe.calls) != 1 {
		t.Fatalf("first read-only command failed: calls=%d", len(h.probe.calls))
	}
	// A typed command from the same actor is rejected by the same gate.
	h.message(t, room, owner, "!butler probe show")
	if len(h.probe.calls) != 1 || !contains(h.lastReply(t, room), "wait a second") {
		t.Fatalf("typed command bypassed cooldown: calls=%d reply=%q", len(h.probe.calls), h.lastReply(t, room))
	}
	// Another actor has an independent gate.
	h.message(t, room, admin, "!butler probe show")
	if len(h.probe.calls) != 2 {
		t.Fatalf("other actor was blocked: calls=%d reply=%q", len(h.probe.calls), h.lastReply(t, room))
	}
	now = now.Add(time.Second)
	preview, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{Feature: "probe", Command: "run"})
	if !sent || !contains(preview, "Reply yes") {
		t.Fatalf("preview failed: sent=%v preview=%q", sent, preview)
	}
	yes := chatMsg(t, h, room, owner, "yes")
	if !h.cmd.HandleChatFollowUp(context.Background(), yes) || len(h.probe.defaultCalls) != 1 {
		t.Fatalf("confirmation did not execute: calls=%d", len(h.probe.defaultCalls))
	}
	// Confirmation execution consumed the actor's next command slot.
	h.message(t, room, owner, "!butler probe show")
	if len(h.probe.calls) != 2 || !contains(h.lastReply(t, room), "wait a second") {
		t.Fatalf("confirmation did not consume cooldown: calls=%d reply=%q", len(h.probe.calls), h.lastReply(t, room))
	}
}

func TestRoomLocalDefaultTargetDoesNotFallThroughToParent(t *testing.T) {
	h := newHarness(t)
	root, channel, owner, _ := setupSpace(t, h)
	room := id.RoomID("!local:test")
	localOwner := id.UserID("@local:test")
	testsupport.Room(t, h.fx.Bot, room, "Local", "room", event.JoinRuleInvite, localOwner, map[id.UserID]int{localOwner: 100})
	testsupport.Child(t, h.fx.Bot, root, room, true)
	// The Space owner can govern the child room via Space authority, but the
	// room-local command must default to the current room and deny, not
	// silently fall through to the parent Space.
	h.message(t, room, owner, "!butler probe localowner")
	if len(h.probe.calls) != 0 || !contains(h.lastReply(t, room), "Permission denied") {
		t.Fatalf("room-local default fell through: calls=%d reply=%q", len(h.probe.calls), h.lastReply(t, room))
	}
	_ = channel
}

func TestMixedTargetCommandPromptsInsteadOfSilentlyEscalating(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, _, owner, _ := setupSpace(t, h)
	room := id.RoomID("!mixed-local:test")
	founder := id.UserID("@mixed-founder:test")
	testsupport.Room(t, h.fx.Bot, room, "Local", "room", event.JoinRuleInvite, founder, map[id.UserID]int{founder: 100, owner: 0})
	testsupport.Child(t, h.fx.Bot, root, room, true)
	// The room itself is denied room-local authority, but the enclosing Space
	// is authorized. AI must ask before using the broader target.
	view := h.cmd.ChatView(command.ChatMessage{RoomID: room, Actor: owner, IsDM: false})
	item, ok := chatViewCommand(view, "probe", "localowner")
	if !ok || !contains(item.Where, "not authorized") {
		t.Fatalf("mixed command availability = %+v, %v", item, ok)
	}
	prompt, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, room, owner, "change"), command.ToolCall{Feature: "probe", Command: "localowner"})
	if !sent || !contains(prompt, string(root)) || len(h.probe.calls) != 0 {
		t.Fatalf("mixed command did not prompt: sent=%v prompt=%q calls=%d", sent, prompt, len(h.probe.calls))
	}
	choice := promptChoiceFor(t, prompt, root)
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, room, owner, choice)) {
		t.Fatal("mixed command target choice was not consumed")
	}
	if got := h.lastReply(t, room); got != "local owner ok" {
		t.Fatalf("chosen enclosing Space failed: %+v reply=%q", h.probe.calls, got)
	}
}

func TestToolArgumentsCannotSmuggleATarget(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, _, owner, _ := setupSpace(t, h)
	_, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, root, owner, "show"), command.ToolCall{
		Feature: "probe", Command: "show", Arguments: map[string]string{"target": "!other:test"},
	})
	if !sent || len(h.probe.calls) != 0 || !contains(h.lastReply(t, root), "Invalid arguments") {
		t.Fatalf("target argument was not rejected: calls=%d reply=%q", len(h.probe.calls), h.lastReply(t, root))
	}
}
