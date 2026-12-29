// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestJoinRulesFromContentFiltersAndDeduplicates(t *testing.T) {
	spaceA := id.RoomID("!a:test")
	spaceB := id.RoomID("!b:test")
	got := joinRulesFromContent(&event.JoinRulesEventContent{
		JoinRule: event.JoinRuleRestricted,
		Allow: []event.JoinRuleAllow{
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceA},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceA},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: ""},
			{Type: "m.other", RoomID: spaceB},
			{Type: event.JoinRuleAllowRoomMembership, RoomID: spaceB},
		},
	})
	if got.Rule != event.JoinRuleRestricted || len(got.Allows) != 2 || got.Allows[0] != spaceA || got.Allows[1] != spaceB {
		t.Fatalf("joinRulesFromContent = %+v", got)
	}
	if got := joinRulesFromContent(nil); got.Rule != "" || got.Allows != nil {
		t.Fatalf("nil content = %+v", got)
	}
	if got := joinRulesFromContent(&event.JoinRulesEventContent{JoinRule: event.JoinRulePublic}); got.Rule != event.JoinRulePublic || got.Allows != nil {
		t.Fatalf("no allow entries = %+v", got)
	}
}
