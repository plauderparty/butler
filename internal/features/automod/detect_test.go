// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"errors"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func policyForTest(t *testing.T, preset string) Policy {
	t.Helper()
	policy, ok := PolicyForPreset(preset)
	if !ok {
		t.Fatalf("missing preset %s", preset)
	}
	return policy
}

func textMessage(key, room, body string, at time.Time) recentMessage {
	normalized, shingles := normalizeBody(body)
	emoji, other := emojiStats(body)
	return recentMessage{
		Key: key, EventIDs: []id.EventID{id.EventID(key)}, Room: id.RoomID(room), At: at,
		Norm: normalized, Shingles: shingles, Emoji: emoji, Other: other,
	}
}

func uploadMessage(key, room string, at time.Time, size int64) recentMessage {
	return recentMessage{Key: key, EventIDs: []id.EventID{id.EventID(key)}, Room: id.RoomID(room), At: at, MediaCount: 1, MediaSize: size}
}

func TestStoredSettingUsesPresetAsSingleThresholdSource(t *testing.T) {
	policy, err := decodePolicy([]byte(`{"preset":"strict","duplicate_messages":999}`))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := PolicyForPreset(string(PresetStrict))
	if policy.DuplicateMessages != want.DuplicateMessages || policy.Preset != PresetStrict {
		t.Fatalf("stored thresholds overrode preset: %+v", policy)
	}
	if _, err := decodePolicy([]byte(`{"preset":"unknown"}`)); err == nil {
		t.Fatal("unknown stored preset was accepted")
	}
}

func TestPolicyPresetsAreCompleteAndOrdered(t *testing.T) {
	balanced := policyForTest(t, "balanced")
	strict := policyForTest(t, "strict")
	lenient := policyForTest(t, "lenient")
	if !(strict.DuplicateMessages < balanced.DuplicateMessages && balanced.DuplicateMessages < lenient.DuplicateMessages) {
		t.Fatal("duplicate thresholds are not ordered")
	}
	if !(strict.UploadBytes < balanced.UploadBytes && balanced.UploadBytes < lenient.UploadBytes) {
		t.Fatal("upload byte thresholds are not ordered")
	}
	for _, policy := range []Policy{balanced, strict, lenient} {
		if policy.maxWindow() <= 0 || policy.EmojiHeavyCount <= 0 || policy.UploadBytesCount <= 0 {
			t.Fatalf("incomplete policy: %+v", policy)
		}
	}
	if _, ok := PolicyForPreset("unknown"); ok {
		t.Fatal("unknown preset accepted")
	}
}

func TestNormalizeBodyFoldsFormattingWhitespaceCaseAndMentions(t *testing.T) {
	a, _ := normalizeBody("  BUY   now @alice:test  ")
	b, _ := normalizeBody("buy\nnow @bob:other")
	if a != b {
		t.Fatalf("normalized variants differ: %q vs %q", a, b)
	}
	if a != "buy now @user" {
		t.Fatalf("normalized body = %q", a)
	}
	zeroWidth, _ := normalizeBody("buy\u200bnow @alice:test")
	a2, _ := normalizeBody("BUY NOW @alice:test")
	if zeroWidth != a2 {
		t.Fatalf("zero-width character was not removed: %q vs %q", zeroWidth, a2)
	}
}

func TestDuplicateHeuristicRequiresSameRoomBurstOrDistinctRooms(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(1000, 0)
	body := "buy cheap watches today"

	msgs := []recentMessage{}
	for i := 0; i < 3; i++ {
		msgs = append(msgs, textMessage("$"+strings.Repeat("a", i+1), "!a:test", body, now.Add(-time.Duration(i+1)*time.Second)))
	}
	current := textMessage("$current", "!a:test", body, now)
	msgs = append(msgs, current)
	if got := detectViolation(msgs, current, policy, now); len(got.Groups) != 1 || got.Groups[0].Kind != violationDuplicate {
		t.Fatalf("same-room duplicates did not trigger: %+v", got)
	}

	// Two in each of two rooms is neither a same-room burst nor three rooms.
	msgs = []recentMessage{
		textMessage("$1", "!a:test", body, now.Add(-3*time.Second)),
		textMessage("$2", "!a:test", body, now.Add(-2*time.Second)),
		textMessage("$3", "!b:test", body, now.Add(-1*time.Second)),
	}
	current = textMessage("$4", "!b:test", body, now)
	msgs = append(msgs, current)
	if got := detectViolation(msgs, current, policy, now); !got.empty() {
		t.Fatalf("two rooms with two each unexpectedly triggered: %+v", got)
	}

	msgs = []recentMessage{
		textMessage("$1", "!a:test", body, now.Add(-2*time.Second)),
		textMessage("$2", "!b:test", body, now.Add(-time.Second)),
	}
	current = textMessage("$3", "!c:test", body, now)
	msgs = append(msgs, current)
	if got := detectViolation(msgs, current, policy, now); len(got.Groups) != 1 {
		t.Fatalf("three-room duplicate did not trigger: %+v", got)
	}
}

