// SPDX-License-Identifier: GPL-3.0-or-later

package command_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	feature "github.com/plauderparty/butler/internal/framework"
	access "github.com/plauderparty/butler/internal/framework/access"
	commands "github.com/plauderparty/butler/internal/framework/command"
	frameworkstore "github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type probeFeature struct {
	calls            []*feature.CommandContext
	defaultCalls     []*feature.CommandContext
	spaceCalls       []*feature.CommandContext
	spaceChanges     []*feature.CommandContext
	managedTargets   []feature.TargetCandidate
	managedCalls     []*feature.CommandContext
	preflightCalls   int
	preflightReject  error
	contextCalls     []feature.Target
	directCalls      []*feature.CommandContext
	directPreflights int
	dynamicCalls     []*feature.CommandContext
	adminCalls       []*feature.CommandContext
	conditionalCalls []*feature.CommandContext
	applicableTarget id.RoomID
}

func (p *probeFeature) Manifest() feature.Manifest {
	return feature.Manifest{Key: "probe", Name: "Probe", Description: "test", Role: access.Admin, Chat: true}
}
func (p *probeFeature) Register(h *feature.Host) error {
	if err := h.Command(feature.CommandSpec{Name: "show", Summary: "capture", Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_show", Description: "show probe"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.calls = append(p.calls, c)
			return feature.Response{Text: "ok"}, nil
		}}); err != nil {
		return err
	}
	if err := h.ChatTrigger(feature.ChatTrigger{
		Name: "probe-word",
		Match: func(text string) (string, bool) {
			if !strings.HasPrefix(text, "hey probe ") {
				return "", false
			}
			return strings.TrimSpace(strings.TrimPrefix(text, "hey probe ")), true
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "owneronly", Summary: "owner scoped capture", Effect: feature.EffectReadOnly,
		Model:  &feature.ModelHint{Name: "probe_owneronly", Description: "owner probe"},
		Access: &feature.AccessRule{Role: access.Owner},
		Handler: func(_ context.Context, _ *feature.CommandContext) (feature.Response, error) {
			return feature.Response{Text: "owner ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "localowner", Summary: "room-local owner capture", Effect: feature.EffectReadOnly,
		Model:  &feature.ModelHint{Name: "probe_localowner", Description: "local owner probe"},
		Access: &feature.AccessRule{Role: access.Owner, RoomLocal: true},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			if c.Role != access.Owner {
				return feature.Response{}, fmt.Errorf("expected local owner role")
			}
			return feature.Response{Text: "local owner ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "contextread", Summary: "read context", ContextOnly: true, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_contextread", Description: "read context"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.contextCalls = append(p.contextCalls, c.Target)
			return feature.Response{Text: "context ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "roomshow", Summary: "show one room", Effect: feature.EffectReadOnly,
		Model:   &feature.ModelHint{Name: "probe_roomshow", Description: "show probe room"},
		Targets: []feature.Kind{feature.KindRoom},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			return feature.Response{Text: "room show ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "spaceshow", Summary: "show one Space", Effect: feature.EffectReadOnly,
		Model:   &feature.ModelHint{Name: "probe_spaceshow", Description: "show probe space"},
		Targets: []feature.Kind{feature.KindSpace},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.spaceCalls = append(p.spaceCalls, c)
			return feature.Response{Text: "space show ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "spacechange", Summary: "change one Space", Confirm: "change {target}",
		Effect:  feature.EffectChange,
		Model:   &feature.ModelHint{Name: "probe_spacechange", Description: "change probe space"},
		Targets: []feature.Kind{feature.KindSpace},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.spaceChanges = append(p.spaceChanges, c)
			return feature.Response{Text: "space change ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "managedchange", Summary: "change one managed room", Confirm: "change managed room {target}",
		Effect:  feature.EffectChange,
		Model:   &feature.ModelHint{Name: "probe_managedchange", Description: "change managed room"},
		Targets: []feature.Kind{feature.KindRoom},
		ResolveTargets: func(_ context.Context, _ feature.TargetQuery) ([]feature.TargetCandidate, error) {
			return append([]feature.TargetCandidate(nil), p.managedTargets...), nil
		},
		Preflight: func(_ context.Context, _ *feature.CommandContext) error {
			p.preflightCalls++
			return p.preflightReject
		},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.managedCalls = append(p.managedCalls, c)
			return feature.Response{Text: "managed ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "adminonly", Summary: "direct-chat only", DirectOnly: true,
		Targets: []feature.Kind{feature.KindSpace}, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_adminonly", Description: "admin only"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.adminCalls = append(p.adminCalls, c)
			return feature.Response{Text: "admin ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "conditional", Summary: "conditionally applicable",
		Targets: []feature.Kind{feature.KindSpace}, Effect: feature.EffectReadOnly,
		Model: &feature.ModelHint{Name: "probe_conditional", Description: "conditional"},
		Applicable: func(_ context.Context, c *feature.CommandContext) bool {
			return p.applicableTarget != "" && c.Target.ID == p.applicableTarget
		},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.conditionalCalls = append(p.conditionalCalls, c)
			return feature.Response{Text: "conditional ok"}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "directchange", Summary: "additive direct change", Effect: feature.EffectChange,
		SkipConfirmation: true,
		Preflight: func(context.Context, *feature.CommandContext) error {
			p.directPreflights++
			return nil
		},
		Model: &feature.ModelHint{Name: "probe_directchange", Description: "direct change"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.directCalls = append(p.directCalls, c)
			return feature.Response{Text: "direct ok"}, nil
		},
	}); err != nil {
		return err
	}
	modelParameters := feature.ModelParameterResolver(func(_ context.Context, _ feature.TargetQuery) ([]feature.Parameter, error) {
		return []feature.Parameter{{
			Name: "choice", Summary: "trusted phrase choice", Type: feature.ParameterEnum,
			Required: true, Values: []string{"Alpha Room", "Beta"}, Phrases: true,
		}}, nil
	})
	if err := h.Command(feature.CommandSpec{
		Name: "dynamicchange", Summary: "context-enum change", Effect: feature.EffectChange,
		ContextOnly: true, ModelParameters: modelParameters,
		Model: &feature.ModelHint{Name: "probe_dynamicchange", Description: "dynamic change"},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.dynamicCalls = append(p.dynamicCalls, c)
			return feature.Response{Text: "dynamic " + c.Arguments.String("choice")}, nil
		},
	}); err != nil {
		return err
	}
	if err := h.Command(feature.CommandSpec{
		Name: "hidden", Summary: "hidden from chat", Effect: feature.EffectReadOnly, HiddenFromChat: true,
		Handler: func(_ context.Context, _ *feature.CommandContext) (feature.Response, error) {
			return feature.Response{Text: "hidden ok"}, nil
		},
	}); err != nil {
		return err
	}
	return h.Command(feature.CommandSpec{
		Name: "run", Summary: "default capture", Default: true, Effect: feature.EffectChange,
		Model:      &feature.ModelHint{Name: "probe_run", Description: "run probe"},
		Parameters: []feature.Parameter{{Name: "who", Summary: "optional user", Type: feature.ParameterUser}},
		Handler: func(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
			p.defaultCalls = append(p.defaultCalls, c)
			return feature.Response{Text: "default ok"}, nil
		},
	})
}

type chatCapture struct {
	offers []commands.ChatMessage
}

func (c *chatCapture) Offer(msg commands.ChatMessage) bool {
	c.offers = append(c.offers, msg)
	return true
}

type harness struct {
	fx    *testsupport.Fixture
	sp    *spaces.Service
	reg   *feature.Registry
	cmd   *commands.Router
	probe *probeFeature
	chat  *chatCapture
	store *frameworkstore.Store
	clock time.Time
}

func newHarness(t *testing.T) *harness {
	return newHarnessWith(t)
}

func newHarnessWith(t *testing.T, extra ...feature.Feature) *harness {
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
	for _, f := range extra {
		if err := reg.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, store); err != nil {
		t.Fatal(err)
	}
	h := &harness{fx: fx, sp: sp, reg: reg, probe: probe, store: store, cmd: commands.New(fx.Bot, sp, reg, log), clock: time.Unix(1000, 0)}
	h.cmd.SetNow(func() time.Time { h.clock = h.clock.Add(2 * time.Second); return h.clock })
	return h
}

func (h *harness) enableChat() {
	h.chat = &chatCapture{}
	h.cmd.SetChat(h.chat)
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
	if !contains(prompt, "Which Space or room") || !contains(prompt, "Spaces:\n1. Space") || !contains(prompt, "Rooms:\n2. Channel") {
		t.Fatalf("prompt = %q", prompt)
	}
	if contains(prompt, string(root)) || contains(prompt, string(channel)) {
		t.Fatalf("prompt exposed a room ID: %q", prompt)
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

func TestTargetPromptGroupsSortsAndOmitsEmptySections(t *testing.T) {
	t.Run("both sections", func(t *testing.T) {
		h := newHarness(t)
		owner := id.UserID("@owner:test")
		dm := id.RoomID("!dm:test")
		addDM(t, h, dm, owner)
		rooms := []struct {
			id, name, kind string
		}{
			{id: "!zeta-space:test", name: "Zeta Space", kind: "space"},
			{id: "!alpha-space:test", name: "Alpha Space", kind: "space"},
			{id: "!beta-room:test", name: "Beta Room", kind: "room"},
			{id: "!gamma-room:test", name: "gamma room", kind: "room"},
		}
		for _, room := range rooms {
			testsupport.Room(t, h.fx.Bot, id.RoomID(room.id), room.name, room.kind, event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
		}
		h.message(t, dm, owner, "!butler probe show")
		prompt := h.lastReply(t, dm)
		want := "Spaces:\n1. Alpha Space\n2. Zeta Space\n\nRooms:\n3. Beta Room\n4. gamma room"
		if !contains(prompt, want) {
			t.Fatalf("prompt = %q, want section %q", prompt, want)
		}
		for _, room := range rooms {
			if contains(prompt, room.id) {
				t.Fatalf("prompt exposed room ID %q: %q", room.id, prompt)
			}
		}
	})

	t.Run("only rooms omits spaces", func(t *testing.T) {
		h := newHarness(t)
		owner := id.UserID("@owner:test")
		dm := id.RoomID("!dm:test")
		addDM(t, h, dm, owner)
		testsupport.Room(t, h.fx.Bot, "!only-room:test", "Only Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
		testsupport.Room(t, h.fx.Bot, "!second-room:test", "Second Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
		h.message(t, dm, owner, "!butler probe show")
		prompt := h.lastReply(t, dm)
		if !contains(prompt, "Rooms:\n1. Only Room\n2. Second Room") || contains(prompt, "Spaces:") {
			t.Fatalf("prompt = %q", prompt)
		}
	})

	t.Run("only spaces omits rooms", func(t *testing.T) {
		h := newHarness(t)
		owner := id.UserID("@owner:test")
		dm := id.RoomID("!dm:test")
		addDM(t, h, dm, owner)
		testsupport.Room(t, h.fx.Bot, "!only-space:test", "Only Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
		testsupport.Room(t, h.fx.Bot, "!second-space:test", "Second Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
		h.message(t, dm, owner, "!butler probe show")
		prompt := h.lastReply(t, dm)
		if !contains(prompt, "Spaces:\n1. Only Space\n2. Second Space") || contains(prompt, "Rooms:") {
			t.Fatalf("prompt = %q", prompt)
		}
	})
}

func TestTargetReplyAcceptsTrailingPunctuationAndNames(t *testing.T) {
	h := newHarness(t)
	owner := id.UserID("@owner:test")
	dm := id.RoomID("!dm:test")
	addDM(t, h, dm, owner)
	alpha := id.RoomID("!alpha-space:test")
	gamma := id.RoomID("!gamma-room:test")
	testsupport.Room(t, h.fx.Bot, alpha, "Alpha Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, h.fx.Bot, gamma, "gamma room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})

	h.message(t, dm, owner, "!butler probe show")
	h.message(t, dm, owner, "1.")
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != alpha {
		t.Fatalf("numbered reply target = %+v, reply=%q", h.probe.calls, h.lastReply(t, dm))
	}

	h.message(t, dm, owner, "!butler probe show")
	h.message(t, dm, owner, "GAMMA ROOM")
	if len(h.probe.calls) != 2 || h.probe.calls[1].Target.ID != gamma {
		t.Fatalf("named reply target = %+v, reply=%q", h.probe.calls, h.lastReply(t, dm))
	}

	// A response that is neither a listed number nor a readable target gets a
	// human error and keeps the pending prompt open.
	h.message(t, dm, owner, "!butler probe show")
	h.message(t, dm, owner, "nonsense")
	if len(h.probe.calls) != 2 {
		t.Fatalf("invalid reply executed a target: %+v", h.probe.calls)
	}
	invalid := h.lastReply(t, dm)
	if !contains(invalid, "couldn't find that Space or room") || contains(invalid, "expected a room/Space ID") {
		t.Fatalf("invalid reply message = %q", invalid)
	}
	h.message(t, dm, owner, "2.")
	if len(h.probe.calls) != 3 || h.probe.calls[2].Target.ID != gamma {
		t.Fatalf("pending prompt did not remain usable: %+v reply=%q", h.probe.calls, h.lastReply(t, dm))
	}
}

func TestAmbiguousTargetNameAsksForNumber(t *testing.T) {
	h := newHarness(t)
	owner := id.UserID("@owner:test")
	dm := id.RoomID("!dm:test")
	addDM(t, h, dm, owner)
	first := id.RoomID("!same-a:test")
	second := id.RoomID("!same-b:test")
	testsupport.Room(t, h.fx.Bot, first, "Same Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, h.fx.Bot, second, "Same Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})

	h.message(t, dm, owner, "!butler probe show")
	h.message(t, dm, owner, "Same Room")
	if len(h.probe.calls) != 0 {
		t.Fatalf("ambiguous name executed a target: %+v", h.probe.calls)
	}
	if reply := h.lastReply(t, dm); !contains(reply, "More than one Space or room has that name") {
		t.Fatalf("ambiguous reply = %q", reply)
	}
	h.message(t, dm, owner, "1")
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != first {
		t.Fatalf("number did not resolve ambiguous name: %+v", h.probe.calls)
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
	if len(h.probe.defaultCalls) != 1 || h.probe.defaultCalls[0].Arguments.String("who") != "@kalle:plauder.party" {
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

	h.message(t, root, owner, "!butler probe show --room !bad:server/path")
	if len(h.probe.calls) != 0 {
		t.Fatal("malformed room ID must not execute")
	}
	reply = h.lastReply(t, root)
	if !contains(reply, "invalid room ID") || !contains(reply, "!id or !id:server") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestServerlessRoomIDTargetsAndConfirmation(t *testing.T) {
	h := newHarness(t)
	owner := id.UserID("@owner:test")
	spaceID := id.RoomID("!serverless-voice-space")
	channelID := id.RoomID("!serverless-request-room")
	testsupport.Room(t, h.fx.Bot, spaceID, "Voice Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, h.fx.Bot, "!other-space:test", "Zulu Space", "space", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Room(t, h.fx.Bot, channelID, "Request Room", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	testsupport.Child(t, h.fx.Bot, spaceID, channelID, true)

	// Explicit typed targets resolve serverless room IDs without aliases.
	h.message(t, channelID, owner, "!butler probe show --space "+string(spaceID))
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != spaceID {
		t.Fatalf("serverless Space target = %+v reply=%q", h.probe.calls, h.lastReply(t, channelID))
	}
	h.message(t, channelID, owner, "!butler probe show --room "+string(channelID))
	if len(h.probe.calls) != 2 || h.probe.calls[1].Target.ID != channelID {
		t.Fatalf("serverless room target = %+v reply=%q", h.probe.calls, h.lastReply(t, channelID))
	}

	// Assistant target selection and confirmation preserve serverless IDs.
	dm := id.RoomID("!dm-serverless")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	msg := chatMsg(t, h, dm, owner, "change voice space")
	reply, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/spacechange"})
	if !sent || !contains(reply, "1. Voice Space") {
		t.Fatalf("serverless target prompt: sent=%v reply=%q", sent, reply)
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "1")) {
		t.Fatal("serverless target choice was not consumed")
	}
	if !contains(h.lastReply(t, dm), "Reply yes") || len(h.probe.spaceChanges) != 0 {
		t.Fatalf("confirmation preview missing or executed early: %q", h.lastReply(t, dm))
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "yes")) {
		t.Fatal("serverless target confirmation was not consumed")
	}
	if len(h.probe.spaceChanges) != 1 || h.probe.spaceChanges[0].Target.ID != spaceID {
		t.Fatalf("confirmed serverless target = %+v", h.probe.spaceChanges)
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
	if len(h.probe.defaultCalls) != 2 || h.probe.defaultCalls[1].Arguments.String("who") != "kalle" {
		t.Fatalf("default command with arg/flag failed: %+v", h.probe.defaultCalls)
	}
	h.message(t, root, owner, "!butler probe show")
	if len(h.probe.calls) != 1 {
		t.Fatal("registered command stopped working after default fallback")
	}
}

func TestChatRequiresMentionAndModeratorInGroups(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, _, owner, member := setupSpace(t, h)
	mention := map[string]any{"user_ids": []any{string(h.fx.Bot.UserID())}}
	withMention := func(body string) map[string]any {
		return map[string]any{"msgtype": "m.text", "body": body, "m.mentions": mention}
	}

	// Plain unmentioned text and a mentioned regular member are both ignored.
	h.message(t, root, owner, "status please")
	h.messageContent(t, root, member, withMention("Butler status please"))
	if len(h.chat.offers) != 0 {
		t.Fatalf("ineligible messages offered to chat: %+v", h.chat.offers)
	}

	h.messageContent(t, root, owner, withMention("@butler:test status please"))
	if len(h.chat.offers) != 1 {
		t.Fatalf("mentioned moderator message not offered: %d", len(h.chat.offers))
	}
	if got := h.chat.offers[0].Body; got != "status please" || h.chat.offers[0].Length != len("status please") {
		t.Fatalf("mention not removed or counted: %+v", h.chat.offers[0])
	}

	// A formatted room mention pill is removed by target, not by its label.
	h.messageContent(t, root, owner, map[string]any{
		"msgtype": "m.text", "body": "Butler: status now",
		"format": "org.matrix.custom.html", "formatted_body": `<a href="https://matrix.to/#/@butler:test">Butler</a>: status now`,
		"m.mentions": mention,
	})
	if len(h.chat.offers) != 2 || h.chat.offers[1].Body != "status now" {
		t.Fatalf("formatted mention handling failed: %+v", h.chat.offers)
	}

	// Feature-declared triggers add words without bypassing the role gate.
	h.message(t, root, member, "hey probe status")
	if len(h.chat.offers) != 2 {
		t.Fatal("regular member used a feature chat trigger")
	}
	h.message(t, root, owner, "hey probe status now")
	if len(h.chat.offers) != 3 || h.chat.offers[2].Body != "status now" {
		t.Fatalf("feature chat trigger failed: %+v", h.chat.offers)
	}
}

func TestExplicitCommandStillWinsOverMentionAndChat(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, _, owner, _ := setupSpace(t, h)
	h.messageContent(t, root, owner, map[string]any{
		"msgtype": "m.text", "body": "!butler probe show",
		"m.mentions": map[string]any{"user_ids": []any{string(h.fx.Bot.UserID())}},
	})
	if len(h.probe.calls) != 1 || len(h.chat.offers) != 0 {
		t.Fatalf("command precedence broken: calls=%d offers=%d", len(h.probe.calls), len(h.chat.offers))
	}
}

func TestChatDirectAdmissionUsesOwnerOrOperator(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	_, _, owner, member := setupSpace(t, h)
	dm := id.RoomID("!dm-member:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, member, map[id.UserID]int{member: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	h.message(t, dm, member, "hello")
	if len(h.chat.offers) != 0 {
		t.Fatal("regular member with no verified target was admitted to chat")
	}
	// A verified owner in a DM is admitted without a mention.
	ownerDM := id.RoomID("!dm-owner:test")
	testsupport.Room(t, h.fx.Bot, ownerDM, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(ownerDM, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	h.message(t, ownerDM, owner, "hello")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Body != "hello" {
		t.Fatalf("owner DM not offered: %+v", h.chat.offers)
	}
	// The global operator is admitted even without owning a known target.
	operator := id.UserID("@operator:test")
	h.fx.Cfg.Bot.OwnerMXIDs = []string{string(operator)}
	opDM := id.RoomID("!dm-op:test")
	testsupport.Room(t, h.fx.Bot, opDM, "DM", "room", event.JoinRuleInvite, operator, map[id.UserID]int{operator: 100})
	h.fx.Bot.UpdateRoomMeta(opDM, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	if !h.cmd.ChatActorAllowed(context.Background(), opDM, operator, true) {
		t.Fatal("global operator was not admitted to direct chat")
	}
	// With no concrete authorized target the operator gets no misleading
	// command list and no model request.
	h.message(t, opDM, operator, "hello")
	if len(h.chat.offers) != 1 {
		t.Fatalf("operator without targets was offered commands: %+v", h.chat.offers)
	}
}

func TestDMChatDoesNotRequireMentionAndCommandsBypassAI(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, _, owner, _ := setupSpace(t, h)
	dm := id.RoomID("!dm-direct:test")
	addDM(t, h, dm, owner)

	// A direct-chat owner can talk to the assistant without mentioning it.
	h.message(t, dm, owner, "hello there")
	if len(h.chat.offers) != 1 || h.chat.offers[0].Body != "hello there" {
		t.Fatalf("direct chat without mention = %+v", h.chat.offers)
	}
	// Explicit Butler commands are handled before assistant admission and
	// never produce an AI request.
	h.message(t, dm, owner, "!butler probe show --space "+string(root))
	if len(h.chat.offers) != 1 {
		t.Fatalf("!butler command reached assistant: %+v", h.chat.offers)
	}
	h.message(t, dm, owner, "!butler help")
	if len(h.chat.offers) != 1 || !contains(h.lastReply(t, dm), "Butler commands") {
		t.Fatalf("!butler help bypass failed: offers=%+v reply=%q", h.chat.offers, h.lastReply(t, dm))
	}
	if len(h.probe.calls) == 0 {
		t.Fatal("!butler command did not execute")
	}
}

func chatMsg(t *testing.T, h *harness, room id.RoomID, sender id.UserID, body string) commands.ChatMessage {
	t.Helper()
	evt := &event.Event{
		ID: id.EventID("$chat-" + time.Now().Format("150405.000000000")), RoomID: room, Sender: sender,
		Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
		Content: event.Content{Raw: map[string]any{"msgtype": "m.text", "body": body}},
	}
	evt.Type.Class = event.MessageEventType
	info, _ := h.fx.Bot.RoomInfo(room)
	return commands.ChatMessage{Event: evt, RoomID: room, Actor: sender, Body: body, Length: utf8.RuneCountInString(body), IsDM: info.IsDM(), Received: time.Now()}
}

func TestToolCallReadOnlyExecutesAndMutationConfirms(t *testing.T) {
	// Add argument-bearing and mutating probe commands.
	h := newHarness(t)
	h.enableChat()
	root, _, owner, _ := setupSpace(t, h)
	resp, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, root, owner, "show"), commands.ToolCall{
		Feature: "probe", Command: "probe/show", Arguments: map[string]string{},
	})
	if !sent || resp != "ok" || len(h.probe.calls) != 1 {
		t.Fatalf("read-only action: sent=%v resp=%q calls=%d", sent, resp, len(h.probe.calls))
	}

	// Confirmation is sender-scoped and successful only for the same actor.
	confirm := chatMsg(t, h, root, owner, "run it")
	action := commands.ToolCall{Feature: "probe", Command: "probe/run", Arguments: map[string]string{"who": "kalle"}}
	preview, sent := h.cmd.SubmitToolCall(context.Background(), confirm, action)
	if !sent || !contains(preview, "Reply yes") || !contains(preview, "Details: who: kalle") || !contains(preview, "Space") || len(h.probe.defaultCalls) != 0 {
		t.Fatalf("mutation ran before confirmation: sent=%v preview=%q calls=%d", sent, preview, len(h.probe.defaultCalls))
	}
	if contains(preview, string(root)) {
		t.Fatalf("confirmation exposed the target room ID: %q", preview)
	}
	// Another user's "yes" cannot confirm it.
	other := id.UserID("@admin:test")
	otherMsg := chatMsg(t, h, root, other, "yes")
	if h.cmd.HandleChatFollowUp(context.Background(), otherMsg) {
		t.Fatal("another sender consumed the confirmation")
	}
	yes := chatMsg(t, h, root, owner, "yes")
	if !h.cmd.HandleChatFollowUp(context.Background(), yes) {
		t.Fatal("confirmation was not consumed")
	}
	if len(h.probe.defaultCalls) != 1 || h.probe.defaultCalls[0].Arguments.String("who") != "kalle" {
		t.Fatalf("confirmed command did not execute: %+v", h.probe.defaultCalls)
	}
}

func TestToolCallTargetPromptInDMAndCancellation(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)
	dm := id.RoomID("!dm-owner:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })

	msg := chatMsg(t, h, dm, owner, "show")
	reply, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/show"})
	if !sent || !contains(reply, "Which Space or room") || len(h.probe.calls) != 0 {
		t.Fatalf("missing target prompt: sent=%v reply=%q calls=%d", sent, reply, len(h.probe.calls))
	}
	// Cancellation consumes the prompt without invoking the model.
	cancel := chatMsg(t, h, dm, owner, "cancel")
	if !h.cmd.HandleChatFollowUp(context.Background(), cancel) {
		t.Fatal("cancel was not consumed")
	}
	// A second proposal can be resolved with the room ID.
	_, _ = h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/show"})
	target := chatMsg(t, h, dm, owner, string(channel))
	if !h.cmd.HandleChatFollowUp(context.Background(), target) {
		t.Fatal("target reply was not consumed")
	}
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != channel {
		t.Fatalf("DM target action failed: %+v", h.probe.calls)
	}
	_ = root
}

func TestChatTargetFollowUpAcceptsTrailingPunctuationAndNames(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)
	dm := id.RoomID("!dm-owner:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })

	msg := chatMsg(t, h, dm, owner, "show")
	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/show"}); !sent {
		t.Fatal("target prompt was not sent")
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "1.")) {
		t.Fatal("punctuated number reply was not consumed")
	}
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != root {
		t.Fatalf("punctuated number target = %+v", h.probe.calls)
	}

	if _, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/show"}); !sent {
		t.Fatal("second target prompt was not sent")
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, dm, owner, "Channel")) {
		t.Fatal("name reply was not consumed")
	}
	if len(h.probe.calls) != 2 || h.probe.calls[1].Target.ID != channel {
		t.Fatalf("named target = %+v", h.probe.calls)
	}
}

func TestChatConfirmationRechecksRoleBeforeExecuting(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	room := id.RoomID("!confirm:test")
	founder := id.UserID("@founder:test")
	operator := id.UserID("@operator:test")
	testsupport.Room(t, h.fx.Bot, room, "Room", "room", event.JoinRuleInvite, founder,
		map[id.UserID]int{founder: 100, operator: 50})
	msg := chatMsg(t, h, room, operator, "change")
	reply, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/run"})
	if !sent || !contains(reply, "Reply yes") {
		t.Fatalf("preview = %q sent=%v", reply, sent)
	}
	// Demote the proposer before they confirm.
	testsupport.State(t, h.fx.Bot, room, event.StatePowerLevels, "", map[string]any{
		"users":         map[string]any{string(founder): 100, string(operator): 0},
		"users_default": 0, "events_default": 0, "state_default": 50, "ban": 50, "kick": 50, "invite": 50,
	})
	yes := chatMsg(t, h, room, operator, "yes")
	if !h.cmd.HandleChatFollowUp(context.Background(), yes) {
		t.Fatal("confirmation not consumed")
	}
	if len(h.probe.defaultCalls) != 0 {
		t.Fatal("demoted user executed the confirmed command")
	}
	if got := h.lastReply(t, room); !contains(got, "Permission denied") {
		t.Fatalf("reply = %q", got)
	}
}

func TestToolCallsNeverCarryModelTargetsAndUseLocationScope(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	_, channel, owner, _ := setupSpace(t, h)
	h.message(t, channel, owner, "!butler probe show")
	if len(h.probe.calls) != 1 || h.probe.calls[0].Target.ID != channel {
		t.Fatalf("default room target failed: %+v reply=%s", h.probe.calls, h.lastReply(t, channel))
	}
	// A channel belongs to its enclosing Space and current room; the chat
	// command in a Space still resolves to that Space without a model target.
	_, sent := h.cmd.SubmitToolCall(context.Background(), chatMsg(t, h, channel, owner, "show"), commands.ToolCall{Feature: "probe", Command: "probe/show"})
	if !sent || len(h.probe.calls) != 2 || h.probe.calls[1].Target.ID != channel {
		t.Fatalf("unique in-scope target failed: sent=%v calls=%+v", sent, h.probe.calls)
	}
}
func TestPerCommandAccessUsesMatrixRoleOfTargetScope(t *testing.T) {
	h := newHarness(t)
	root, channel, owner, _ := setupSpace(t, h)
	standalone := id.RoomID("!standalone:test")
	roomOwner := id.UserID("@roomowner:test")
	channelAdmin := id.UserID("@channeladmin:test")
	testsupport.Room(t, h.fx.Bot, standalone, "Standalone", "room", event.JoinRuleInvite, roomOwner, map[id.UserID]int{roomOwner: 100})
	h.message(t, standalone, roomOwner, "!butler probe owneronly")
	if got := h.lastReply(t, standalone); got != "owner ok" {
		t.Fatalf("standalone room owner denied: %q", got)
	}
	channel2 := id.RoomID("!channel2:test")
	testsupport.Room(t, h.fx.Bot, channel2, "Channel 2", "room", event.JoinRuleInvite, channelAdmin, map[id.UserID]int{channelAdmin: 100})
	testsupport.Child(t, h.fx.Bot, root, channel2, true)
	h.message(t, channel2, channelAdmin, "!butler probe owneronly")
	if got := h.lastReply(t, channel2); !contains(got, "Permission denied") {
		t.Fatalf("channel-local admin bypassed Space scope: %q", got)
	}
	h.message(t, channel, owner, "!butler probe owneronly --room "+string(standalone))
	// Space owner of the channel is not owner of an unrelated standalone room.
	if got := h.lastReply(t, channel); !contains(got, "outside this conversation") {
		t.Fatalf("unrelated Space owner reached a target outside the conversation scope: %q", got)
	}
}

func TestChannelPolicyNarrowsCommandsAndChat(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, channel, owner, _ := setupSpace(t, h)
	ctx := context.Background()
	if err := h.store.SetPolicy(ctx, frameworkstore.Policy{
		Feature: "probe", RoomID: channel, Allowed: true, Commands: []string{"probe/show"}, Chat: "deny", ChangedBy: owner,
	}); err != nil {
		t.Fatal(err)
	}
	h.message(t, channel, owner, "!butler probe show")
	if len(h.probe.calls) != 1 {
		t.Fatalf("allowed command failed: %s", h.lastReply(t, channel))
	}
	h.message(t, channel, owner, "!butler probe owneronly")
	if got := h.lastReply(t, channel); !contains(got, "not enabled") {
		t.Fatalf("channel policy did not restrict command: %q", got)
	}
	// Chat is denied in this channel even though the actor is an owner.
	h.messageContent(t, channel, owner, map[string]any{
		"msgtype": "m.text", "body": "@butler:test show status",
		"m.mentions": map[string]any{"user_ids": []any{string(h.fx.Bot.UserID())}},
	})
	if len(h.chat.offers) != 0 {
		t.Fatalf("chat policy deny still offered message: %+v", h.chat.offers)
	}
	if err := h.store.SetPolicy(ctx, frameworkstore.Policy{
		Feature: "probe", RoomID: channel, Allowed: true, Commands: []string{"probe/show"}, Chat: "allow", ChangedBy: owner,
	}); err != nil {
		t.Fatal(err)
	}
	h.messageContent(t, channel, owner, map[string]any{
		"msgtype": "m.text", "body": "@butler:test show status",
		"m.mentions": map[string]any{"user_ids": []any{string(h.fx.Bot.UserID())}},
	})
	if len(h.chat.offers) != 1 {
		t.Fatalf("chat policy allow did not offer message: %d", len(h.chat.offers))
	}
	view := h.cmd.ChatView(context.Background(), h.chat.offers[0])
	if len(view.Commands) != 1 || view.Commands[0].Command != "probe/show" {
		t.Fatalf("filtered chat view leaked commands: %+v", view.Commands)
	}
	_ = root
}

func TestRoomLocalAuthorityUsesTargetRoomPowerLevels(t *testing.T) {
	h := newHarness(t)
	root, channel, spaceOwner, _ := setupSpace(t, h)
	localOwner := id.UserID("@localowner:test")
	room := id.RoomID("!localroom:test")
	testsupport.Room(t, h.fx.Bot, room, "Local room", "room", event.JoinRuleInvite, localOwner, map[id.UserID]int{localOwner: 100})
	testsupport.Child(t, h.fx.Bot, root, room, true)
	h.message(t, room, localOwner, "!butler probe localowner")
	if got := h.lastReply(t, room); got != "local owner ok" {
		t.Fatalf("room-local owner denied: %q", got)
	}
	// A Space owner has no room-level power here and must not bypass the
	// room-local scope when the command explicitly chose that scope.
	h.message(t, room, spaceOwner, "!butler probe localowner")
	if got := h.lastReply(t, room); !contains(got, "Permission denied") {
		t.Fatalf("space owner bypassed room-local authority: %q", got)
	}
	// The same actor can still run a Space-governed command on the channel.
	h.message(t, channel, spaceOwner, "!butler probe show")
	if len(h.probe.calls) != 1 {
		t.Fatalf("space-governed command failed: %s", h.lastReply(t, channel))
	}
}

func TestDirectChatCommandsRequireOperatorOrOwner(t *testing.T) {
	h := newHarness(t)
	_, _, _, member := setupSpace(t, h)
	dm := id.RoomID("!dm-member:test")
	testsupport.Room(t, h.fx.Bot, dm, "DM", "room", event.JoinRuleInvite, member, map[id.UserID]int{member: 100})
	h.fx.Bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	h.message(t, dm, member, "!butler help")
	if got := h.lastReply(t, dm); !contains(got, "Permission denied") {
		t.Fatalf("non-owner DM command was not denied: %q", got)
	}
}

func TestChatViewOnlyListsCommandsTheActorCanRunInThisRoomType(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	root, channel, owner, member := setupSpace(t, h)

	spaceView := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: root, Actor: owner, IsDM: false})
	if _, ok := chatViewCommand(spaceView, "probe", "spaceshow"); !ok {
		t.Fatalf("Space owner lacks Space tool in Space chat: %+v", spaceView.Commands)
	}
	if _, ok := chatViewCommand(spaceView, "probe", "roomshow"); ok {
		t.Fatalf("room-only tool leaked into Space chat: %+v", spaceView.Commands)
	}
	// A regular member who cannot run any probe command gets an empty tool view.
	if view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: root, Actor: member, IsDM: false}); len(view.Commands) != 0 {
		t.Fatalf("unauthorized actor received tools: %+v", view.Commands)
	}
	if view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: member, IsDM: false}); len(view.Commands) != 0 {
		t.Fatalf("regular member received owner tools: %+v", view.Commands)
	}

	// In a room, both room-target and authorized enclosing-Space commands are
	// runnable and therefore listed; unrelated Space tools remain absent.
	roomView := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: channel, Actor: owner, IsDM: false})
	if _, ok := chatViewCommand(roomView, "probe", "roomshow"); !ok {
		t.Fatalf("room tool missing in room chat: %+v", roomView.Commands)
	}
	if _, ok := chatViewCommand(roomView, "probe", "spaceshow"); !ok {
		t.Fatalf("enclosing-Space tool missing in room chat: %+v", roomView.Commands)
	}
	// Direct chat lists targets across authorized room types.
	dm := id.RoomID("!dm-runnable:test")
	addDM(t, h, dm, owner)
	dmView := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: dm, Actor: owner, IsDM: true})
	if _, ok := chatViewCommand(dmView, "probe", "roomshow"); !ok {
		t.Fatalf("room tool missing in owner DM: %+v", dmView.Commands)
	}
	if _, ok := chatViewCommand(dmView, "probe", "spaceshow"); !ok {
		t.Fatalf("Space tool missing in owner DM: %+v", dmView.Commands)
	}
}

func TestSkipConfirmationExecutesAdditiveChangeWithPreflight(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	spaceID := id.RoomID("!space:test")
	addSpace(t, h, spaceID, "Space", owner)
	msg := chatMsg(t, h, spaceID, owner, "create it")
	reply, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{Feature: "probe", Command: "probe/directchange"})
	if !sent || reply != "direct ok" || len(h.probe.directCalls) != 1 || h.probe.directPreflights != 1 {
		t.Fatalf("direct change reply=%q sent=%v calls=%d preflights=%d", reply, sent, len(h.probe.directCalls), h.probe.directPreflights)
	}
	if h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, spaceID, owner, "yes")) {
		t.Fatal("direct change left pending confirmation state")
	}
}

func TestDynamicModelParametersConstrainAndRevalidateConfirmation(t *testing.T) {
	h := newHarness(t)
	h.enableChat()
	owner := id.UserID("@owner:test")
	room := id.RoomID("!dynamic:test")
	testsupport.Room(t, h.fx.Bot, room, "Dynamic", "room", event.JoinRuleInvite, owner, map[id.UserID]int{owner: 100})
	view := h.cmd.ChatView(context.Background(), commands.ChatMessage{RoomID: room, Actor: owner, IsDM: false})
	item, ok := chatViewCommand(view, "probe", "dynamicchange")
	if !ok || len(item.Parameters) != 1 || item.Parameters[0].Type != feature.ParameterEnum || !item.Parameters[0].Phrases {
		t.Fatalf("dynamic view parameters = %+v ok=%v", item.Parameters, ok)
	}
	msg := chatMsg(t, h, room, owner, "change it")
	bad, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{
		Feature: "probe", Command: "probe/dynamicchange", Arguments: map[string]string{"choice": "Invented Room"},
	})
	if !sent || !contains(bad, "Invalid arguments") || len(h.probe.dynamicCalls) != 0 {
		t.Fatalf("invented dynamic choice accepted: sent=%v reply=%q calls=%d", sent, bad, len(h.probe.dynamicCalls))
	}
	preview, sent := h.cmd.SubmitToolCall(context.Background(), msg, commands.ToolCall{
		Feature: "probe", Command: "probe/dynamicchange", Arguments: map[string]string{"choice": "Alpha Room"},
	})
	if !sent || !contains(preview, "Reply yes") || !contains(preview, "choice: Alpha Room") || len(h.probe.dynamicCalls) != 0 {
		t.Fatalf("dynamic confirmation preview=%q sent=%v calls=%d", preview, sent, len(h.probe.dynamicCalls))
	}
	if !h.cmd.HandleChatFollowUp(context.Background(), chatMsg(t, h, room, owner, "yes")) {
		t.Fatal("dynamic confirmation was not consumed")
	}
	if len(h.probe.dynamicCalls) != 1 || h.probe.dynamicCalls[0].Arguments.String("choice") != "Alpha Room" {
		t.Fatalf("dynamic confirmed args = %+v", h.probe.dynamicCalls)
	}
}

