// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"testing"
	"time"

	"github.com/plauderparty/butler/internal/perms"
)

func TestLimiterCooldown(t *testing.T) {
	l := NewLimiter()
	spec := perms.ToolSpec{CooldownSeconds: 60}

	ok, _ := l.Allow("ping", "@a:x", "!r:x", spec)
	if !ok {
		t.Fatal("first call should pass")
	}
	ok, wait := l.Allow("ping", "@a:x", "!r:x", spec)
	if ok {
		t.Fatal("second call should be blocked by cooldown")
	}
	if wait <= 0 || wait > time.Minute {
		t.Fatalf("unexpected wait %s", wait)
	}

	// Another user is unaffected.
	ok, _ = l.Allow("ping", "@b:x", "!r:x", spec)
	if !ok {
		t.Fatal("cooldown must be per user")
	}
}

func TestLimiterRatePerMinute(t *testing.T) {
	l := NewLimiter()
	spec := perms.ToolSpec{RateLimit: []byte(`{"per_user_per_minute":2,"per_room_per_minute":3}`)}

	for i := 0; i < 2; i++ {
		ok, _ := l.Allow("note", "@a:x", "!r:x", spec)
		if !ok {
			t.Fatalf("call %d should pass", i)
		}
	}
	if ok, _ := l.Allow("note", "@a:x", "!r:x", spec); ok {
		t.Fatal("third user call should be blocked")
	}

	// The room bucket still has one slot for another user.
	if ok, _ := l.Allow("note", "@b:x", "!r:x", spec); !ok {
		t.Fatal("room bucket should still allow one call")
	}
	if ok, _ := l.Allow("note", "@c:x", "!r:x", spec); ok {
		t.Fatal("room bucket should now be exhausted")
	}
}

func TestSplitPrefix(t *testing.T) {
	prefix, rest, ok := splitPrefix("!echo hello", []string{"!", "/"})
	if !ok || prefix != "!" || rest != "echo hello" {
		t.Fatalf("got %q %q %v", prefix, rest, ok)
	}
	if _, _, ok := splitPrefix("hello", []string{"!"}); ok {
		t.Fatal("message without prefix must not match")
	}
}
