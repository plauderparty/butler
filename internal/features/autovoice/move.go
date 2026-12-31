// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const moveNamespace = "moves"

// pendingMove records only an explicit owner command that still needs to be
// completed. It is removed as soon as both the new link and old-link cleanup
// succeed; it is never a cache of room placement.
type pendingMove struct {
	RootID string `json:"root_id"`
	RoomID string `json:"room_id"`
	DestID string `json:"dest_id"`
	Order  string `json:"order"`
}

type moveStore struct{ docs *framework.FeatureDocuments }

func (s *moveStore) put(ctx context.Context, m pendingMove) error {
	return s.docs.Put(ctx, m.RoomID, m)
}
func (s *moveStore) delete(ctx context.Context, roomID id.RoomID) error {
	return s.docs.Delete(ctx, string(roomID))
}
func (s *moveStore) list(ctx context.Context) ([]pendingMove, error) {
	items, err := s.docs.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pendingMove, 0, len(items))
	for _, item := range items {
		var m pendingMove
		if err := json.Unmarshal(item.Value, &m); err != nil {
			return nil, fmt.Errorf("decode pending voice-channel move: %w", err)
		}
		if m.RootID == "" || m.RoomID == "" || m.DestID == "" || m.Order == "" {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (f *Feature) completeMove(ctx context.Context, m pendingMove) error {
	root, roomID, dest := id.RoomID(m.RootID), id.RoomID(m.RoomID), id.RoomID(m.DestID)
	if f.host.Rooms().Protected(root) || f.host.Rooms().Protected(roomID) || f.host.Rooms().Protected(dest) {
		return framework.ErrProtectedRoom
	}
	if err := f.host.Actions().AddOrderedSpaceChild(ctx, dest, roomID, m.Order); err != nil {
		return fmt.Errorf("place voice channel in the destination: %w", err)
	}
	var failures []string
	for _, parent := range f.parentsWithin(ctx, root, roomID) {
		if parent == dest {
			continue
		}
		if err := f.host.Actions().RemoveSpaceLink(ctx, parent, roomID); err != nil {
			failures = append(failures, f.host.Label(framework.KindSpace, parent))
		}
	}
	if len(failures) > 0 {
		sort.Strings(failures)
		return fmt.Errorf("placed the voice channel in %s, but could not remove the old link in %s", f.host.Label(framework.KindSpace, dest), strings.Join(failures, ", "))
	}
	return nil
}

func (f *Feature) processPendingMoves(ctx context.Context) {
	moves, err := f.moves.list(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load pending voice-channel moves")
		return
	}
	for _, m := range moves {
		if err := f.completeMove(ctx, m); err != nil {
			f.log.Warn().Err(err).Str("room_id", m.RoomID).Msg("pending voice-channel move failed; will retry")
			continue
		}
		if err := f.moves.delete(ctx, id.RoomID(m.RoomID)); err != nil {
			f.log.Warn().Err(err).Str("room_id", m.RoomID).Msg("failed to clear completed voice-channel move")
		}
	}
}
