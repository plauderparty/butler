// SPDX-License-Identifier: GPL-3.0-or-later

package commands_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/commands"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type probeFeature struct {
	calls        []*feature.CommandContext
	defaultCalls []*feature.CommandContext
}

func (p *probeFeature) Manifest() feature.Manifest {
	return feature.Manifest{Key: "probe", Name: "Probe", Description: "test", Role: access.Owner}
}
func (p *probeFeature) Register(h *feature.Host) error {
	if err := h.Command(feature.CommandSpec{Name: "show", Summary: "capture", Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
		p.calls = append(p.calls, c)
		return feature.Response{Text: "ok"}, nil
	}}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Name: "run", Summary: "default capture", Default: true,
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.defaultCalls = append(p.defaultCalls, c)
			return feature.Response{Text: "default ok"}, nil
		},
	})
}

type harness struct {
	fx    *testsupport.Fixture
	sp    *spaces.Service
	reg   *feature.Registry
	cmd   *commands.Router
	probe *probeFeature
}

func newHarness(t *testing.T) *harness {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	bus.Start(context.Background(), 1)
	t.Cleanup(bus.Stop)
	store := feature.NewStore(fx.App)
	reg := feature.NewRegistry()
	probe := &probeFeature{}
	if err := reg.Add(probe); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, store); err != nil {
		t.Fatal(err)
	}
	return &harness{fx: fx, sp: sp, reg: reg, probe: probe, cmd: commands.New(fx.Bot, sp, reg, log)}
}

func (h *harness) message(t *testing.T, room id.RoomID, sender id.UserID, body string) {
	t.Helper()
	h.messageContent(t, room, sender, map[string]any{"msgtype": "m.text", "body": body})
}

func (h *harness) messageContent(t *testing.T, room id.RoomID, sender id.UserID, raw map[string]any) {
	t.Helper()
	evt := &event.Event{
		ID: id.EventID("$msg-" + time.Now().Format("150405.000000000")), RoomID: room, Sender: sender,
		Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
		Content: event.Content{Raw: raw},
	}
	evt.Type.Class = event.MessageEventType
	h.cmd.HandleMatrixEvent(context.Background(), evt)
}

func (h *harness) lastReply(t *testing.T, room id.RoomID) string {
	t.Helper()
	records, err := h.fx.App.FindRecordsByFilter(pb.CollectionOutbox, "room_id = {:r}", "created", 50, 0, map[string]any{"r": string(room)})
	if err != nil || len(records) == 0 {
		all, _ := h.fx.App.FindAllRecords(pb.CollectionOutbox)
		for _, r := range all {
			t.Logf("outbox room=%s content=%v", r.GetString(pb.FieldRoomID), r.Get(pb.FieldContent))
		}
		t.Fatalf("no reply: %v", err)
	}
	rec := records[len(records)-1]
	data, _ := json.Marshal(rec.Get(pb.FieldContent))
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	body, _ := m["body"].(string)
	return body
}

