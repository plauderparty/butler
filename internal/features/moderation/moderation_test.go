// SPDX-License-Identifier: GPL-3.0-or-later

package moderation

import (
	"testing"
	"time"
)

func TestParsePeriod(t *testing.T) {
	tests := map[string]time.Duration{
		"1h": time.Hour, "1d": 24 * time.Hour, "1w": 7 * 24 * time.Hour,
		"30d": 30 * 24 * time.Hour, "1mo": 30 * 24 * time.Hour,
		"15min": 15 * time.Minute, "2h": 2 * time.Hour, "all": -1,
	}
	for input, want := range tests {
		got, err := parsePeriod(input)
		if err != nil || got != want {
			t.Fatalf("parsePeriod(%q) = %v, %v; want %v", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0h", "1m", "5", "-1h", "99999d", "banana"} {
		if got, err := parsePeriod(input); err == nil {
			t.Fatalf("parsePeriod(%q) = %v; want error", input, got)
		}
	}
}

func TestMarkerReason(t *testing.T) {
	reason := markerReason("spam", "abc")
	if !hasButlerMarker(reason) || !hasButlerMarker(markerReason("", "x")) {
		t.Fatalf("marker not recognized: %q", reason)
	}
	if hasButlerMarker("ordinary ban reason") {
		t.Fatal("ordinary reason recognized as a Butler marker")
	}
}

func TestCleanupEventType(t *testing.T) {
	for _, typ := range []string{"m.room.message", "m.room.encrypted", "m.sticker", "m.poll.start", "m.poll.response"} {
		if !cleanupEventType(typ) {
			t.Fatalf("cleanupEventType(%q) = false", typ)
		}
	}
	for _, typ := range []string{"m.room.member", "m.room.power_levels", "m.room.redaction", "m.reaction"} {
		if cleanupEventType(typ) {
			t.Fatalf("cleanupEventType(%q) = true", typ)
		}
	}
}
