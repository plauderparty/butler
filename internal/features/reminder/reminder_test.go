// SPDX-License-Identifier: GPL-3.0-or-later

package reminder

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
	commandpkg "github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type fixture struct {
	f     *Feature
	reg   *framework.Registry
	sp    *spaces.Service
	fx    *testsupport.Fixture
	bot   *matrix.Bot
	botID id.UserID
	alice id.UserID
	bob   id.UserID
	owner id.UserID
	room1 id.RoomID
	room2 id.RoomID
	other id.RoomID
	space id.RoomID
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	reg := framework.NewRegistry()
	f := New()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	ff := &fixture{
		f: f, reg: reg, sp: sp, fx: fx, bot: fx.Bot, botID: fx.Bot.UserID(),
		alice: "@alice:test", bob: "@bob:test", owner: "@owner:test",
		room1: "!one:test", room2: "!two:test", other: "!other:test", space: "!space:test",
		now: time.Date(2026, 12, 30, 12, 0, 30, 0, time.UTC),
	}
	f.now = func() time.Time { return ff.now }
	f.pick = func(int) int { return 0 }
	users := map[id.UserID]int{ff.owner: 100, ff.botID: 100, ff.alice: 0, ff.bob: 0}
	testsupport.Room(t, fx.Bot, ff.space, "Home", "space", event.JoinRuleInvite, ff.owner, users)
	testsupport.Room(t, fx.Bot, ff.room1, "One", "room", event.JoinRuleInvite, ff.owner, users)
	testsupport.Room(t, fx.Bot, ff.room2, "Two", "room", event.JoinRuleInvite, ff.owner, users)
	testsupport.Room(t, fx.Bot, ff.other, "Other", "room", event.JoinRuleInvite, ff.owner, users)
	testsupport.Child(t, fx.Bot, ff.space, ff.room1, true)
	testsupport.Child(t, fx.Bot, ff.space, ff.room2, true)
	if err := f.host.SetEnabled(framework.KindSpace, ff.space, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	if err := f.host.SetEnabled(framework.KindRoom, ff.other, true, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	return ff
}

func command(actor id.UserID, source id.RoomID, target framework.Target, args map[string]string) *framework.CommandContext {
	return &framework.CommandContext{
		Feature: Key, Actor: actor, SourceRoom: source, Target: target,
		Arguments: framework.Arguments(args),
	}
}

func TestRoundUpMinuteAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 30, 0, time.UTC)
	due, err := roundUpMinute(now, 10*time.Minute)
	if err != nil || !due.Equal(time.Date(2026, 12, 30, 12, 11, 0, 0, time.UTC)) {
		t.Fatalf("due = %s, %v", due, err)
	}
	exact, err := roundUpMinute(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), time.Minute)
	if err != nil || !exact.Equal(time.Date(2026, 12, 30, 12, 1, 0, 0, time.UTC)) {
		t.Fatalf("exact due = %s, %v", exact, err)
	}
	if _, err := roundUpMinute(now, 30*time.Second); err == nil {
		t.Fatal("sub-minute duration accepted")
	}
	if _, err := roundUpMinute(now, 24*time.Hour); err == nil {
		t.Fatal("24h request that exceeds 24h after rounding accepted")
	}
	if due, err := roundUpMinute(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), 24*time.Hour); err != nil || due.Sub(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)) != 24*time.Hour {
		t.Fatalf("exact 24h = %s, %v", due, err)
	}
}

