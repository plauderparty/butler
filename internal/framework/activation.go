// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
)

// ErrFeatureDisabled is the shared user-facing refusal for an opted-in feature
// that has not been enabled for the target conversation.
var ErrFeatureDisabled = errors.New("this feature is not enabled here; a Space owner can enable it in a direct chat with Butler")

// FeatureEnabledForRoom reports whether a feature has been explicitly enabled
// for the Space governing roomID, or for roomID itself when it is a standalone
// room or a Space. A room-level setting overrides parent Spaces; otherwise
// verified parent Spaces are searched outward. Missing settings mean disabled,
// so a newly joined Space or standalone room starts with every opt-in feature
// off until an owner enables it from Butler's direct chat. Direct chats remain
// available for owner configuration.
func FeatureEnabledForRoom(
	ctx context.Context,
	bot *matrix.Bot,
	sp *spaces.Service,
	st *store.Store,
	feature string,
	roomID id.RoomID,
) (bool, error) {
	if feature == "" || roomID == "" || bot == nil || sp == nil || st == nil {
		return false, errors.New("feature activation unavailable")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if bot.IsProtectedRoom(roomID) {
		return false, nil
	}
	info, ok := bot.RoomInfo(roomID)
	if !ok {
		return false, nil
	}
	if info.IsDM() {
		return true, nil
	}
	kind := spaces.KindRoom
	if info.IsSpace() {
		kind = spaces.KindSpace
	}
	setting, exists, err := st.Get(feature, kind, roomID)
	if err != nil {
		return false, err
	}
	if exists {
		return setting.Enabled, nil
	}
	// A top-level Space or standalone room has no governing Space and is
	// therefore disabled unless its own explicit setting above enabled it.
	// Nested Spaces and rooms inherit from verified parent Spaces.
	visited := map[id.RoomID]bool{roomID: true}
	frontier := append([]id.RoomID(nil), sp.VerifiedParents(roomID)...)
	for len(frontier) > 0 {
		var next []id.RoomID
		for _, parentID := range frontier {
			if visited[parentID] {
				continue
			}
			visited[parentID] = true
			parent, exists, err := st.Get(feature, spaces.KindSpace, parentID)
			if err != nil {
				return false, err
			}
			if exists {
				if parent.Enabled {
					return true, nil
				}
				// An explicit disable on a closer Space blocks that branch.
				continue
			}
			next = append(next, sp.VerifiedParents(parentID)...)
		}
		frontier = next
	}
	return false, nil
}
