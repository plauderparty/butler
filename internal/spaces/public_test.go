// SPDX-License-Identifier: GPL-3.0-or-later

package spaces_test

import (
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/spaces"
)

func TestPubliclyJoinableRules(t *testing.T) {
	publicSpace := id.RoomID("!public-space:test")
	subSpace := id.RoomID("!sub-space:test")
	inviteSpace := id.RoomID("!invite-space:test")
	cycleA := id.RoomID("!cycle-a:test")
	cycleB := id.RoomID("!cycle-b:test")
	publicRoom := id.RoomID("!public-room:test")
	channel := id.RoomID("!channel:test")

	states := map[id.RoomID]spaces.JoinRuleState{
		publicSpace: {Rule: event.JoinRulePublic, IsSpace: true},
		subSpace:    {Rule: event.JoinRuleRestricted, Allows: []id.RoomID{publicSpace}, IsSpace: true},
		inviteSpace: {Rule: event.JoinRuleInvite, IsSpace: true},
		cycleA:      {Rule: event.JoinRuleRestricted, Allows: []id.RoomID{cycleB}, IsSpace: true},
		cycleB:      {Rule: event.JoinRuleRestricted, Allows: []id.RoomID{cycleA}, IsSpace: true},
		publicRoom:  {Rule: event.JoinRulePublic, IsSpace: false},
	}
	resolve := func(roomID id.RoomID) (spaces.JoinRuleState, bool) {
		state, ok := states[roomID]
		return state, ok
	}

	tests := []struct {
		name  string
		state spaces.JoinRuleState
		want  bool
	}{
		{"public channel", spaces.JoinRuleState{Rule: event.JoinRulePublic}, true},
		{"restricted to public space", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{publicSpace}}, true},
		{"knock restricted to public space", spaces.JoinRuleState{Rule: event.JoinRuleKnockRestricted, Allows: []id.RoomID{publicSpace}}, true},
		{"restricted through public subspace chain", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{subSpace}}, true},
		{"restricted to invite space", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{inviteSpace}}, false},
		{"restricted to public non-space", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{publicRoom}}, false},
		{"restricted to unknown", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{"!missing:test"}}, false},
		{"pure knock", spaces.JoinRuleState{Rule: event.JoinRuleKnock}, false},
		{"invite", spaces.JoinRuleState{Rule: event.JoinRuleInvite}, false},
		{"cycle without public seed", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{cycleA}}, false},
		{"cycle with public path", spaces.JoinRuleState{Rule: event.JoinRuleRestricted, Allows: []id.RoomID{cycleA, publicSpace}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			states[channel] = tc.state
			if got := spaces.PubliclyJoinable(channel, resolve); got != tc.want {
				t.Fatalf("PubliclyJoinable = %v, want %v", got, tc.want)
			}
		})
	}
	if spaces.PubliclyJoinable(channel, nil) {
		t.Fatal("nil resolver must fail closed")
	}
	if spaces.PubliclyJoinable("!missing:test", resolve) {
		t.Fatal("unknown start room must fail closed")
	}
}