func TestSetOneAtATimeCooldownAndCancel(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	target := framework.Target{Kind: framework.KindRoom, ID: ff.room1}
	args := map[string]string{"duration": "10m", "content": "take the pizza out"}

	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, args)); err != nil {
		t.Fatal(err)
	}
	items, err := ff.f.scheduled().List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("reminders = %+v, %v", items, err)
	}
	got := items[0]
	if got.Key != string(ff.alice) || got.RoomID != ff.room1 || got.Recipient != ff.alice ||
		!got.DueAt.Equal(time.Date(2026, 12, 30, 12, 11, 0, 0, time.UTC)) ||
		got.Text != "take the pizza out" || got.Lead != funnyLines[0] {
		t.Fatalf("stored reminder = %+v", got)
	}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "5m"})); err == nil ||
		!strings.Contains(err.Error(), "already have an active reminder") {
		t.Fatalf("second active reminder error = %v", err)
	}
	status, err := ff.f.cmdStatus(ctx, command(ff.alice, ff.room1, target, nil))
	if err != nil || !strings.Contains(status.Text, "12:11 UTC") || !strings.Contains(status.Text, "take the pizza out") {
		t.Fatalf("status = %q, %v", status.Text, err)
	}
	if _, err := ff.f.cmdCancel(ctx, command(ff.alice, ff.room1, target, nil)); err != nil {
		t.Fatal(err)
	}
	status, err = ff.f.cmdStatus(ctx, command(ff.alice, ff.room1, target, nil))
	if err != nil || !strings.Contains(status.Text, "no active reminder") || !strings.Contains(status.Text, "5m") {
		t.Fatalf("status during cooldown = %q, %v", status.Text, err)
	}
	ff.now = ff.now.Add(4*time.Minute + 59*time.Second)
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "5m"})); err == nil ||
		!strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("cooldown bypassed: %v", err)
	}
	ff.now = ff.now.Add(time.Second)
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "5m"})); err != nil {
		t.Fatalf("set after cooldown: %v", err)
	}
}

func TestAdminScopeListRemoveAndClear(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	room1 := framework.Target{Kind: framework.KindRoom, ID: ff.room1}
	space := framework.Target{Kind: framework.KindSpace, ID: ff.space}

	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, room1, map[string]string{"duration": "10m", "content": "alice"})); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.f.cmdSet(ctx, command(ff.bob, ff.room2, framework.Target{Kind: framework.KindRoom, ID: ff.room2}, map[string]string{"duration": "20m"})); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.f.cmdSet(ctx, command(ff.owner, ff.other, framework.Target{Kind: framework.KindRoom, ID: ff.other}, map[string]string{"duration": "30m"})); err != nil {
		t.Fatal(err)
	}
	carol := id.UserID("@carol:test")
	if _, err := ff.f.cmdSet(ctx, command(carol, ff.space, space, map[string]string{"duration": "15m"})); err != nil {
		t.Fatal(err)
	}

	roomList, err := ff.f.cmdList(ctx, command(ff.owner, ff.room1, room1, nil))
	if err != nil || !strings.Contains(roomList.Text, "@alice") || strings.Contains(roomList.Text, "@bob") || strings.Contains(roomList.Text, "@carol") {
		t.Fatalf("room list = %q, %v", roomList.Text, err)
	}
	spaceList, err := ff.f.cmdList(ctx, command(ff.owner, ff.room1, space, nil))
	if err != nil || !strings.Contains(spaceList.Text, "@alice") || !strings.Contains(spaceList.Text, "@bob") ||
		!strings.Contains(spaceList.Text, "@carol") || strings.Contains(spaceList.Text, "@owner") {
		t.Fatalf("space list = %q, %v", spaceList.Text, err)
	}
	if strings.Contains(spaceList.Text, "matrix.to") || strings.Contains(spaceList.Text, "m.mentions") {
		t.Fatalf("listing created a mention: %q", spaceList.Text)
	}

	removeArgs := map[string]string{"users": "alice"}
	if err := ff.f.preflightRemove(ctx, command(ff.owner, ff.room1, space, removeArgs)); err != nil {
		t.Fatal(err)
	}
	removed, err := ff.f.cmdRemove(ctx, command(ff.owner, ff.room1, space, removeArgs))
	if err != nil || !strings.Contains(removed.Text, "Removed 1") {
		t.Fatalf("remove = %q, %v", removed.Text, err)
	}
	if again, err := ff.f.cmdRemove(ctx, command(ff.owner, ff.room1, space, removeArgs)); err != nil || !strings.Contains(again.Text, "None of those reminders") {
		t.Fatalf("second remove = %q, %v", again.Text, err)
	}
	// Administrative removal does not reset the creator's cooldown.
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, room1, map[string]string{"duration": "5m"})); err == nil ||
		!strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("admin removal reset cooldown: %v", err)
	}
	cleared, err := ff.f.cmdClear(ctx, command(ff.owner, ff.room1, space, nil))
	if err != nil || !strings.Contains(cleared.Text, "Removed 2") {
		t.Fatalf("clear = %q, %v", cleared.Text, err)
	}
	items, err := ff.f.scheduled().List(ctx)
	if err != nil || len(items) != 1 || items[0].Key != string(ff.owner) {
		t.Fatalf("remaining reminders = %+v, %v", items, err)
	}
}

