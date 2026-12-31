// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type automodFixture struct {
	feature *Feature
	bot     *testsupport.Fixture
	hs      *testsupport.FakeHomeserver
	clock   time.Time
}

func newAutomodFixture(t *testing.T) *automodFixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	fx.Bot.SetReadyForTest(true)
	sp := spaces.New(fx.Bot, zerolog.Nop())
	fj := forcedjoin.New(fx.Bot)
	bus := events.New(zerolog.Nop(), 16)
	registry := framework.NewRegistry()
	feature := New()
	if err := registry.Add(feature); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterAll(fx.Bot, sp, fj, bus, store.New(fx.App)); err != nil {
		t.Fatal(err)
	}
	fixture := &automodFixture{feature: feature, bot: fx, hs: hs, clock: time.Now().UTC().Truncate(time.Second)}
	feature.now = func() time.Time { return fixture.clock }
	return fixture
}

func fakeRoomEvents(t *testing.T, room id.RoomID, space bool, parent id.RoomID, children []id.RoomID, users map[id.UserID]int) []testsupport.FakeStateEvent {
	t.Helper()
	create := map[string]any{"room_version": "10"}
	if space {
		create["type"] = event.RoomTypeSpace
	}
	events := []testsupport.FakeStateEvent{
		{Type: event.StateCreate.Type, Sender: "@owner:test", Content: create},
		{Type: event.StatePowerLevels.Type, Sender: "@owner:test", Content: map[string]any{
			"users": func() map[string]any {
				out := make(map[string]any, len(users))
				for user, level := range users {
					out[string(user)] = level
				}
				return out
			}(),
			"users_default": 0, "events_default": 0, "state_default": 50,
			"ban": 50, "kick": 50, "invite": 50, "redact": 50,
		}},
		{Type: event.StateMember.Type, StateKey: string(fxButlerUser), Sender: fxButlerUser, Content: map[string]any{"membership": "join"}},
	}
	for user := range users {
		events = append(events, testsupport.FakeStateEvent{
			Type: event.StateMember.Type, StateKey: string(user), Sender: user, Content: map[string]any{"membership": "join"},
		})
	}
	if parent != "" {
		events = append(events, testsupport.FakeStateEvent{
			Type: event.StateSpaceParent.Type, StateKey: string(parent), Sender: "@owner:test", Content: map[string]any{"via": []string{"test"}},
		})
	}
	for _, child := range children {
		events = append(events, testsupport.FakeStateEvent{
			Type: event.StateSpaceChild.Type, StateKey: string(child), Sender: "@owner:test", Content: map[string]any{"via": []string{"test"}},
		})
	}
	return events
}

const fxButlerUser = id.UserID("@butler:test")

func (f *automodFixture) seedCommunity(t *testing.T, root, child id.RoomID, users map[id.UserID]int) {
	t.Helper()
	testsupport.Room(t, f.bot.Bot, root, "Community", "space", event.JoinRulePublic, "@owner:test", users)
	testsupport.Room(t, f.bot.Bot, child, "General", "", event.JoinRulePublic, "@owner:test", users)
	testsupport.Child(t, f.bot.Bot, root, child, true)
	f.hs.SetRoomState(root, fakeRoomEvents(t, root, true, "", []id.RoomID{child}, users)...)
	f.hs.SetRoomState(child, fakeRoomEvents(t, child, false, root, nil, users)...)
	for user := range users {
		f.hs.SetMemberState(root, user, event.MembershipJoin)
		f.hs.SetMemberState(child, user, event.MembershipJoin)
	}
}

