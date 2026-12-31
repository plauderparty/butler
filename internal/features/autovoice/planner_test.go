// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"reflect"
	"testing"

	"maunium.net/go/mautrix/id"
)

func TestPlanLadderNumberingAndDrift(t *testing.T) {
	used := func(n int) roomState {
		return roomState{ID: id.RoomID("!r" + string(rune('0'+n))), Number: n, Known: true, InUse: true}
	}
	empty := func(n int) roomState {
		return roomState{ID: id.RoomID("!e" + string(rune('0'+n))), Number: n, Known: true, EmptyFor: true}
	}
	tests := []struct {
		name  string
		rooms []roomState
		want  ladderPlan
	}{
		{name: "initial", want: ladderPlan{ReadyNumber: 1, Create: true}},
		{name: "normal prefix", rooms: []roomState{used(1), used(2), empty(3)}, want: ladderPlan{ReadyNumber: 3, ReadyRoom: empty(3).ID}},
		{name: "fill smallest gap", rooms: []roomState{used(1), used(5), empty(6)}, want: ladderPlan{ReadyNumber: 2, Retire: []id.RoomID{empty(6).ID}}},
		{name: "lower empty becomes ready", rooms: []roomState{used(2), empty(1), empty(3)}, want: ladderPlan{ReadyNumber: 1, ReadyRoom: empty(1).ID, Retire: []id.RoomID{empty(3).ID}}},
		{name: "duplicate empty", rooms: []roomState{used(1), empty(2), {ID: "!z", Number: 2, Known: true, EmptyFor: true}}, want: ladderPlan{ReadyNumber: 2, ReadyRoom: empty(2).ID, Retire: []id.RoomID{"!z"}}},
		{name: "pending desired waits", rooms: []roomState{used(1), {ID: "!p", Number: 2, Known: true}}, want: ladderPlan{ReadyNumber: 2}},
		{name: "unknown reserves", rooms: []roomState{used(1), {ID: "!u", Number: 2}}, want: ladderPlan{ReadyNumber: 3, Create: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := planLadder(tc.rooms)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("plan = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestPlanLadderNeverCreatesWhileSurplusEmptyExists(t *testing.T) {
	plan := planLadder([]roomState{
		{ID: "!one", Number: 1, Known: true, InUse: true},
		{ID: "!six", Number: 6, Known: true, EmptyFor: true},
	})
	if plan.Create || plan.ReadyRoom != "" || !reflect.DeepEqual(plan.Retire, []id.RoomID{"!six"}) {
		t.Fatalf("unexpected plan: %#v", plan)
	}
}