func TestUnverifiedSpaceLinkIsNotInScope(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	room := framework.Target{Kind: framework.KindRoom, ID: ff.other}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.other, room, map[string]string{"duration": "10m"})); err != nil {
		t.Fatal(err)
	}
	// A one-sided child link is not a verified Space relationship.
	testsupport.Child(t, ff.bot, ff.space, ff.other, false)
	items, _, err := ff.f.scopeReminders(ctx, framework.Target{Kind: framework.KindSpace, ID: ff.space})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unverified room was included in the Space scope: %+v", items)
	}
}

func TestCommandSurfaces(t *testing.T) {
	ff := newFixture(t)
	for _, name := range []string{"set", "status", "cancel"} {
		spec, _, ok := ff.reg.Command("reminder/" + name)
		if !ok || spec.DirectOnly || !spec.ContextOnly {
			t.Fatalf("member command %s = %+v, ok=%v", name, spec, ok)
		}
	}
	status, _, _ := ff.reg.Command("reminder/status")
	if !status.HiddenFromChat || status.Model != nil {
		t.Fatalf("status must be typed-only: %+v", status)
	}
	for _, name := range []string{"set", "cancel"} {
		spec, _, _ := ff.reg.Command("reminder/" + name)
		if spec.HiddenFromChat || spec.Model == nil {
			t.Fatalf("assistant action %s was hidden: %+v", name, spec)
		}
	}
	for _, name := range []string{"list", "remove", "clear"} {
		spec, _, ok := ff.reg.Command("reminder/" + name)
		if !ok || !spec.DirectOnly || spec.ContextOnly || spec.Access == nil || spec.Access.Role != framework.Admin {
			t.Fatalf("admin command %s = %+v, ok=%v", name, spec, ok)
		}
	}
}

