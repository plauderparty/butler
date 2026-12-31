// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"testing"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func TestOrderBetween(t *testing.T) {
	tests := []struct{ lower, upper string }{
		{"", ""}, {"", "b"}, {"a", ""}, {"a", "b"}, {"a0", "a1"},
		{"000001", "000002"}, {"a", "a2"}, {"a1", "a1z"},
	}
	for _, tc := range tests {
		got, err := orderBetween(tc.lower, tc.upper)
		if err != nil {
			t.Fatalf("between(%q, %q): %v", tc.lower, tc.upper, err)
		}
		if got == "" || (tc.lower != "" && got <= tc.lower) || (tc.upper != "" && got >= tc.upper) {
			t.Fatalf("between(%q, %q) = %q is outside the bounds", tc.lower, tc.upper, got)
		}
	}
	if _, err := orderBetween("a", "a0"); err == nil {
		t.Fatal("adjacent lexicographic values must fail rather than silently reorder")
	}
}

func TestOrderForFirstManagedChannelIgnoresUnrelatedRooms(t *testing.T) {
	children := []framework.Child{
		{RoomID: "!unrelated", Order: "a"},
		{RoomID: "!voice2", Order: "c"},
	}
	order, err := orderForPosition(children, map[id.RoomID]bool{"!voice2": true}, "!voice1", "first", "")
	if err != nil {
		t.Fatal(err)
	}
	if order <= "a" || order >= "c" {
		t.Fatalf("order = %q, want between the unrelated room and first managed room", order)
	}
}
