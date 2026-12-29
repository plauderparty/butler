// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"strings"
	"testing"
)

func TestModelToolNamesAreValidBoundedAndDistinct(t *testing.T) {
	first := modelToolName("voice-rooms", "destination-add")
	if first != "butler_voice-rooms_destination-add" {
		t.Fatalf("unexpected readable name: %q", first)
	}
	longFeature := strings.Repeat("feature", 12)
	longCommand := strings.Repeat("command", 12)
	a := modelToolName(longFeature, longCommand+"a")
	b := modelToolName(longFeature, longCommand+"b")
	for _, name := range []string{a, b} {
		if len(name) > 64 {
			t.Fatalf("tool name too long: %d %q", len(name), name)
		}
		for _, r := range name {
			if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '_' && r != '-' {
				t.Fatalf("invalid tool name %q", name)
			}
		}
	}
	if a == b {
		t.Fatalf("long tool names collided: %q", a)
	}
}