func (f *automodFixture) enable(t *testing.T, root id.RoomID) {
	t.Helper()
	policy, _ := PolicyForPreset(string(PresetBalanced))
	if err := f.feature.host.SetEnabled(framework.KindSpace, root, true, policyConfig{Preset: policy.Preset}, "@owner:test"); err != nil {
		t.Fatal(err)
	}
	if err := f.feature.refreshPolicies(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (f *automodFixture) message(room id.RoomID, user id.UserID, eventID id.EventID, body string) {
	f.feature.observe(context.Background(), framework.ObservedMessage{
		EventID: eventID, RoomID: room, Sender: user, ReceivedAt: f.clock, Body: body,
	})
}

func TestWarnThenBanPurgeAndTimedLift(t *testing.T) {
	f := newAutomodFixture(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!room:test")
	alice := id.UserID("@alice:test")
	users := map[id.UserID]int{fxButlerUser: 100, "@owner:test": 100, alice: 0}
	f.seedCommunity(t, root, child, users)
	f.enable(t, root)
	ctx := context.Background()

	// First violation: duplicates are queued for removal and a warning is
	// pending. Until that warning is actually delivered, it cannot cause a ban.
	body := "buy cheap watches at example dot com"
	for _, suffix := range []string{"1", "2", "3", "4"} {
		f.clock = f.clock.Add(time.Second)
		f.message(child, alice, id.EventID("$dup-"+suffix), body)
	}
	f.feature.mu.Lock()
	state := f.feature.states[communityKey{Kind: framework.KindSpace, ID: root}]
	user := state.users[alice]
	if user == nil || user.warning == nil || !user.warning.Pending {
		f.feature.mu.Unlock()
		t.Fatal("first violation did not create one pending warning")
	}
	user.warning.Pending = false
	user.warning.DeliveredAt = f.clock
	user.warning.ExpiresAt = f.clock.Add(warningTTL)
	f.feature.mu.Unlock()

	// A further violation after delivery triggers the durable ban.
	f.clock = f.clock.Add(time.Second)
	f.message(child, alice, "$dup-5", body)

	oldEnough := f.clock.Add(-8 * time.Hour)
	tooOld := f.clock.Add(-25 * time.Hour)
	f.hs.SetMessages(child,
		testsupport.FakeTimelineEvent{ID: "$history-old:test", RoomID: child, Sender: alice, Type: event.EventMessage.Type, Timestamp: tooOld, Content: map[string]any{"msgtype": "m.text", "body": "too old"}},
		testsupport.FakeTimelineEvent{ID: "$history-keep:test", RoomID: child, Sender: alice, Type: event.EventMessage.Type, Timestamp: oldEnough, Content: map[string]any{"msgtype": "m.text", "body": "old message"}},
		testsupport.FakeTimelineEvent{ID: "$history-bob:test", RoomID: child, Sender: "@bob:test", Type: event.EventMessage.Type, Timestamp: oldEnough, Content: map[string]any{"msgtype": "m.text", "body": "not alice"}},
	)

	f.feature.cycle(ctx)
	// One room is processed per history page per worker tick.
	f.clock = f.clock.Add(time.Second)
	f.feature.cycle(ctx)

	if got := f.hs.Bans(child); len(got) != 1 || got[0].UserID != alice || !strings.Contains(got[0].Reason, "[butler-") {
		t.Fatalf("child bans = %+v", got)
	}
	if got := f.hs.Bans(root); len(got) != 1 || got[0].UserID != alice {
		t.Fatalf("root bans = %+v", got)
	}
	redacted := map[id.EventID]bool{}
	for _, call := range f.hs.Redactions(child) {
		redacted[call.EventID] = true
	}
	for _, idValue := range []id.EventID{"$dup-1", "$dup-2", "$dup-3", "$dup-4", "$dup-5", "$history-keep:test"} {
		if !redacted[idValue] {
			docs, _ := f.feature.obligations().List(ctx)
			jobs, _ := f.feature.host.Jobs(queuePurge).List(ctx)
			t.Fatalf("event %s was not redacted; got %+v; obligations=%+v; purgeJobs=%+v", idValue, redacted, docs, jobs)
		}
	}
	if redacted["$history-old:test"] || redacted["$history-bob:test"] {
		t.Fatalf("purge redacted outside its sender/time window: %+v", redacted)
	}

	// An active obligation is visible and the warning has been consumed.
	docs, err := f.feature.obligations().List(ctx)
	if err != nil || len(docs) != 1 {
		t.Fatalf("active obligations = %d, err=%v", len(docs), err)
	}
	var obligation banObligation
	if err := json.Unmarshal(docs[0].Value, &obligation); err != nil {
		t.Fatal(err)
	}
	if !obligation.BanSettled || !obligation.PurgeSettled || obligation.LiftSettled {
		t.Fatalf("obligation flags after enforcement = %+v", obligation)
	}

	// Advance to expiry and make the durable lift job due. Time-based job
	// scheduling uses wall-clock enqueue time, so the test moves the job's due
	// time alongside its fake clock.
	f.clock = f.clock.Add(banDuration + time.Minute)
	liftJobs, err := f.feature.host.Jobs(queueLift).List(ctx)
	if err != nil || len(liftJobs) != 1 {
		t.Fatalf("lift jobs = %d, err=%v", len(liftJobs), err)
	}
	liftJob := liftJobs[0]
	liftJob.NextAttemptAt = f.clock
	if err := f.feature.host.Jobs(queueLift).Save(ctx, liftJob); err != nil {
		t.Fatal(err)
	}
	f.feature.cycle(ctx)
	if got := f.hs.Unbans(child); len(got) != 1 || got[0] != alice {
		t.Fatalf("child unbans = %+v", got)
	}
	if got := f.hs.Unbans(root); len(got) != 1 || got[0] != alice {
		t.Fatalf("root unbans = %+v", got)
	}
	docs, _ = f.feature.obligations().List(ctx)
	if len(docs) != 0 {
		t.Fatalf("settled obligation rows remain: %d", len(docs))
	}
}

func TestAdministratorsAndOwnersAreExemptBeforeLiveActions(t *testing.T) {
	f := newAutomodFixture(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!room:test")
	boss := id.UserID("@boss:test")
	// Seed the disposable cache as an ordinary member first. The homeserver's
	// current state promotes the user to Admin only afterward, so enforcement
	// must discover the exemption through its live check rather than relying on
	// the early cached filter.
	users := map[id.UserID]int{fxButlerUser: 100, "@owner:test": 100, boss: 0}
	f.seedCommunity(t, root, child, users)
	liveUsers := map[id.UserID]int{fxButlerUser: 100, "@owner:test": 100, boss: 50}
	f.hs.SetRoomState(root, fakeRoomEvents(t, root, true, "", []id.RoomID{child}, liveUsers)...)
	f.hs.SetRoomState(child, fakeRoomEvents(t, child, false, root, nil, liveUsers)...)
	f.enable(t, root)
	for i := 0; i < 6; i++ {
		f.clock = f.clock.Add(time.Second)
		f.message(child, boss, id.EventID("$boss-"+string(rune('a'+i))), "administrator announcement in every room")
	}
	f.feature.cycle(context.Background())
	if got := f.hs.Redactions(child); len(got) != 0 {
		t.Fatalf("administrator messages were redacted: %+v", got)
	}
	if got := f.hs.Bans(child); len(got) != 0 {
		t.Fatalf("administrator was banned: %+v", got)
	}
	docs, _ := f.feature.obligations().List(context.Background())
	if len(docs) != 0 {
		t.Fatalf("administrator generated moderation obligations: %d", len(docs))
	}
}

func TestTimedLiftLeavesHumanReplacementBanAlone(t *testing.T) {
	f := newAutomodFixture(t)
	root := id.RoomID("!space:test")
	child := id.RoomID("!room:test")
	alice := id.UserID("@alice:test")
	users := map[id.UserID]int{fxButlerUser: 100, "@owner:test": 100, alice: 0}
	f.seedCommunity(t, root, child, users)
	f.enable(t, root)
	ctx := context.Background()
	// Create an obligation that has already banned Alice in the child room.
	now := f.clock
	_, err := f.feature.createObligation(ctx, communityKey{Kind: framework.KindSpace, ID: root}, alice, []id.RoomID{child}, now, "test")
	if err != nil {
		t.Fatal(err)
	}
	// First let Butler's ban and purge jobs settle.
	f.feature.cycle(ctx)
	f.clock = f.clock.Add(time.Second)
	f.feature.cycle(ctx)
	if got := f.hs.Bans(child); len(got) != 1 {
		t.Fatalf("initial bans = %+v", got)
	}
	// A human moderator replaces the ban with a different reason.
	f.hs.SetBanReason(child, alice, "Human moderator decision")
	f.clock = f.clock.Add(banDuration + time.Minute)
	liftJobs, _ := f.feature.host.Jobs(queueLift).List(ctx)
	for _, job := range liftJobs {
		job.NextAttemptAt = f.clock
		_ = f.feature.host.Jobs(queueLift).Save(ctx, job)
	}
	f.feature.cycle(ctx)
	if got := f.hs.Unbans(child); len(got) != 0 {
		t.Fatalf("human replacement ban was lifted: %+v", got)
	}
}