func TestDuplicateHeuristicIgnoresShortMessagesOldMessagesAndNearText(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(2000, 0)
	short := []recentMessage{
		textMessage("$1", "!a:test", "lol", now.Add(-2*time.Second)),
		textMessage("$2", "!a:test", "lol", now.Add(-time.Second)),
	}
	current := textMessage("$3", "!a:test", "lol", now)
	short = append(short, current)
	if got := detectViolation(short, current, policy, now); !got.empty() {
		t.Fatal("short repeated text triggered duplicate detection")
	}

	old := []recentMessage{
		textMessage("$1", "!a:test", "buy cheap watches today", now.Add(-2*time.Minute)),
		textMessage("$2", "!a:test", "buy cheap watches today", now.Add(-time.Minute)),
	}
	current = textMessage("$3", "!a:test", "buy cheap watches today", now)
	old = append(old, current)
	if got := detectViolation(old, current, policy, now); !got.empty() {
		t.Fatal("outside-window duplicates triggered detection")
	}

	different := []recentMessage{
		textMessage("$1", "!a:test", "completely different message about cats", now.Add(-time.Second)),
	}
	current = textMessage("$2", "!a:test", "buy cheap watches today", now)
	different = append(different, current)
	if !similarMessages(current, different[0], policy.NearDuplicateSimilarity) {
		// Sanity check that the fixture really is dissimilar.
		if got := detectViolation(different, current, policy, now); !got.empty() {
			t.Fatal("dissimilar messages triggered detection")
		}
	} else {
		t.Fatal("dissimilar fixture unexpectedly considered similar")
	}
}

func TestDuplicateGroupCanBeFilteredByLiveRoomEligibility(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(3000, 0)
	body := "identical promotional message"
	msgs := []recentMessage{
		textMessage("$1", "!a:test", body, now.Add(-4*time.Second)),
		textMessage("$2", "!a:test", body, now.Add(-3*time.Second)),
		textMessage("$3", "!a:test", body, now.Add(-2*time.Second)),
		textMessage("$4", "!b:test", body, now.Add(-time.Second)),
		textMessage("$5", "!a:test", body, now),
	}
	current := msgs[len(msgs)-1]
	got := detectViolation(msgs, current, policy, now)
	if got.empty() {
		t.Fatal("fixture did not trigger")
	}
	filtered := filterViolation(got, func(room id.RoomID) bool { return room == "!b:test" }, policy)
	if !filtered.empty() {
		t.Fatalf("filtered group still triggered: %+v", filtered)
	}
}

func TestEmojiStatsCountsRenderedSequences(t *testing.T) {
	tests := []struct {
		value string
		emoji int
	}{
		{"🔥🔥🔥", 3},
		{"👨‍👩‍👧‍👦", 1},
		{"🇩🇪🇺🇸", 2},
		{"👍🏽", 1},
		{"1️⃣#️⃣", 2},
		{"hello 🔥", 1},
	}
	for _, test := range tests {
		got, _ := emojiStats(test.value)
		if got != test.emoji {
			t.Fatalf("emojiStats(%q) = %d, want %d", test.value, got, test.emoji)
		}
	}
	emoji, other := emojiStats("🔥🔥 hello")
	if emoji != 2 || other != 5 {
		t.Fatalf("emojiStats mixed = %d/%d, want 2/5", emoji, other)
	}
}

