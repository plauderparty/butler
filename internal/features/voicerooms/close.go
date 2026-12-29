// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// resolveCloseRecord selects the closeable room without asking the caller to
// choose a Matrix target. A supplied name or alias is matched only against
// rooms this actor may close; otherwise the caller's own active room is used.
func (f *Feature) resolveCloseRecord(ctx context.Context, c *framework.CommandContext) (RoomRecord, error) {
	records, err := f.listRecords(ctx)
	if err != nil {
		return RoomRecord{}, err
	}
	ref := strings.TrimSpace(c.Arguments.String("room"))
	if ref == "" && c.Target.ID != "" && c.Target.ID != c.SourceRoom {
		ref = string(c.Target.ID)
	}
	if ref == "" {
		for _, rec := range records {
			if rec.Owner == string(c.Actor) && f.closeableManagedRoom(rec) {
				return rec, nil
			}
		}
		return RoomRecord{}, errors.New("you do not own an active temporary voice room")
	}
	var matches []RoomRecord
	for _, rec := range records {
		if !f.closeableManagedRoom(rec) || !f.canClose(c.Actor, rec) {
			continue
		}
		info, ok := f.host.Rooms().Info(id.RoomID(rec.RoomID))
		if ok && (string(info.RoomID) == ref || roomMatchesRef(info, ref)) {
			matches = append(matches, rec)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return RoomRecord{}, fmt.Errorf("more than one closeable voice room matches %q; use its room ID", ref)
	}
	return RoomRecord{}, fmt.Errorf("no closeable temporary voice room named %q found", ref)
}

func (f *Feature) closeableManagedRoom(rec RoomRecord) bool {
	roomID := id.RoomID(rec.RoomID)
	if rec.RoomID == "" || f.host.Rooms().Protected(roomID) {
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
