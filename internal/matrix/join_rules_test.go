// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestJoinRuleAllowsFiltersAndDeduplicates(t *testing.T) {
	spaceA := id.RoomID("!a:test")
	spaceB := id.RoomID("!b:test")
	got := joinRuleAllows(&event.JoinRulesEventContent{
		JoinRule: event.JoinRuleRestricted,
		Allow: []event.JoinRuleAllow{
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceA},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceA},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: ""},
			{Type: "m.other", RoomID: spaceB},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceB},
		},
	})
	if len(got) != 2 || got[0] != spaceA || got[1] != spaceB {
		t.Fatalf("joinRuleAllows = %+v", got)
	}
	if got := joinRuleAllows(nil); got != nil {
		t.Fatalf("nil content = %+v", got)
	}
	if got := joinRuleAllows(&event.JoinRulesEventContent{JoinRule: event.JoinRulePublic}); got != nil {
		t.Fatalf("no allow entries = %+v", got)
	}
}
