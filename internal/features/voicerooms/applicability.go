// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// createApplicable narrows assistant discovery to contexts where creating a
// room can actually succeed. Typed commands still reach the handler and get
// its normal validation; execution rechecks every precondition.
func (f *Feature) createApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if c == nil || c.InDM || c.SourceRoom == "" {
		return false
	}
	return f.canCreateNow(ctx, c.SourceRoom, c.Actor)
}

func (f *Feature) canCreateNow(ctx context.Context, sourceRoom id.RoomID, actor id.UserID) bool {
	if sourceRoom == "" || actor == "" {
		return false
	}
	entry, _, ok, err := f.createContext(sourceRoom)
	if err != nil || !ok {
		return false
	}
	if _, exists, err := f.getRecord(ctx, actor); err != nil || exists {
		return false
	}
	f.mu.Lock()
	creating := f.creating[actor]
	f.mu.Unlock()
	if creating {
		return false
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return false
	}
	if len(records) >= maxActiveRoomsTotal {
		return false
	}
	inSpace := 0
	for _, rec := range records {
		if rec.SpaceID == string(entry.SpaceID) {
			inSpace++
		}
	}
	return inSpace < maxActiveRoomsPerSpace
}

// activeOwnRoom returns the actor's active, not-closing temporary room.
func (f *Feature) activeOwnRoom(ctx context.Context, actor id.UserID) (RoomRecord, bool) {
	rec, ok, err := f.getRecord(ctx, actor)
	if err != nil || !ok || rec.Closing {
		return RoomRecord{}, false
	}
	return rec, true
}

// inviteApplicable only offers inviting to an existing, active room.
func (f *Feature) inviteApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if c == nil || c.InDM {
		return false
	}
	_, ok := f.activeOwnRoom(ctx, c.Actor)
	return ok
}

// moveApplicable requires an active room and a real destination choice.
func (f *Feature) moveApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if c == nil || c.InDM {
		return false
	}
	if _, ok := f.activeOwnRoom(ctx, c.Actor); !ok {
		return false
	}
	_, cfg, ok, err := f.modelMoveConfig(ctx, framework.TargetQuery{
		Actor: c.Actor, SourceRoom: c.SourceRoom, InDM: c.InDM,
	})
	return err == nil && ok && len(cfg.Destinations) > 1
}

// closeApplicable offers closing only when the actor can actually close a
// live managed room in this conversation's scope.
func (f *Feature) closeApplicable(ctx context.Context, c *framework.CommandContext) bool {
	if c == nil || c.InDM {
		return false
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return false
	}
	for _, rec := range records {
		if rec.Closing || rec.Owner != string(c.Actor) || !f.closeableManagedRoom(rec) {
			continue
		}
		return true
	}
	entry, _, ok, err := f.findMappedRequestConfig(c.SourceRoom, false)
	if err != nil || !ok {
		return false
	}
	candidate := false
	for _, rec := range records {
		if rec.Closing || rec.SpaceID != string(entry.SpaceID) || rec.Owner == string(c.Actor) {
			continue
		}
		if f.closeableManagedRoom(rec) {
			candidate = true
			break
		}
	}
	return candidate && f.host.Authorize(ctx, c.Actor, framework.KindSpace, entry.SpaceID, framework.Owner)
}