func TestEmojiBurstAndExtremeMessage(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(4000, 0)
	heavy := "🔥🔥🔥🔥🔥"
	msgs := []recentMessage{
		textMessage("$1", "!a:test", heavy, now.Add(-2*time.Second)),
		textMessage("$2", "!a:test", heavy, now.Add(-time.Second)),
	}
	current := textMessage("$3", "!a:test", heavy, now)
	msgs = append(msgs, current)
	got := detectViolation(msgs, current, policy, now)
	if len(got.Groups) != 1 || got.Groups[0].Kind != violationEmoji {
		t.Fatalf("emoji burst did not trigger: %+v", got)
	}

	extreme := strings.Repeat("🔥", policy.EmojiExtremeCount)
	current = textMessage("$extreme", "!a:test", extreme, now)
	if got := detectViolation([]recentMessage{current}, current, policy, now); len(got.Groups) != 1 {
		t.Fatalf("extreme single message did not trigger: %+v", got)
	}

	// Two ordinary emoji-heavy messages are below the balanced burst threshold.
	msgs = []recentMessage{
		textMessage("$1", "!a:test", heavy, now.Add(-time.Second)),
	}
	current = textMessage("$2", "!a:test", heavy, now)
	msgs = append(msgs, current)
	if got := detectViolation(msgs, current, policy, now); !got.empty() {
		t.Fatalf("two emoji messages unexpectedly triggered: %+v", got)
	}
}

func TestUploadHeuristicsUseCountRoomsAndCombinedVolume(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(5000, 0)

	// Count trigger.
	msgs := []recentMessage{}
	for i := 0; i < policy.UploadCount-1; i++ {
		msgs = append(msgs, uploadMessage("$u"+string(rune('a'+i)), "!a:test", now.Add(-time.Duration(i+1)*time.Second), 100))
	}
	current := uploadMessage("$current", "!a:test", now, 100)
	msgs = append(msgs, current)
	if got := detectViolation(msgs, current, policy, now); len(got.Groups) != 1 || got.Groups[0].Kind != violationUpload {
		t.Fatalf("upload count did not trigger: %+v", got)
	}

	// Three large uploads trigger by combined volume even below the count.
	large := []recentMessage{
		uploadMessage("$1", "!a:test", now.Add(-2*time.Second), policy.UploadBytes*4/10),
		uploadMessage("$2", "!a:test", now.Add(-time.Second), policy.UploadBytes*4/10),
	}
	current = uploadMessage("$3", "!a:test", now, policy.UploadBytes*3/10)
	large = append(large, current)
	if got := detectViolation(large, current, policy, now); got.empty() {
		t.Fatal("combined volume across three uploads did not trigger")
	}
	// Two large uploads plus a third just under the volume threshold stay below it.
	below := []recentMessage{
		uploadMessage("$b1", "!a:test", now.Add(-2*time.Second), policy.UploadBytes*4/10),
		uploadMessage("$b2", "!a:test", now.Add(-time.Second), policy.UploadBytes*4/10),
	}
	current = uploadMessage("$b3", "!a:test", now, policy.UploadBytes/10)
	below = append(below, current)
	if got := detectViolation(below, current, policy, now); !got.empty() {
		t.Fatalf("sub-threshold upload volume triggered: %+v", got)
	}
	current = uploadMessage("$4", "!b:test", now, 1)
	large = append(large, current)
	if got := detectViolation(large, current, policy, now); len(got.Groups) != 1 {
		t.Fatalf("combined volume did not trigger: %+v", got)
	}

	// Three rooms with one upload each trigger the room fan-out rule.
	spread := []recentMessage{
		uploadMessage("$1", "!a:test", now.Add(-2*time.Second), 1),
		uploadMessage("$2", "!b:test", now.Add(-time.Second), 1),
	}
	current = uploadMessage("$3", "!c:test", now, 1)
	spread = append(spread, current)
	if got := detectViolation(spread, current, policy, now); len(got.Groups) != 1 {
		t.Fatalf("upload room fan-out did not trigger: %+v", got)
	}
}

func TestEditedMessageReclassifiesWithoutCountingTwice(t *testing.T) {
	policy := policyForTest(t, "balanced")
	now := time.Unix(6000, 0)
	f := New()
	user := &userState{}
	original := textMessage("$orig", "!a:test", "a harmless first draft message", now)
	f.updateEdited(user, original, now, policy)
	edited := textMessage("$edit", "!a:test", "buy cheap watches now", now.Add(time.Second))
	edited.Key = "$orig"
	edited.EventIDs = []id.EventID{"$edit"}
	f.updateEdited(user, edited, now.Add(time.Second), policy)
	if len(user.recent) != 1 {
		t.Fatalf("edit added a second occurrence: %d", len(user.recent))
	}
	if user.recent[0].Norm != "buy cheap watches now" {
		t.Fatalf("edit did not replace content: %q", user.recent[0].Norm)
	}
	if !user.recent[0].At.Equal(now) {
		t.Fatal("edit changed the original receipt time")
	}
	if len(user.recent[0].EventIDs) < 2 {
		t.Fatalf("edit lost original or replacement event IDs: %+v", user.recent[0].EventIDs)
	}
}

