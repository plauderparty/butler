// SPDX-License-Identifier: GPL-3.0-or-later

package plaintext

import "testing"

func TestNormalizeAndTruncate(t *testing.T) {
	if got := Collapse("  hello\n\t\x00world  "); got != "hello world" {
		t.Fatalf("Collapse = %q", got)
	}
	if got := Truncate("héllo", 3); got != "hél" {
		t.Fatalf("Truncate = %q", got)
	}
	if got := Normalize(" a\n b ", 2); got != "a" {
		t.Fatalf("Normalize = %q", got)
	}
	if got := Normalize("a\u202eb\u200bc", 10); got != "abc" {
		t.Fatalf("Normalize format controls = %q", got)
	}
	if got := Normalize("abc", 0); got != "" {
		t.Fatalf("Normalize zero limit = %q", got)
	}
}
