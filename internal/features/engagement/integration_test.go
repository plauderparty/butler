// SPDX-License-Identifier: GPL-3.0-or-later

package engagement

import (
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestTopAndStatsUseHistoryWithoutPersistingScores(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	fx.Bot.SetReadyForTest(true)
	alice, bob := id.UserID("@alice:test"), id.UserID("@bob:test")
	room := id.RoomID("!chat:test")
	testsupport.Room(t, fx.Bot, room, "Chat", "", event.JoinRulePublic, alice, map[id.UserID]int{alice: 100, bob: 0})

	f := New()
	registry := framework.NewRegistry()
	if err := registry.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterAll(fx.Bot, spaces.New(fx.Bot, zerolog.Nop()), forcedjoin.New(fx.Bot), events.New(zerolog.Nop(), 16), framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	enableCtx := &framework.CommandContext{
		Actor: alice, Target: framework.Target{Kind: framework.KindRoom, ID: room},
	}
	if _, err := f.cmdEnable(t.Context(), enableCtx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Second)
	hs.SetMessages(room,
		testsupport.FakeTimelineEvent{ID: "$a1", RoomID: room, Sender: alice, Type: event.EventMessage.Type, Timestamp: at, Content: map[string]any{"msgtype": "m.text", "body": "one two three"}},
		testsupport.FakeTimelineEvent{ID: "$b1", RoomID: room, Sender: bob, Type: event.EventMessage.Type, Timestamp: at, Content: map[string]any{"msgtype": "m.text", "body": "hello"}},
		testsupport.FakeTimelineEvent{ID: "$b2", RoomID: room, Sender: bob, Type: event.EventMessage.Type, Timestamp: at, Content: map[string]any{"msgtype": "m.text", "body": "again"}},
	)
	scope := scoreScope{kind: framework.KindRoom, id: room}
	scores, complete := f.scanScope(t.Context(), scope)
	if !complete || scores.value(alice, MetricMessages) != 1 || scores.value(bob, MetricMessages) != 2 {
		t.Fatalf("scan complete=%v alice=%v bob=%v", complete, scores[alice], scores[bob])
	}

	top, err := f.cmdTop(t.Context(), &framework.CommandContext{
		Actor: alice, SourceRoom: room, Arguments: framework.Arguments{}, Target: framework.Target{Kind: framework.KindRoom, ID: room},
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(top.Text, "1. bob — 2") || !strings.Contains(top.Text, "2. alice — 1") {
		t.Fatalf("top output = %q", top.Text)
	}
	stats, err := f.cmdStats(t.Context(), &framework.CommandContext{
		Actor: alice, SourceRoom: room, Target: framework.Target{Kind: framework.KindRoom, ID: room},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stats.Text, "Messages: 1") || !strings.Contains(stats.Text, "Words: 3") {
		t.Fatalf("stats output = %q", stats.Text)
	}
}
