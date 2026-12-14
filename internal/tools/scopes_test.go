// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"encoding/json"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/perms"
)

func TestApplyToolScope(t *testing.T) {
	rec := core.NewRecord(core.NewBaseCollection("scope"))
	rec.Set(pb.FieldConfig, map[string]any{
		"enabled":          true,
		"cooldown_seconds": 7,
		"rate_limit":       map[string]any{"per_room_per_minute": 3},
		"default_policy":   pb.PolicyAllow,
	})
	spec := perms.ToolSpec{DefaultPolicy: pb.PolicyDeny, CooldownSeconds: 1}
	applyToolScope(&spec, rec)
	if !spec.Enabled || spec.CooldownSeconds != 7 || spec.DefaultPolicy != pb.PolicyAllow {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	var rate map[string]int
	if err := json.Unmarshal(spec.RateLimit, &rate); err != nil {
		t.Fatalf("rate limit: %v", err)
	}
	if rate["per_room_per_minute"] != 3 {
		t.Fatalf("rate limit = %+v", rate)
	}
}

func TestToolScopeMatches(t *testing.T) {
	req := perms.Request{Actor: "@a:example.org", RoomID: "!r:example.org", Spaces: []string{"!s:example.org"}}
	cases := []struct {
		scopeType, scopeID string
		want               bool
	}{
		{pb.ScopeGlobal, "", true},
		{pb.ScopeUser, "@a:example.org", true},
		{pb.ScopeUser, "@b:example.org", false},
		{pb.ScopeRoom, "!r:example.org", true},
		{pb.ScopeRoom, "!other:example.org", false},
		{pb.ScopeSpace, "!s:example.org", true},
		{pb.ScopeSpace, "!other:example.org", false},
	}
	for _, tc := range cases {
		rec := core.NewRecord(core.NewBaseCollection("scope"))
		rec.Set(pb.FieldScopeType, tc.scopeType)
		rec.Set(pb.FieldScopeID, tc.scopeID)
		if got := toolScopeMatches(rec, req); got != tc.want {
			t.Errorf("%s/%s = %t, want %t", tc.scopeType, tc.scopeID, got, tc.want)
		}
	}
}
