// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"fmt"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// chatContext provides bounded, read-only facts the assistant can rely on
// instead of guessing whether voice rooms are available or whether the actor
// already owns one. It never mutates state and never reveals other users'
// rooms or protected-room details.
func (f *Feature) chatContext(ctx context.Context, q framework.TargetQuery) []string {
	if q.Actor == "" || q.SourceRoom == "" || f.host.Rooms().Protected(q.SourceRoom) {
		return nil
	}
	// In group conversations, voice guidance is only relevant in an enabled
	// request channel or the actor's own active temporary room. This keeps
	// unconfigured or disabled Spaces from exposing voice-room capabilities to
	// the assistant.
	if !q.InDM && !f.contextRelevantToRoom(ctx, q.Actor, q.SourceRoom) {
		return nil
	}
	var facts []string
	own, hasOwn, err := f.getRecord(ctx, q.Actor)
	if err == nil && hasOwn {
		state := "active"
		if own.Closing {
			state = "closing"
		}
		facts = append(facts, fmt.Sprintf("You have %s temporary voice room %q in %s (visibility: %s).",
			state, f.recordLabel(own), f.spaceLabel(id.RoomID(own.SpaceID)), own.visibility()))
	} else if err == nil {
		facts = append(facts, "You do not currently have a temporary voice room.")
	}
	if q.InDM {
		facts = append(facts, "Temporary voice rooms are created by members in a configured request channel, not in a direct chat.")
		return facts
	}
	if setting, _, ok, err := f.createContext(q.SourceRoom); err == nil && ok {
		space := f.spaceLabel(setting.SpaceID)
		facts = append(facts, fmt.Sprintf("This channel is a configured temporary voice room request channel for %s; rooms can be created here.", space))
		return facts
	}
	if setting, _, ok, err := f.findMappedRequestConfig(q.SourceRoom, false); err == nil && ok {
		if !setting.Enabled {
			facts = append(facts, fmt.Sprintf("Temporary voice rooms are configured for %s but currently disabled.", f.spaceLabel(setting.SpaceID)))
		} else {
			facts = append(facts, fmt.Sprintf("Temporary voice rooms for %s are not fully configured; a Space owner must configure a destination Space.", f.spaceLabel(setting.SpaceID)))
		}
		return facts
	}
	records, err := f.listRecords(ctx)
	if err == nil {
		if rec, ok := recordByRoom(records, q.SourceRoom); ok {
			owner := "another member"
			if rec.Owner == string(q.Actor) {
				owner = "you"
			}
			facts = append(facts, fmt.Sprintf("This is a temporary voice room owned by %s; new temporary rooms can only be created in a configured request channel.", owner))
			return facts
		}
	}
	facts = append(facts, "Temporary voice rooms cannot be created here; they require a configured request channel. A Space owner can configure one from a direct chat.")
	return facts
}

func (f *Feature) contextRelevantToRoom(ctx context.Context, actor id.UserID, roomID id.RoomID) bool {
	if _, _, ok, err := f.findRequestConfig(roomID); err == nil && ok {
		return true
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return false
	}
	rec, ok := recordByRoom(records, roomID)
	return ok && rec.Owner == string(actor)
}
