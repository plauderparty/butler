// SPDX-License-Identifier: GPL-3.0-or-later

package schedule

import (
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	for _, expr := range []string{"* * * * *", "*/5 * * * *", "0 9 * * 1-5", "@daily"} {
		if err := Validate(expr); err != nil {
			t.Errorf("Validate(%q) = %v", expr, err)
		}
	}
	for _, expr := range []string{"", "not a cron", "61 * * * *"} {
		if err := Validate(expr); err == nil {
			t.Errorf("Validate(%q) should fail", expr)
		}
	}
}

func TestNext(t *testing.T) {
	from := time.Date(2026, 11, 28, 10, 3, 0, 0, time.UTC)
	next, err := Next("*/5 * * * *", from)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	want := time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("Next = %s, want %s", next, want)
	}
}

func TestNextIsStrictlyAfter(t *testing.T) {
	from := time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC)
	next, err := Next("*/5 * * * *", from)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if !next.After(from) {
		t.Fatalf("Next must be after %s, got %s", from, next)
	}
}

func TestNextInvalid(t *testing.T) {
	if _, err := Next("nonsense", time.Now()); err == nil {
		t.Fatal("expected error")
	}
}
