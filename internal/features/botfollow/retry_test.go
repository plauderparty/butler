// SPDX-License-Identifier: GPL-3.0-or-later

package botfollow

import (
	"testing"
	"time"

	"maunium.net/go/mautrix/id"
)

func TestRetryTrackerBacksOffAndResets(t *testing.T) {
	now := time.Unix(1000, 0)
	tracker := newRetryTracker()
	tracker.now = func() time.Time { return now }
	key := retryKey{spaceID: id.RoomID("!space:test"), roomID: id.RoomID("!room:test")}

	if !tracker.Ready(key) {
		t.Fatal("new key must be ready")
	}
	tracker.Defer(key)
	if tracker.Ready(key) {
		t.Fatal("deferred key must not be ready immediately")
	}
	now = now.Add(tracker.base)
	if !tracker.Ready(key) {
		t.Fatal("key must become ready after base delay")
	}
	tracker.Defer(key)
	now = now.Add(tracker.base)
	if tracker.Ready(key) {
		t.Fatal("second failure must use a longer delay")
	}
	now = now.Add(tracker.base)
	if !tracker.Ready(key) {
		t.Fatal("key must become ready after doubled delay")
	}
	tracker.Clear(key)
	if !tracker.Ready(key) {
		t.Fatal("cleared key must be ready")
	}
}

func TestRetryTrackerBlocksUnresolvableChildUntilViaChanges(t *testing.T) {
	now := time.Unix(1000, 0)
	tracker := newRetryTracker()
	tracker.now = func() time.Time { return now }
	key := retryKey{spaceID: id.RoomID("!space:test"), roomID: id.RoomID("!missing:test")}
	parent := id.RoomID("!parent:test")
	tracker.Block(key, parent, []string{"test"})

	blockedParent, via, blocked := tracker.Unresolvable(key)
	if !blocked || blockedParent != parent || len(via) != 1 || via[0] != "test" {
		t.Fatalf("blocked state = %v, %s, %#v", blocked, blockedParent, via)
	}
	if tracker.Ready(key) {
		t.Fatal("blocked key must not be ready immediately")
	}
	if unresolved := tracker.UnresolvedForSpace(key.spaceID); len(unresolved) != 1 ||
		unresolved[0].RoomID != key.roomID || unresolved[0].ParentID != parent {
		t.Fatalf("unresolved list = %+v", unresolved)
	}
	now = now.Add(defaultUnresolvableDelay + time.Second)
	if !tracker.Ready(key) {
		t.Fatal("blocked key must recover after long interval")
	}
	if !tracker.ClearBlocked(key) {
		t.Fatal("ClearBlocked did not report blocked entry")
	}
	if _, _, blocked := tracker.Unresolvable(key); blocked {
		t.Fatal("blocked state survived ClearBlocked")
	}
}

func TestReasonTrackerOnlyReportsChanges(t *testing.T) {
	tracker := newReasonTracker()
	key := retryKey{spaceID: id.RoomID("!space:test"), roomID: id.RoomID("!room:test")}
	if !tracker.Changed(key, "first") {
		t.Fatal("first reason must be reported")
	}
	if tracker.Changed(key, "first") {
		t.Fatal("unchanged reason must not be reported twice")
	}
	if !tracker.Changed(key, "second") {
		t.Fatal("changed reason must be reported")
	}
	tracker.Clear(key)
	if !tracker.Changed(key, "second") {
		t.Fatal("reason after clear must be reported")
	}
}
