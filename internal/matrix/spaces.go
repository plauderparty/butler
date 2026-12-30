// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// RemoveSpaceChild removes one m.space.child state event from a parent Space
// by sending the spec-defined empty content object. The local room cache is
// updated immediately after the homeserver accepts the state change so
// follow/cleanup features do not act on stale hierarchy data.
func (b *Bot) RemoveSpaceChild(ctx context.Context, parentID, childID id.RoomID) error {
	if parentID == "" || childID == "" {
		return errors.New("parent and child room IDs are required")
	}
	return b.sendAndApplyState(ctx, parentID, event.StateSpaceChild, string(childID), map[string]any{})
}

// RemoveSpaceParent removes the reciprocal m.space.parent reference from a
// child without touching the parent's authoritative m.space.child event.
// Callers use it for best-effort cleanup after unlinking from a Space.
func (b *Bot) RemoveSpaceParent(ctx context.Context, childID, parentID id.RoomID) error {
	if parentID == "" || childID == "" {
		return errors.New("parent and child room IDs are required")
	}
	return b.sendAndApplyState(ctx, childID, event.StateSpaceParent, string(parentID), map[string]any{})
}