func TestChatTurnReplacesOnlyTheFirstResponseAndRemovesUnansweredTurn(t *testing.T) {
	h := newHarness(t)
	roomID := id.RoomID("!chat:example.org")
	evt := &event.Event{ID: "$question:example.org", RoomID: roomID, Sender: id.UserID("@alice:example.org")}
	evt.Type.Class = event.MessageEventType

	turn, err := h.cmd.NewChatTurn(context.Background(), roomID, evt.ID, "waiting")
	if err != nil {
		t.Fatalf("begin turn: %v", err)
	}
	ctx := turn.Bind(context.Background())
	if _, ok := h.cmd.SendChatText(ctx, evt, "first"); !ok {
		t.Fatal("first response was not accepted")
	}
	if _, ok := h.cmd.SendChatText(ctx, evt, "second"); !ok {
		t.Fatal("second response was not accepted")
	}
	turn.Close()

	records, err := h.fx.App.FindAllRecords(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("outbox rows = %d, want waiting message plus second response", len(records))
	}
	bodies := map[string]bool{}
	for _, rec := range records {
		var content struct{ Body string }
		data, _ := json.Marshal(rec.Get(pb.FieldContent))
		_ = json.Unmarshal(data, &content)
		bodies[content.Body] = true
	}
	if !bodies["first"] || !bodies["second"] {
		t.Fatalf("responses = %#v", bodies)
	}
	if bodies["waiting"] {
		t.Fatal("waiting placeholder survived the first response")
	}

	turn, err = h.cmd.NewChatTurn(context.Background(), roomID, "$another:example.org", "waiting again")
	if err != nil {
		t.Fatalf("begin second turn: %v", err)
	}
	ctx = turn.Bind(context.Background())
	if _, ok := h.cmd.SendChatText(ctx, evt, ""); ok {
		t.Fatal("empty response must not count")
	}
	turn.Close()
	records, err = h.fx.App.FindAllRecords(pb.CollectionOutbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("unanswered turn left an outbox row: %d", len(records))
	}
}
