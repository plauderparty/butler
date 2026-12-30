// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func levels(kick, ban, redact, target int) *event.PowerLevelsEventContent {
	return &event.PowerLevelsEventContent{
		Users:        map[id.UserID]int{"@mod:test": 50, "@user:test": target, "@admin:test": 100},
		UsersDefault: 0, KickPtr: &kick, BanPtr: &ban, RedactPtr: &redact,
	}
}

func TestLevelAllowsRequiresThresholdAndStrictRank(t *testing.T) {
	pl := levels(50, 50, 50, 50)
	if levelAllows(pl, "@mod:test", "@user:test", ModerationBan) {
		t.Fatal("equal-level moderator must not be allowed to ban")
	}
	if !levelAllows(pl, "@admin:test", "@mod:test", ModerationBan) {
		t.Fatal("higher-level administrator should be allowed to ban")
	}
	if levelAllows(pl, "@mod:test", "@user:test", ModerationBan) {
		t.Fatal("ban threshold met only by equality with target")
	}
	pl.Users["@user:test"] = 0
	if !levelAllows(pl, "@mod:test", "@user:test", ModerationBan) {
		t.Fatal("moderator with threshold and rank should be allowed")
	}
	pl.BanPtr = intPtr(75)
	if levelAllows(pl, "@mod:test", "@user:test", ModerationBan) {
		t.Fatal("custom higher ban threshold must be honored")
	}
	if !levelAllows(pl, "@admin:test", "@mod:test", ModerationBan) {
		t.Fatal("administrator above custom threshold should be allowed")
	}
}

func intPtr(v int) *int { return &v }
