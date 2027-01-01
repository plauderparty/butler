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
		facts = append(facts, fmt.Sprintf("Voice room: %s. Cannot create another; use voice_invite.", f.roomSummary(own)))
	} else if err == nil {
		facts = append(facts, "No active voice room.")
	}
	if q.InDM {
		facts = append(facts, "Voice rooms are created in a request channel, not DM.")
		return facts
	}
	if setting, _, ok, err := f.createContext(q.SourceRoom); err == nil && ok {
		space := f.spaceLabel(setting.SpaceID)
		facts = append(facts, fmt.Sprintf("Voice room request channel for %s.", space))
		return facts
	}
	if setting, _, ok, err := f.findMappedRequestConfig(q.SourceRoom, false); err == nil && ok {
		if !setting.Enabled {
			facts = append(facts, fmt.Sprintf("Voice rooms for %s are disabled.", f.spaceLabel(setting.SpaceID)))
		} else {
			facts = append(facts, fmt.Sprintf("Voice rooms for %s need a destination Space configured by an owner.", f.spaceLabel(setting.SpaceID)))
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
			facts = append(facts, fmt.Sprintf("Voice room owned by %s; create new ones in a request channel.", owner))
			return facts
		}
	}
	facts = append(facts, "Cannot create voice rooms here; an owner must configure a request channel.")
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
