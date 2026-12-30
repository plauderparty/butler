// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/command"
)

func TestDirectOnlyCommandsExistOnlyInTheAdministrationSurface(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	space := id.RoomID("!space:test")
	channel := id.RoomID("!channel:test")
	dm := id.RoomID("!dm:test")
	addSpace(t, h, space, "Space", owner)
	addRoomUnder(t, h, channel, "Channel", space, owner)
	addDM(t, h, dm, owner)

	groupView := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: space, Actor: owner, IsDM: false})
	if _, ok := chatViewCommand(groupView, "probe", "adminonly"); ok {
		t.Fatal("direct-only command was advertised in a group")
	}
	dmView := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: dm, Actor: owner, IsDM: true})
	if _, ok := chatViewCommand(dmView, "probe", "adminonly"); !ok {
		t.Fatal("direct-only command was not advertised in the direct chat")
	}

	h.message(t, space, owner, "!butler probe adminonly")
	if len(h.probe.adminCalls) != 0 || !strings.Contains(h.lastReply(t, space), "direct chat") {
		t.Fatalf("group invocation was not refused: calls=%d reply=%q", len(h.probe.adminCalls), h.lastReply(t, space))
	}
	_, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, space, owner, "admin"), command.ToolCall{Feature: "probe", Command: "probe/adminonly"})
	if !sent || len(h.probe.adminCalls) != 0 {
		t.Fatalf("group model proposal executed: sent=%v calls=%d", sent, len(h.probe.adminCalls))
	}

	h.message(t, space, owner, "!butler probe help")
	if strings.Contains(h.lastReply(t, space), "adminonly") {
		t.Fatalf("group help exposed a direct-only command: %q", h.lastReply(t, space))
	}
	h.message(t, dm, owner, "!butler probe help")
	if !strings.Contains(h.lastReply(t, dm), "adminonly") {
		t.Fatalf("direct help omitted a direct-only command: %q", h.lastReply(t, dm))
	}

	reply, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, dm, owner, "admin"), command.ToolCall{Feature: "probe", Command: "probe/adminonly"})
	if !sent || reply != "admin ok" || len(h.probe.adminCalls) != 1 || h.probe.adminCalls[0].Target.ID != space {
		t.Fatalf("direct invocation failed: sent=%v reply=%q calls=%+v", sent, reply, h.probe.adminCalls)
	}
}

func TestApplicableFiltersDiscoveryAndChoicesButNotExplicitCommands(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	first := id.RoomID("!first:test")
	second := id.RoomID("!second:test")
	dm := id.RoomID("!dm:test")
	addSpace(t, h, first, "First", owner)
	addSpace(t, h, second, "Second", owner)
	addDM(t, h, dm, owner)

	h.probe.applicableTarget = first
	view := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: dm, Actor: owner, IsDM: true})
	if _, ok := chatViewCommand(view, "probe", "conditional"); !ok {
		t.Fatal("applicable command was not advertised")
	}
	reply, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, dm, owner, "conditional"), command.ToolCall{Feature: "probe", Command: "probe/conditional"})
	if !sent || reply != "conditional ok" || len(h.probe.conditionalCalls) != 1 || h.probe.conditionalCalls[0].Target.ID != first {
		t.Fatalf("sole applicable choice was not used: sent=%v reply=%q calls=%+v", sent, reply, h.probe.conditionalCalls)
	}

	h.probe.applicableTarget = ""
	view = h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: dm, Actor: owner, IsDM: true})
	if _, ok := chatViewCommand(view, "probe", "conditional"); ok {
		t.Fatal("inapplicable command was advertised")
	}
	before := len(h.probe.conditionalCalls)
	_, sent = h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, dm, owner, "conditional"), command.ToolCall{Feature: "probe", Command: "probe/conditional"})
	if !sent || len(h.probe.conditionalCalls) != before {
		t.Fatalf("inapplicable model proposal executed: sent=%v calls=%+v", sent, h.probe.conditionalCalls)
	}

	h.message(t, dm, owner, "!butler probe conditional --space "+string(first))
	if len(h.probe.conditionalCalls) != before+1 || h.probe.conditionalCalls[len(h.probe.conditionalCalls)-1].Target.ID != first {
		t.Fatalf("explicit typed command was incorrectly hidden: calls=%+v reply=%q", h.probe.conditionalCalls, h.lastReply(t, dm))
	}
}