func TestPruneSilentlyExpiresWarningsButKeepsPendingBan(t *testing.T) {
	now := time.Unix(7000, 0)
	f := New()
	f.now = func() time.Time { return now }
	state := &communityState{policy: policyForTest(t, "balanced"), users: map[id.UserID]*userState{}}
	expired := &userState{warning: &warningState{Token: "a", DeliveredAt: now.Add(-11 * time.Minute), ExpiresAt: now.Add(-time.Minute)}, lastSeen: now}
	pendingBan := &userState{warning: &warningState{Token: "b", DeliveredAt: now.Add(-11 * time.Minute), ExpiresAt: now.Add(-time.Minute)}, banPending: true, lastSeen: now}
	state.users["@expired:test"] = expired
	state.users["@pending:test"] = pendingBan
	f.states[communityKey{Kind: "space", ID: "!s:test"}] = state
	f.prune()
	if expired.warning != nil {
		t.Fatal("expired warning was not silently removed")
	}
	if pendingBan.warning == nil {
		t.Fatal("warning backing a queued ban was dropped")
	}
}

func TestWarningLifecycleOnlyEscalatesAfterDeliveryAndExpiresSilently(t *testing.T) {
	now := time.Unix(8000, 0)
	f := New()
	f.now = func() time.Time { return now }
	community := communityKey{Kind: "space", ID: "!s:test"}
	userID := id.UserID("@alice:test")
	user := &userState{exemptUntil: map[id.RoomID]time.Time{}}
	f.states[community] = &communityState{policy: policyForTest(t, "balanced"), users: map[id.UserID]*userState{userID: user}}
	v := violation{Groups: []violationGroup{{Kind: violationDuplicate, Messages: []recentMessage{textMessage("$1", "!a:test", "duplicate spam message", now)}}}}

	f.scheduleLocked(community, userID, "!a:test", user, v, now)
	if user.warning == nil || !user.warning.Pending || user.banPending {
		t.Fatalf("first violation did not create one pending warning: %+v", user)
	}
	firstToken := user.warning.Token
	f.scheduleLocked(community, userID, "!a:test", user, v, now.Add(time.Second))
	if user.warning.Token != firstToken || user.banPending {
		t.Fatal("pending warning escalated before delivery or created a second warning")
	}
	f.onWarningDelivered(community, userID, firstToken, framework.NotifyResult{})
	if user.warning.Pending || !user.warning.DeliveredAt.Equal(now) || !user.warning.ExpiresAt.Equal(now.Add(warningTTL)) {
		t.Fatalf("delivery did not start the 10-minute window correctly: %+v", user.warning)
	}
	f.scheduleLocked(community, userID, "!a:test", user, v, now.Add(time.Second))
	if !user.banPending {
		t.Fatal("violation after delivered warning did not queue a ban")
	}

	// A violation queued during the window survives warning expiry until the
	// ban task is processed; an expired warning with no queued ban disappears.
	expiredUser := &userState{
		warning:  &warningState{Token: "x", DeliveredAt: now.Add(-11 * time.Minute), ExpiresAt: now.Add(-time.Minute)},
		lastSeen: now,
	}
	f.states[community].users[id.UserID("@other:test")] = expiredUser
	f.prune()
	if expiredUser.warning != nil {
		t.Fatal("expired warning did not disappear silently")
	}
	if user.warning == nil {
		t.Fatal("warning backing a queued ban was discarded")
	}

	failed := &userState{warning: &warningState{Token: "failed", Pending: true}, exemptUntil: map[id.RoomID]time.Time{}}
	f.states[community].users[id.UserID("@failed:test")] = failed
	f.onWarningDelivered(community, id.UserID("@failed:test"), "failed", framework.NotifyResult{Err: errors.New("permanent failure"), Permanent: true})
	if failed.warning != nil {
		t.Fatal("permanently failed warning stayed pending")
	}
}
