// SPDX-License-Identifier: GPL-3.0-or-later

package engagement

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func testFeature(t *testing.T) (*Feature, *testsupport.Fixture) {
	t.Helper()
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	bus := events.New(log, 16)
	f := New()
	reg := framework.NewRegistry()
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, spaces.New(fx.Bot, log), forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	return f, fx
}

func timelineEvent(t *testing.T, n int, sender id.UserID, typ string, content map[string]any, at time.Time) framework.TimelineEvent {
	t.Helper()
	raw, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	return framework.TimelineEvent{
		ID: id.EventID("$e" + string(rune('a'+n))), Sender: sender, Type: typ,
		Timestamp: at, Content: raw,
	}
}

func TestExtractScoresCountsHumanActivityAndReactionsNet(t *testing.T) {
	f, _ := testFeature(t)
	alice, bob := id.UserID("@alice:test"), id.UserID("@bob:test")
	now := time.Now().UTC()
	events := []framework.TimelineEvent{
		timelineEvent(t, 0, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "hello wonderful world"}, now),
		timelineEvent(t, 1, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "!top10"}, now),
		timelineEvent(t, 2, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "fixed", "m.relates_to": map[string]any{"rel_type": "m.replace"}}, now),
		timelineEvent(t, 3, alice, "m.room.message", map[string]any{"msgtype": "m.image", "body": "cat.png"}, now),
		timelineEvent(t, 4, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "yes", "m.relates_to": map[string]any{"m.in_reply_to": map[string]any{"event_id": "$ea"}}}, now),
		timelineEvent(t, 5, bob, "m.reaction", map[string]any{"m.relates_to": map[string]any{"rel_type": "m.annotation", "event_id": "$ea", "key": "👍"}}, now),
		timelineEvent(t, 6, bob, "m.reaction", map[string]any{"m.relates_to": map[string]any{"rel_type": "m.annotation", "event_id": "$ea", "key": "🎉"}}, now),
		timelineEvent(t, 7, bob, "m.room.redaction", map[string]any{"redacts": "$ef"}, now),
		timelineEvent(t, 8, alice, "m.reaction", map[string]any{"m.relates_to": map[string]any{"rel_type": "m.annotation", "event_id": "$ea", "key": "❤"}}, now),
	}
	scores := f.extractScores(events, time.Time{})
	if got := scores.value(alice, MetricMessages); got != 3 {
		t.Fatalf("alice messages = %d, want 3", got)
	}
	if got := scores.value(alice, MetricWords); got != 4 { // hello wonderful world + yes
		t.Fatalf("alice words = %d, want 4", got)
	}
	if got := scores.value(alice, MetricMedia); got != 1 {
		t.Fatalf("alice media = %d, want 1", got)
	}
	if got := scores.value(alice, MetricReplies); got != 1 {
		t.Fatalf("alice replies = %d, want 1", got)
	}
	if got := scores.value(bob, MetricReactionsGiven); got != 1 {
		t.Fatalf("bob reactions given = %d, want 1 (one reaction redacted)", got)
	}
	if got := scores.value(alice, MetricReactionsReceived); got != 1 {
		t.Fatalf("alice reactions received = %d, want 1 (self reaction excluded)", got)
	}
}

func TestExtractScoresHonoursStartWindow(t *testing.T) {
	f, _ := testFeature(t)
	alice := id.UserID("@alice:test")
	now := time.Now().UTC()
	events := []framework.TimelineEvent{
		timelineEvent(t, 0, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "before"}, now.Add(-time.Hour)),
		timelineEvent(t, 1, alice, "m.room.message", map[string]any{"msgtype": "m.text", "body": "after"}, now),
	}
	scores := f.extractScores(events, now.Add(-time.Minute))
	if got := scores.value(alice, MetricMessages); got != 1 {
		t.Fatalf("messages after enable = %d, want 1", got)
	}
}

func TestMetricDefinitionsAreUniqueAndUsable(t *testing.T) {
	seen := map[string]bool{}
	for _, def := range Metrics {
		if def.ID == "" || def.Label == "" || seen[def.ID] {
			t.Fatalf("invalid or duplicate metric definition %+v", def)
		}
		seen[def.ID] = true
		for i := 1; i < len(def.Milestones); i++ {
			if def.Milestones[i] <= def.Milestones[i-1] {
				t.Fatalf("%s milestones are not strictly increasing", def.ID)
			}
		}
	}
}

func TestCrossedMilestoneAnnouncesOnlyNewlyReachedThreshold(t *testing.T) {
	def, _ := metricDef(MetricMessages)
	for _, tc := range []struct {
		before, after, want int64
	}{
		{49, 50, 50},
		{50, 51, 0},
		{0, 300, 250},
		{250, 499, 0},
		{499, 500, 500},
	} {
		if got := crossedMilestone(def, tc.before, tc.after); got != tc.want {
			t.Fatalf("crossed(%d,%d) = %d, want %d", tc.before, tc.after, got, tc.want)
		}
	}
}
