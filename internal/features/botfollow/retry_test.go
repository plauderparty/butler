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