func TestDueReminderMovesAtomicallyIntoOutbox(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	if err := ff.reg.RunScheduled(ctx, ff.now); err != nil {
		t.Fatalf("cron with no reminders returned an error: %v", err)
	}
	target := framework.Target{Kind: framework.KindRoom, ID: ff.room1}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target,
		map[string]string{"duration": "10m", "content": "take the pizza out"})); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 12, 30, 12, 10, 59, 0, time.UTC)
	if err := ff.reg.RunScheduled(ctx, before); err != nil {
		t.Fatal(err)
	}
	if rows, err := ff.fx.App.FindAllRecords(pb.CollectionOutbox); err != nil || len(rows) != 0 {
		t.Fatalf("early dispatch rows=%d err=%v", len(rows), err)
	}
	due := time.Date(2026, 12, 30, 12, 11, 0, 0, time.UTC)
	if err := ff.reg.RunScheduled(ctx, due); err != nil {
		t.Fatal(err)
	}
	if items, err := ff.f.scheduled().List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("pending reminders after dispatch = %+v, %v", items, err)
	}
	rows, err := ff.fx.App.FindAllRecords(pb.CollectionOutbox)
	if err != nil || len(rows) != 1 {
		t.Fatalf("outbox rows=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.GetString(pb.FieldDeliveryFeature) != Key || row.GetString(pb.FieldDeliveryRecipient) != string(ff.alice) ||
		row.GetString(pb.FieldRoomID) != string(ff.room1) {
		t.Fatalf("outbox delivery metadata = %+v", row)
	}
	var content event.MessageEventContent
	recordutil.DecodeJSON(row, pb.FieldContent, &content)
	if !strings.HasPrefix(content.Body, "@alice ") || !strings.Contains(content.Body, "\n\ntake the pizza out") ||
		content.Mentions == nil || len(content.Mentions.UserIDs) != 1 || content.Mentions.UserIDs[0] != ff.alice {
		t.Fatalf("notification content = %q, mentions=%+v", content.Body, content.Mentions)
	}
	if err := ff.reg.RunScheduled(ctx, due.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rows, err := ff.fx.App.FindAllRecords(pb.CollectionOutbox); err != nil || len(rows) != 1 {
		t.Fatalf("second dispatch duplicated notification: rows=%d err=%v", len(rows), err)
	}
}

func TestCommandsUseCurrentRoomAndAdministrationStaysInDirectChat(t *testing.T) {
	ff := newFixture(t)
	router := commandpkg.New(ff.bot, ff.sp, ff.reg, zerolog.Nop())
	send := func(room id.RoomID, sender id.UserID, body string) {
		evt := &event.Event{
			ID: id.EventID("$reminder-" + time.Now().Format("150405.000000000")), RoomID: room, Sender: sender,
			Type: event.EventMessage, Timestamp: time.Now().UnixMilli(),
			Content: event.Content{Raw: map[string]any{"msgtype": "m.text", "body": body}},
		}
		evt.Type.Class = event.MessageEventType
		router.HandleMatrixEvent(context.Background(), evt)
	}
	lastReply := func(room id.RoomID) string {
		records, err := ff.fx.App.FindRecordsByFilter(pb.CollectionOutbox, "room_id = {:r}", "created", 50, 0,
			map[string]any{"r": string(room)})
		if err != nil || len(records) == 0 {
			t.Fatalf("no reply in %s: %v", room, err)
		}
		var content event.MessageEventContent
		recordutil.DecodeJSON(records[len(records)-1], pb.FieldContent, &content)
		return content.Body
	}

	send(ff.room1, ff.alice, "!butler reminder set 10m take the pizza out")
	if reply := lastReply(ff.room1); !strings.Contains(reply, "Reminder set") {
		t.Fatalf("set reply = %q", reply)
	}
	items, err := ff.f.scheduled().List(context.Background())
	if err != nil || len(items) != 1 || items[0].RoomID != ff.room1 || items[0].Text != "take the pizza out" {
		t.Fatalf("reminder after command = %+v, %v", items, err)
	}
	send(ff.room1, ff.owner, "!butler reminder list")
	if reply := lastReply(ff.room1); !strings.Contains(reply, "direct chat") || strings.Contains(reply, "@alice") {
		t.Fatalf("group admin list reply = %q", reply)
	}

	dm := id.RoomID("!admin-dm:test")
	testsupport.Room(t, ff.bot, dm, "DM", "room", event.JoinRuleInvite, ff.owner, map[id.UserID]int{ff.owner: 100})
	ff.bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	send(dm, ff.owner, "!butler reminder list")
	if reply := lastReply(dm); !strings.Contains(reply, "should I use") {
		t.Fatalf("direct admin target prompt = %q", reply)
	}
	send(dm, ff.owner, "2")
	if reply := lastReply(dm); !strings.Contains(reply, "@alice") || !strings.Contains(reply, "take the pizza out") {
		t.Fatalf("direct admin list reply = %q", reply)
	}
}

func TestDirectMessageRemindersHaveNoAdministratorView(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	dm := id.RoomID("!private-dm:test")
	alice := id.UserID("@alice:test")
	testsupport.Room(t, ff.bot, dm, "DM", "room", event.JoinRuleInvite, alice, map[id.UserID]int{alice: 100})
	ff.bot.UpdateRoomMeta(dm, func(info *matrix.RoomInfo) { info.IsDirect = true; info.Type = "dm" })
	target := framework.Target{Kind: framework.KindRoom, ID: dm}
	if _, err := ff.f.cmdSet(ctx, command(alice, dm, target, map[string]string{"duration": "10m", "content": "private"})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ff.f.scopeReminders(ctx, target); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("DM scope error = %v", err)
	}
	if ff.f.scopeApplicable(ctx, &framework.CommandContext{Target: target}) {
		t.Fatal("DM was offered as an administrative reminder target")
	}
}

func TestAssistantNeverSeesStatus(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	router := commandpkg.New(ff.bot, ff.sp, ff.reg, zerolog.Nop())
	names := func() map[string]bool {
		view := router.ChatView(ctx, commandpkg.ChatMessage{RoomID: ff.room1, Actor: ff.alice, IsDM: false})
		out := make(map[string]bool, len(view.Commands))
		for _, item := range view.Commands {
			out[item.Command] = true
		}
		return out
	}
	if got := names(); !got["reminder/set"] || got["reminder/status"] || got["reminder/cancel"] {
		t.Fatalf("assistant actions without a reminder = %+v", got)
	}
	target := framework.Target{Kind: framework.KindRoom, ID: ff.room1}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "10m"})); err != nil {
		t.Fatal(err)
	}
	if got := names(); got["reminder/set"] || got["reminder/status"] || !got["reminder/cancel"] {
		t.Fatalf("assistant actions with an active reminder = %+v", got)
	}
	if _, err := ff.f.cmdCancel(ctx, command(ff.alice, ff.room1, target, nil)); err != nil {
		t.Fatal(err)
	}
	if got := names(); got["reminder/set"] || got["reminder/status"] || got["reminder/cancel"] {
		t.Fatalf("assistant actions during cooldown = %+v", got)
	}
}

