// SPDX-License-Identifier: GPL-3.0-or-later

package engagement

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

type scoreScope struct {
	kind framework.Kind
	id   id.RoomID
}

func (s scoreScope) key() string { return string(s.kind) + "\x00" + string(s.id) }

// verifiedAncestors returns every Space that contains room through verified,
// reciprocal links. The result is sorted for deterministic board ordering.
func (f *Feature) verifiedAncestors(roomID id.RoomID) []id.RoomID {
	seen := map[id.RoomID]bool{roomID: true}
	queue := []id.RoomID{roomID}
	var out []id.RoomID
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, parent := range f.host.Spaces().VerifiedParents(current) {
			if parent == "" || seen[parent] || f.host.Rooms().Protected(parent) {
				continue
			}
			seen[parent] = true
			out = append(out, parent)
			queue = append(queue, parent)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// scopesForRoom resolves the boards an event in room contributes to. A room
// with any verified Space parent only contributes to enabled Spaces; a room
// without one contributes to its own board only when explicitly enabled.
func (f *Feature) scopesForRoom(roomID id.RoomID) []scoreScope {
	if roomID == "" || f.host.Rooms().Protected(roomID) {
		return nil
	}
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || info.IsDM() {
		return nil
	}
	ancestors := f.verifiedAncestors(roomID)
	if len(ancestors) > 0 {
		out := make([]scoreScope, 0, len(ancestors))
		for _, spaceID := range ancestors {
			if enabled, err := f.host.Enabled(framework.KindSpace, spaceID); err == nil && enabled {
				out = append(out, scoreScope{kind: framework.KindSpace, id: spaceID})
			}
		}
		return out
	}
	// A declared but unverified parent is not permission to fall back to a
	// standalone board. Fail closed until the link is verified.
	if len(f.host.Spaces().Parents(roomID)) > 0 {
		return nil
	}
	if enabled, err := f.host.Enabled(framework.KindRoom, roomID); err == nil && enabled {
		return []scoreScope{{kind: framework.KindRoom, id: roomID}}
	}
	return nil
}

func (f *Feature) scopeReadable(scope scoreScope, actor id.UserID) bool {
	if actor == "" || f.host.IsProtectedUser(actor) || f.host.Rooms().Protected(scope.id) {
		return false
	}
	member, ok := f.host.Rooms().Member(scope.id, actor)
	return ok && member.Membership == event.MembershipJoin
}

// scopeRooms returns the joined, non-protected rooms whose timelines make up
// a board. A Space includes its own room and regular rooms at every verified
// descendant level; nested Spaces are containers rather than chat rooms.
func (f *Feature) scopeRooms(ctx context.Context, scope scoreScope) []id.RoomID {
	if f.host.Rooms().Protected(scope.id) {
		return nil
	}
	if scope.kind == framework.KindRoom {
		if info, ok := f.host.Rooms().Info(scope.id); ok && !info.IsSpace() && !info.IsDM() {
			return []id.RoomID{scope.id}
		}
		return nil
	}
	info, ok := f.host.Rooms().Info(scope.id)
	if !ok || !info.IsSpace() || info.IsDM() {
		return nil
	}
	rooms := []id.RoomID{scope.id}
	seen := map[id.RoomID]bool{scope.id: true}
	f.host.Spaces().Walk(ctx, scope.id, func(item framework.WalkItem) bool {
		child := item.Child
		if child.RoomID == "" || seen[child.RoomID] || f.host.Rooms().Protected(child.RoomID) {
			return false
		}
		if !containsID(f.host.Spaces().VerifiedParents(child.RoomID), item.ParentID) {
			return false
		}
		seen[child.RoomID] = true
		childInfo, ok := f.host.Rooms().Info(child.RoomID)
		if !ok || childInfo.IsDM() || childInfo.Membership != event.MembershipJoin {
			return false
		}
		if childInfo.IsSpace() {
			return true
		}
		rooms = append(rooms, child.RoomID)
		return false
	})
	sort.Slice(rooms, func(i, j int) bool { return rooms[i] < rooms[j] })
	return rooms
}

func containsID(ids []id.RoomID, want id.RoomID) bool {
	for _, value := range ids {
		if value == want {
			return true
		}
	}
	return false
}

// scanScope reconstructs one board from current Matrix history. The returned
// table is disposable and is never written back to PocketBase.
func (f *Feature) scanScope(ctx context.Context, scope scoreScope) (scoreTable, bool) {
	total := make(scoreTable)
	complete := true
	since := f.scopeSince(scope)
	for _, roomID := range f.scopeRooms(ctx, scope) {
		result, err := f.host.Timeline().Room(ctx, roomID, 10000)
		if err != nil {
			complete = false
			continue
		}
		if !result.Complete {
			complete = false
		}
		// A single room scan is still useful when another room failed, but
		// callers are told that the result is incomplete.
		total.addTable(f.extractScores(result.Events, since))
	}
	return total, complete
}

// scopeSince reads the explicit start intent recorded when the board was
// enabled. Disabling keeps it so re-enabling restores the same window.
func (f *Feature) scopeSince(scope scoreScope) time.Time {
	setting, ok, err := f.host.Setting(scope.kind, scope.id)
	if err != nil || !ok || len(setting.Config) == 0 {
		return time.Time{}
	}
	var cfg struct {
		Since string `json:"since"`
	}
	if json.Unmarshal(setting.Config, &cfg) != nil || cfg.Since == "" {
		return time.Time{}
	}
	since, err := time.Parse(time.RFC3339, cfg.Since)
	if err != nil {
		return time.Time{}
	}
	return since
}

func (f *Feature) enableConfig(scope scoreScope) map[string]string {
	if since := f.scopeSince(scope); !since.IsZero() {
		return map[string]string{"since": since.UTC().Format(time.RFC3339)}
	}
	return map[string]string{"since": time.Now().UTC().Format(time.RFC3339)}
}
