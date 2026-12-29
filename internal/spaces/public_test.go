// SPDX-License-Identifier: GPL-3.0-or-later

package spaces_test

import (
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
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

	rule := func(rule event.JoinRule, allows ...id.RoomID) matrix.JoinRules {
		return matrix.JoinRules{Rule: rule, Allows: allows}
	}
	states := map[id.RoomID]spaces.JoinRuleState{
		publicSpace: {Join: rule(event.JoinRulePublic), IsSpace: true},
		subSpace:    {Join: rule(event.JoinRuleRestricted, publicSpace), IsSpace: true},
		inviteSpace: {Join: rule(event.JoinRuleInvite), IsSpace: true},
		cycleA:      {Join: rule(event.JoinRuleRestricted, cycleB), IsSpace: true},
		cycleB:      {Join: rule(event.JoinRuleRestricted, cycleA), IsSpace: true},
		publicRoom:  {Join: rule(event.JoinRulePublic), IsSpace: false},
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
		{"public channel", spaces.JoinRuleState{Join: rule(event.JoinRulePublic)}, true},
		{"restricted to public space", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, publicSpace)}, true},
		{"knock restricted to public space", spaces.JoinRuleState{Join: rule(event.JoinRuleKnockRestricted, publicSpace)}, true},
		{"restricted through public subspace chain", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, subSpace)}, true},
		{"restricted to invite space", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, inviteSpace)}, false},
		{"restricted to public non-space", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, publicRoom)}, false},
		{"restricted to unknown", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, "!missing:test")}, false},
		{"pure knock", spaces.JoinRuleState{Join: rule(event.JoinRuleKnock)}, false},
		{"invite", spaces.JoinRuleState{Join: rule(event.JoinRuleInvite)}, false},
		{"cycle without public seed", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, cycleA)}, false},
		{"cycle with public path", spaces.JoinRuleState{Join: rule(event.JoinRuleRestricted, cycleA, publicSpace)}, true},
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
