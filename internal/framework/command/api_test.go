// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	feature "github.com/plauderparty/butler/internal/framework"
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

func promptChoiceFor(t *testing.T, h *harness, prompt string, roomID id.RoomID) string {
	t.Helper()
	info, ok := h.fx.Bot.RoomInfo(roomID)
	if !ok {
		t.Fatalf("target %s not known", roomID)
	}
	label := info.Name
	for _, line := range strings.Split(prompt, "\n") {
		number, rest, cut := strings.Cut(line, ". ")
		if !cut || rest != label {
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
	view := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: s1, Actor: owner, IsDM: false})
	_, ok := chatViewCommand(view, "probe", "spaceshow")
	if !ok {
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
	roomView := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: child, Actor: owner, IsDM: false})
	_, ok = chatViewCommand(roomView, "probe", "spaceshow")
	if !ok {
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
	if !sent || !contains(prompt, "Space One") || !contains(prompt, "Space Two") {
		t.Fatalf("DM prompt did not list authorized Spaces: sent=%v prompt=%q", sent, prompt)
	}
	if contains(prompt, string(s1)) || contains(prompt, string(s2)) {
		t.Fatalf("DM prompt exposed a room ID: %q", prompt)
	}
	choice := promptChoiceFor(t, h, prompt, s2)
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
	if !sent || !contains(prompt, "1. A") || !contains(prompt, "2. B") {
		t.Fatalf("multi-parent prompt missing: sent=%v prompt=%q", sent, prompt)
	}
	if contains(prompt, string(a)) || contains(prompt, string(b)) {
		t.Fatalf("multi-parent prompt exposed a room ID: %q", prompt)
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
	if !sent || !contains(preview, "This will change Space.") || !contains(preview, "Reply yes") || len(h.probe.spaceChanges) != 0 {
		t.Fatalf("preview failed: sent=%v preview=%q calls=%d", sent, preview, len(h.probe.spaceChanges))
	}
	if contains(preview, string(spaceID)) {
		t.Fatalf("preview exposed the target room ID: %q", preview)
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
	view := h.cmd.ChatView(context.Background(), command.ChatMessage{RoomID: room, Actor: owner, IsDM: false})
	if _, ok := chatViewCommand(view, "probe", "localowner"); !ok {
		t.Fatalf("mixed command availability = %+v", view.Commands)
	}
	prompt, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, room, owner, "change"), command.ToolCall{Feature: "probe", Command: "localowner"})
	if !sent || !contains(prompt, "1. Space") || len(h.probe.calls) != 0 {
		t.Fatalf("mixed command did not prompt: sent=%v prompt=%q calls=%d", sent, prompt, len(h.probe.calls))
	}
	if contains(prompt, string(root)) {
		t.Fatalf("mixed prompt exposed a room ID: %q", prompt)
	}
	choice := promptChoiceFor(t, h, prompt, root)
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

func TestTargetHintResolvesOnlyAuthorizedPartialNames(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	one := id.RoomID("!one:test")
	two := id.RoomID("!two:test")
	secret := id.RoomID("!secret:test")
	other := id.UserID("@other:test")
	addSpace(t, h, one, "Space One", owner)
	addSpace(t, h, two, "Space Two", owner)
	addSpace(t, h, secret, "Secret Lab", other)
	dm := id.RoomID("!dm:test")
	addDM(t, h, dm, owner)
	msg := chatMsg(t, h, dm, owner, "show the room")

	// A unique partial name is resolved by the framework without a model or
	// user clarification round trip.
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "spaceshow", TargetHint: "two",
	}); !sent {
		t.Fatal("partial target tool call was not answered")
	}
	if len(h.probe.spaceCalls) != 1 || h.probe.spaceCalls[0].Target.ID != two {
		t.Fatalf("partial target = %+v, want %s", h.probe.spaceCalls, two)
	}

	// No authorized match fails closed, does not fall through to a default,
	// and does not reveal an unauthorized target with a matching name.
	before := len(h.probe.spaceCalls)
	for _, action := range []string{"secret", "missing"} {
		_, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
			Feature: "probe", Command: "spaceshow", TargetHint: action,
		})
		if !sent {
			continue
		}
		got := h.lastReply(t, dm)
		if !contains(got, "couldn't find a matching") || contains(got, "Secret Lab") || contains(got, string(secret)) {
			t.Fatalf("unmatched hint %q reply = %q", action, got)
		}
	}
	if len(h.probe.spaceCalls) != before {
		t.Fatal("unmatched target hint executed a command")
	}

	// An ambiguous fragment narrows the framework-owned prompt to matching
	// authorized targets and does not execute yet.
	prompt, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "spaceshow", TargetHint: "space",
	})
	if !sent || !contains(prompt, "Space One") || !contains(prompt, "Space Two") || contains(prompt, "Secret Lab") {
		t.Fatalf("ambiguous hint prompt = %q", prompt)
	}
	if len(h.probe.spaceCalls) != before {
		t.Fatal("ambiguous target hint executed a command")
	}
}