func TestRemindersRequireExplicitEnablePerTarget(t *testing.T) {
	ff := newFixture(t)
	ctx := context.Background()
	if err := ff.f.host.SetEnabled(framework.KindSpace, ff.space, false, nil, ff.owner); err != nil {
		t.Fatal(err)
	}
	target := framework.Target{Kind: framework.KindRoom, ID: ff.room1}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "10m"})); err == nil ||
		!strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("disabled room accepted reminder: %v", err)
	}
	router := commandpkg.New(ff.bot, ff.sp, ff.reg, zerolog.Nop())
	view := router.ChatView(ctx, commandpkg.ChatMessage{RoomID: ff.room1, Actor: ff.alice, IsDM: false})
	for _, item := range view.Commands {
		if item.Feature == Key {
			t.Fatalf("disabled reminder feature was offered to chat: %+v", item)
		}
	}
	// A newly joined standalone room is disabled until its owner enables it.
	standalone := id.RoomID("!new-standalone:test")
	testsupport.Room(t, ff.bot, standalone, "New", "room", event.JoinRuleInvite, ff.owner,
		map[id.UserID]int{ff.owner: 100, ff.alice: 0})
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, standalone, framework.Target{Kind: framework.KindRoom, ID: standalone}, map[string]string{"duration": "10m"})); err == nil ||
		!strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("new standalone room accepted reminder: %v", err)
	}
	if _, err := ff.f.cmdEnable(ctx, command(ff.owner, ff.room1, framework.Target{Kind: framework.KindSpace, ID: ff.space}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.f.cmdSet(ctx, command(ff.alice, ff.room1, target, map[string]string{"duration": "10m"})); err != nil {
		t.Fatalf("enabled Space rejected reminder: %v", err)
	}
	if _, err := ff.f.cmdDisable(ctx, command(ff.owner, ff.room1, framework.Target{Kind: framework.KindSpace, ID: ff.space}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.f.cmdStatus(ctx, command(ff.alice, ff.room1, target, nil)); err == nil ||
		!strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("disabled Space allowed status: %v", err)
	}
}