func setupSpace(t *testing.T, h *harness) (id.RoomID, id.RoomID, id.UserID, id.UserID) {
	root := id.RoomID("!space:test")
	channel := id.RoomID("!channel:test")
	owner := id.UserID("@owner:test")
	member := id.UserID("@member:test")
	admin := id.UserID("@admin:test")
	testsupport.Room(t, h.fx.Bot, root, "Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100, admin: 50, member: 0})
	testsupport.Room(t, h.fx.Bot, channel, "Channel", "room", event.JoinRulePublic, admin, map[id.UserID]int{admin: 100, member: 0})
	testsupport.Member(t, h.fx.Bot, channel, owner, "join")
	testsupport.Child(t, h.fx.Bot, root, channel, true)
	return root, channel, owner, member
}

func TestSpaceChatDefaultsToExpandedTree(t *testing.T) {
	h := newHarness(t)
	root, channel, owner, _ := setupSpace(t, h)
	h.message(t, root, owner, "!butler probe show")
	if len(h.probe.calls) != 1 {
		t.Fatalf("calls = %d\nreply=%s", len(h.probe.calls), h.lastReply(t, root))
	}
	c := h.probe.calls[0]
	if c.Target.Kind != spaces.KindSpace || c.Target.ID != root || len(c.Target.Nodes) != 2 {
		t.Fatalf("target = %+v", c.Target)
	}
	found := false
	for _, n := range c.Target.Nodes {
		if n.RoomID == channel && n.Verified {
			found = true
		}
	}
	if !found {
		t.Fatal("expanded target is missing verified channel")
	}
}

func TestChannelChatDefaultsToChannelAndExplicitSpaceOverrides(t *testing.T) {
	h := newHarness(t)
	root, channel, owner, _ := setupSpace(t, h)
	h.message(t, channel, owner, "!butler probe show")
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != channel || h.probe.calls[0].Role != access.Owner {
		t.Fatalf("calls=%d target=%+v reply=%s", len(h.probe.calls), h.probe.calls, h.lastReply(t, channel))
	}
	h.message(t, channel, owner, "!butler probe show --space "+string(root))
	if len(h.probe.calls) != 2 || h.probe.calls[1].Target.Kind != spaces.KindSpace || h.probe.calls[1].Target.ID != root {
		t.Fatalf("explicit space override not applied: %+v", h.probe.calls)
	}
}

func TestNonOwnerDeniedByFramework(t *testing.T) {
	h := newHarness(t)
	root, _, _, member := setupSpace(t, h)
	h.message(t, root, member, "!butler probe show")
	if len(h.probe.calls) != 0 {
		t.Fatal("member executed owner-only command")
	}
	reply := h.lastReply(t, root)
	if !contains(reply, "Permission denied") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestDirectChatPromptsForTarget(t *testing.T) {
	h := newHarness(t)
	root, channel, owner, _ := setupSpace(t, h)
	dm := id.RoomID("!dm:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })

	h.message(t, dm, owner, "!butler probe show")
	if len(h.probe.calls) != 0 {
		t.Fatal("command without target must not execute in DM")
	}
	prompt := h.lastReply(t, dm)
	if !contains(prompt, "needs a target") || !contains(prompt, string(root)) {
		t.Fatalf("prompt = %q", prompt)
	}
	h.message(t, dm, owner, "1")
	if len(h.probe.calls) != 1 {
		t.Fatalf("reply target did not execute; reply=%s", h.lastReply(t, dm))
	}
	if h.probe.calls[0].Target.ID != root || h.probe.calls[0].Target.Kind != spaces.KindSpace {
		t.Fatalf("target = %+v", h.probe.calls[0].Target)
	}
	// Explicit flag in DM skips the prompt.
	h.message(t, dm, owner, "!butler probe show --room "+string(channel))
	if len(h.probe.calls) != 2 || h.probe.calls[1].Target.ID != channel {
		t.Fatalf("explicit DM target failed: %+v", h.probe.calls)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestMessageEditsAndInvalidTargetFlagsAreIgnored(t *testing.T) {
	h := newHarness(t)
	_, _, owner, _ := setupSpace(t, h)
	edit := &event.Event{
		ID: "$edit:test", RoomID: "!channel:test", Sender: owner,
		Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
		Content: event.Content{Raw: map[string]any{
			"msgtype": "m.text", "body": "!butler probe show",
			"m.relates_to": map[string]any{"rel_type": "m.replace", "event_id": "$old"},
		}},
	}
	edit.Type.Class = event.MessageEventType
	h.cmd.HandleMatrixEvent(context.Background(), edit)
	if len(h.probe.calls) != 0 {
		t.Fatal("a message edit was executed as a command")
	}
	h.message(t, "!channel:test", owner, "!butler probe show --room !space:test")
	if len(h.probe.calls) != 0 {
		t.Fatal("a Space was accepted through --room")
	}
}

func TestFormattedMatrixMentionResolvesTargetAndUser(t *testing.T) {
	h := newHarness(t)
	root, _, owner, _ := setupSpace(t, h)
	hs := testsupport.NewFakeHomeserver(t)
	hs.SetAlias("#kandru:plauder.party", root)
	testsupport.AttachFakeClient(t, h.fx.Bot, hs.Server.URL)

	h.messageContent(t, root, owner, map[string]any{
		"msgtype":        "m.text",
		"body":           "!butler probe show --space #Kandru.Network",
		"format":         "org.matrix.custom.html",
		"formatted_body": `!butler probe show --space <a href="matrix:r/kandru:plauder.party">#Kandru.Network</a>`,
	})
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != root {
		t.Fatalf("formatted alias target failed: calls=%+v reply=%s", h.probe.calls, h.lastReply(t, root))
	}

	h.messageContent(t, root, owner, map[string]any{
		"msgtype":        "m.text",
		"body":           "!butler probe Kalle",
		"format":         "org.matrix.custom.html",
		"formatted_body": `!butler probe <a href="matrix:u/kalle:plauder.party">Kalle</a>`,
	})
	if len(h.probe.defaultCalls) != 1 || len(h.probe.defaultCalls[0].Args) != 1 || h.probe.defaultCalls[0].Args[0] != "@kalle:plauder.party" {
		t.Fatalf("formatted user mention failed: calls=%+v reply=%s", h.probe.defaultCalls, h.lastReply(t, root))
	}
}

func TestFormattedMatrixMentionResolvesDMReply(t *testing.T) {
	h := newHarness(t)
	root, _, owner, _ := setupSpace(t, h)
	dm := id.RoomID("!dm:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	hs := testsupport.NewFakeHomeserver(t)
	hs.SetAlias("#kandru:plauder.party", root)
	testsupport.AttachFakeClient(t, h.fx.Bot, hs.Server.URL)

	h.message(t, dm, owner, "!butler probe show")
	if len(h.probe.calls) != 0 {
		t.Fatal("DM command without target must prompt")
	}
	h.messageContent(t, dm, owner, map[string]any{
		"msgtype":        "m.text",
		"body":           "#Kandru.Network",
		"format":         "org.matrix.custom.html",
		"formatted_body": `<a href="matrix:r/kandru:plauder.party">#Kandru.Network</a>`,
	})
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != root {
		t.Fatalf("formatted DM reply failed: calls=%+v reply=%s", h.probe.calls, h.lastReply(t, dm))
	}
}

func TestMalformedTargetsAreRejectedLocally(t *testing.T) {
	h := newHarness(t)
	root, _, owner, _ := setupSpace(t, h)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, h.fx.Bot, hs.Server.URL)

	h.message(t, root, owner, "!butler probe show --space #Kandru.Network")
	if len(h.probe.calls) != 0 {
		t.Fatal("malformed alias must not execute")
	}
	reply := h.lastReply(t, root)
	if !contains(reply, "invalid room alias") || !contains(reply, "#alias:server") {
		t.Fatalf("reply = %q", reply)
	}

	h.message(t, root, owner, "!butler probe show --room !space")
	if len(h.probe.calls) != 0 {
		t.Fatal("malformed room ID must not execute")
	}
	reply = h.lastReply(t, root)
	if !contains(reply, "invalid room ID") || !contains(reply, "!id:server") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestDefaultCommandFallback(t *testing.T) {
	h := newHarness(t)
	root, _, owner, _ := setupSpace(t, h)
	h.message(t, root, owner, "!butler probe")
	if len(h.probe.defaultCalls) != 1 || h.probe.defaultCalls[0].Target.ID != root {
		t.Fatalf("default command without args failed: %d", len(h.probe.defaultCalls))
	}
	h.message(t, root, owner, "!butler probe kalle --space "+string(root))
	if len(h.probe.defaultCalls) != 2 || len(h.probe.defaultCalls[1].Args) != 1 || h.probe.defaultCalls[1].Args[0] != "kalle" {
		t.Fatalf("default command with arg/flag failed: %+v", h.probe.defaultCalls)
	}
	h.message(t, root, owner, "!butler probe show")
	if len(h.probe.calls) != 1 {
		t.Fatal("registered command stopped working after default fallback")
	}
}