func TestManagedTargetsExcludeAdminAndPreflightBeforeConfirmation(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	root := id.RoomID("!root:test")
	voice := id.RoomID("!voice:test")
	admin := id.RoomID("!admin:test")
	dm := id.RoomID("!dm:test")
	addSpace(t, h, root, "Root", owner)
	addRoomUnder(t, h, voice, "Voice Room", root, owner)
	addRoomUnder(t, h, admin, "plauder.party Admin Room", root, owner)
	testsupport.State(t, h.fx.Bot, admin, event.StateCanonicalAlias, "", map[string]any{"alias": "#admins:test"})
	addDM(t, h, dm, owner)
	msg := chatMsg(t, h, dm, owner, "delete the voice room")

	// A feature resolver may only enumerate its own resources, and the
	// framework independently removes the homeserver admin room even if the
	// resolver mistakenly offers it.
	h.probe.managedTargets = []feature.TargetCandidate{
		{Kind: feature.KindRoom, ID: voice},
		{Kind: feature.KindRoom, ID: admin},
	}
	before := h.probe.preflightCalls
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "managedchange", TargetHint: "admin",
	}); !sent || contains(h.lastReply(t, dm), "Reply yes") || len(h.probe.managedCalls) != 0 {
		t.Fatalf("admin hint reached confirmation: sent=%v reply=%q calls=%d", sent, h.lastReply(t, dm), len(h.probe.managedCalls))
	}
	preview, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "managedchange", TargetHint: "voice",
	})
	if !sent || !contains(preview, "Voice Room") || !contains(preview, "Reply yes") {
		t.Fatalf("managed target preview = %q sent=%v", preview, sent)
	}
	if contains(preview, "Admin Room") || len(h.probe.managedCalls) != 0 {
		t.Fatalf("preview was not restricted to the managed target: %q calls=%d", preview, len(h.probe.managedCalls))
	}
	if h.probe.preflightCalls != before+1 {
		t.Fatalf("preflight calls before confirmation = %d, want %d", h.probe.preflightCalls, before+1)
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "yes")) {
		t.Fatal("confirmation was not consumed")
	}
	if len(h.probe.managedCalls) != 1 || h.probe.managedCalls[0].Target.ID != voice {
		t.Fatalf("confirmed managed target = %+v", h.probe.managedCalls)
	}
	if h.probe.preflightCalls != before+2 {
		t.Fatalf("preflight was not repeated at execution: %d", h.probe.preflightCalls)
	}

	// A failed preflight must reject before any confirmation is stored.
	h.probe.preflightReject = errors.New("not a managed voice room")
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "managedchange", TargetHint: "voice",
	}); !sent || contains(h.lastReply(t, dm), "Reply yes") || !contains(h.lastReply(t, dm), "not a managed voice room") {
		t.Fatalf("failed preflight showed a confirmation: sent=%v reply=%q", sent, h.lastReply(t, dm))
	}
	if len(h.probe.managedCalls) != 1 {
		t.Fatalf("failed preflight executed the handler: calls=%d", len(h.probe.managedCalls))
	}

	// A proposal that becomes invalid before confirmation must fail safely.
	h.probe.preflightReject = nil
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "managedchange", TargetHint: "voice",
	}); !sent {
		t.Fatal("valid proposal was not answered")
	}
	h.probe.preflightReject = errors.New("target is no longer managed")
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "yes")) {
		t.Fatal("stale confirmation was not consumed")
	}
	if len(h.probe.managedCalls) != 1 || !contains(h.lastReply(t, dm), "target is no longer managed") {
		t.Fatalf("stale confirmation executed: calls=%d reply=%q", len(h.probe.managedCalls), h.lastReply(t, dm))
	}

	// The generic target path also never advertises the admin room.
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, command.ToolCall{
		Feature: "probe", Command: "roomshow", TargetHint: "admin",
	}); !sent || contains(h.lastReply(t, dm), "Reply yes") {
		t.Fatalf("generic admin target was offered: sent=%v reply=%q", sent, h.lastReply(t, dm))
	}
}

func TestExplicitTypedTargetMustBeInManagedResolverSet(t *testing.T) {
	h := newHarness(t)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!root:test")
	voice := id.RoomID("!voice:test")
	admin := id.RoomID("!admin:test")
	addSpace(t, h, root, "Root", owner)
	addRoomUnder(t, h, voice, "Voice Room", root, owner)
	addRoomUnder(t, h, admin, "plauder.party Admin Room", root, owner)
	testsupport.State(t, h.fx.Bot, admin, event.StateCanonicalAlias, "", map[string]any{"alias": "#admins:test"})
	h.probe.managedTargets = []feature.TargetCandidate{
		{Kind: feature.KindRoom, ID: voice},
		{Kind: feature.KindRoom, ID: admin},
	}
	h.message(t, root, owner, "!butler probe managedchange --room "+string(voice))
	if len(h.probe.managedCalls) != 1 || h.probe.managedCalls[0].Target.ID != voice {
		t.Fatalf("explicit managed target = %+v", h.probe.managedCalls)
	}
	before := len(h.probe.managedCalls)
	h.message(t, root, owner, "!butler probe managedchange --room "+string(admin))
	if len(h.probe.managedCalls) != before {
		t.Fatal("explicit admin target executed a managed command")
	}
	if got := h.lastReply(t, root); !contains(got, "homeserver admin room") {
		t.Fatalf("explicit admin target reply = %q", got)
	}
}
