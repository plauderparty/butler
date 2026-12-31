// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"sort"

	"maunium.net/go/mautrix/id"
)

// roomState is the small, explicit input to the numbering decision. Unknown
// rooms reserve their number but are never changed.
type roomState struct {
	ID       id.RoomID
	Number   int
	Known    bool
	InUse    bool
	Frozen   bool
	EmptyFor bool // empty and past the grace period
}

type ladderPlan struct {
	ReadyNumber int
	ReadyRoom   id.RoomID
	Retire      []id.RoomID
	Create      bool
}

// planLadder computes the only safe next step. Used, unknown and frozen rooms
// reserve their numbers. The smallest unreserved positive number is the ready
// channel. Empty surplus channels are retired before a replacement is created
// so there is never more than one joinable ready channel.
func planLadder(rooms []roomState) ladderPlan {
	hardUsed := make(map[int]bool)
	pending := make(map[int]bool)
	for _, r := range rooms {
		if r.Number < 1 || r.Number > maxNumber {
			continue
		}
		if !r.Known || r.InUse || r.Frozen {
			hardUsed[r.Number] = true
		}
		if r.Known && !r.InUse && !r.Frozen && !r.EmptyFor {
			pending[r.Number] = true
		}
	}
	desired := 1
	for hardUsed[desired] {
		desired++
	}
	plan := ladderPlan{ReadyNumber: desired}
	if desired > maxNumber {
		return plan
	}

	var candidates []roomState
	for _, r := range rooms {
		if r.Known && !r.InUse && !r.Frozen && r.EmptyFor {
			candidates = append(candidates, r)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Number != candidates[j].Number {
			return candidates[i].Number < candidates[j].Number
		}
		return candidates[i].ID < candidates[j].ID
	})
	for _, r := range candidates {
		if r.Number == desired && plan.ReadyRoom == "" {
			plan.ReadyRoom = r.ID
			continue
		}
		plan.Retire = append(plan.Retire, r.ID)
	}
	// An empty room at the desired number that is still inside its grace
	// period will become the ready room or a surplus room shortly. Do not
	// create a higher-numbered ready room and immediately retire it again.
	if plan.ReadyRoom == "" && pending[desired] {
		return plan
	}
	if plan.ReadyRoom == "" && len(plan.Retire) == 0 {
		plan.Create = true
	}
	return plan
}
