// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
)

// TimelineEvent is the matrix package's transient history observation. The
// alias keeps one definition across the transport/framework boundary; it is
// never persisted and must not be copied into feature documents.
type TimelineEvent = matrix.TimelineEvent

type TimelineResult = matrix.Timeline

// TimelineAPI provides bounded, on-demand reads from Matrix timeline history.
// It exists so features can reconstruct disposable projections without
// keeping shadow copies of Matrix observations in PocketBase.
type TimelineAPI struct {
	bot *matrix.Bot
}

// Timeline returns the framework history facade.
func (h *Host) Timeline() *TimelineAPI { return &TimelineAPI{bot: h.bot} }

// Room reads up to maxEvents recent timeline events. Callers receive partial
// results together with an error or Complete=false and must not present them
// as complete history.
func (a *TimelineAPI) Room(ctx context.Context, roomID id.RoomID, maxEvents int) (TimelineResult, error) {
	if a.bot.IsProtectedRoom(roomID) {
		return TimelineResult{}, ErrProtectedRoom
	}
	return a.bot.RoomTimeline(ctx, roomID, maxEvents)
}
