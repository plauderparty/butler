// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"fmt"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// closeCandidates is the single source of truth for which managed voice
// rooms an actor may close from one conversation. Target selection, preflight
// and execution all derive their candidates from this list.
func (f *Feature) closeCandidates(ctx context.Context, q framework.TargetQuery) ([]RoomRecord, error) {
	records, err := f.listRecords(ctx)
	if err != nil {
		return nil, err
	}
	if rec, ok := recordByRoom(records, q.SourceRoom); ok {
		if f.closeableManagedRoom(rec) && f.canClose(q.Actor, rec) {
			return []RoomRecord{rec}, nil
		}
		return nil, nil
	}
	if q.InDM {
		return nil, nil
	}
	setting, _, ok, err := f.findMappedRequestConfig(q.SourceRoom, false)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var out []RoomRecord
	for _, rec := range records {
		if rec.SpaceID == string(setting.SpaceID) && f.closeableManagedRoom(rec) && f.canClose(q.Actor, rec) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (f *Feature) closeTargets(ctx context.Context, q framework.TargetQuery) ([]framework.TargetCandidate, error) {
	records, err := f.closeCandidates(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]framework.TargetCandidate, 0, len(records))
	for _, rec := range records {
		out = append(out, framework.TargetCandidate{Kind: framework.KindRoom, ID: id.RoomID(rec.RoomID)})
	}
	return out, nil
}

func (f *Feature) closeableManagedRoom(rec RoomRecord) bool {
	roomID := id.RoomID(rec.RoomID)
	if rec.RoomID == "" || f.host.Spaces().IsAdminRoom(roomID) {
		return false
	}
	info, ok := f.host.Rooms().Info(roomID)
	return ok && info.Membership == event.MembershipJoin && !info.IsSpace()
}

func (f *Feature) canClose(actor id.UserID, rec RoomRecord) bool {
	if rec.Owner == string(actor) {
		return true
	}
	return f.host.Authorize(actor, framework.KindSpace, id.RoomID(rec.SpaceID), framework.Owner)
}

// resolveCloseRecord uses closeCandidates so preflight and execution enforce
// exactly the same rules as target selection.
func (f *Feature) resolveCloseRecord(ctx context.Context, c *framework.CommandContext) (RoomRecord, error) {
	records, err := f.closeCandidates(ctx, framework.TargetQuery{
		Actor: c.Actor, SourceRoom: c.SourceRoom, InDM: c.InDM,
	})
	if err != nil {
		return RoomRecord{}, err
	}
	if rec, ok := recordByRoom(records, c.Target.ID); ok {
		return rec, nil
	}
	return RoomRecord{}, fmt.Errorf("%s is not a managed temporary voice room you can close here", f.roomLabel(c.Target.ID))
}

func (f *Feature) preflightClose(ctx context.Context, c *framework.CommandContext) error {
	_, err := f.resolveCloseRecord(ctx, c)
	return err
}

func (f *Feature) cmdClose(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	rec, err := f.resolveCloseRecord(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if rec.Closing {
		return framework.Response{Text: fmt.Sprintf("Temporary voice room %s is already closing; Butler will finish cleanup shortly.", f.recordLabel(rec))}, nil
	}
	if err := f.requestClose(ctx, rec, "closed by "+string(c.Actor)); err != nil {
		return framework.Response{}, err
	}
	text := fmt.Sprintf("Temporary voice room %s was deleted.", f.recordLabel(rec))
	if current, ok, err := f.getRecord(ctx, id.UserID(rec.Owner)); err == nil && ok && current.Closing {
		text = fmt.Sprintf("Closing temporary voice room %s; Butler will finish removing access and the Space link shortly.", f.recordLabel(rec))
	}
	f.Wake()
	return framework.Response{Text: text}, nil
}
