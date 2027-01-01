// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) anchorDestination(ctx context.Context, cfg LadderConfig, target id.RoomID) id.RoomID {
	if cfg.AnchorID == "" {
		return target
	}
	anchor := id.RoomID(cfg.AnchorID)
	if f.host.Rooms().Protected(anchor) {
		return target
	}
	var parents []id.RoomID
	for _, parent := range f.host.Spaces().Parents(anchor) {
		if parent.RoomID == target {
			return target
		}
		if ok, err := f.within(ctx, id.RoomID(cfg.RootID), parent.RoomID); err == nil && ok {
			parents = append(parents, parent.RoomID)
		}
	}
	sort.Slice(parents, func(i, j int) bool { return parents[i] < parents[j] })
	if len(parents) > 0 {
		return parents[0]
	}
	return target
}

func (f *Feature) managedSet(extra map[id.RoomID]roomMarker, root id.RoomID) map[id.RoomID]bool {
	set := make(map[id.RoomID]bool)
	source := f.discovered
	if extra != nil {
		source = extra
	}
	for roomID, m := range source {
		if m.Ladder == string(root) {
			set[roomID] = true
		}
	}
	return set
}

// defaultPlacement computes the insertion point for a new or recovered
// unlinked channel. Existing placement is never rewritten by reconciliation.
func (f *Feature) defaultPlacement(ctx context.Context, cfg LadderConfig, target, roomID id.RoomID, markers map[id.RoomID]roomMarker) (id.RoomID, string, error) {
	dest := f.anchorDestination(ctx, cfg, target)
	if err := f.host.Rooms().RefreshMetadata(ctx, dest); err != nil {
		return "", "", fmt.Errorf("refresh voice-channel destination: %w", err)
	}
	children := f.host.Spaces().Children(dest)
	position, relative := "first", id.RoomID("")
	if cfg.AnchorID != "" {
		anchor := id.RoomID(cfg.AnchorID)
		for _, child := range children {
			if child.RoomID == anchor {
				position, relative = "after", anchor
				break
			}
		}
	}
	order, err := orderForPosition(children, f.managedSet(markers, id.RoomID(cfg.RootID)), roomID, position, relative)
	if err != nil {
		return "", "", fmt.Errorf("choose voice-channel position: %w", err)
	}
	return dest, order, nil
}

func (f *Feature) linkDefault(ctx context.Context, cfg LadderConfig, target, roomID id.RoomID, markers map[id.RoomID]roomMarker) error {
	dest, order, err := f.defaultPlacement(ctx, cfg, target, roomID, markers)
	if err != nil {
		return err
	}
	if err := f.host.Actions().AddOrderedSpaceChild(ctx, dest, roomID, order); err != nil {
		return fmt.Errorf("link voice channel into Space: %w", err)
	}
	return nil
}

func (f *Feature) createReady(ctx context.Context, cfg LadderConfig, target id.RoomID, number int, markers map[id.RoomID]roomMarker) error {
	if number < 1 || number > maxNumber {
		return fmt.Errorf("voice-channel number is outside the supported range")
	}
	name := cfg.roomName(number)
	managed := f.managedSet(markers, id.RoomID(cfg.RootID))
	if len(managed) >= maxLadderRooms {
		return fmt.Errorf("this voice-channel ladder has reached its room limit")
	}
	// Reserve the placement before creating anything so a name collision or
	// ordering failure cannot leave a new unplaced room behind.
	dest, order, err := f.defaultPlacement(ctx, cfg, target, id.RoomID(""), markers)
	if err != nil {
		return err
	}
	for _, child := range f.host.Spaces().Children(dest) {
		if !managed[child.RoomID] && child.Info.Name == name {
			return fmt.Errorf("an unrelated channel named %q already exists in the destination; rename it or change the ladder", name)
		}
	}
	initial := []framework.RoomStateEvent{{
		Type: markerType, Content: roomMarker{Version: markerVersion, Ladder: cfg.RootID, Number: number}.content(),
	}}
	initial = append(initial, framework.RTCOpenCallSlotStateEvents()...)
	owner := f.currentSpaceOwner(ctx, id.RoomID(cfg.RootID))
	roomID, err := f.host.Actions().CreateRoom(ctx, framework.RoomCreateRequest{
		Name: name, RoomType: framework.CallRoomType,
		JoinRule: framework.JoinRuleRestricted, AllowedRoomIDs: []id.RoomID{id.RoomID(cfg.RootID)},
		Owner: owner, InitialState: initial,
	})
	if err != nil {
		return fmt.Errorf("create voice channel: %w", err)
	}
	markers[roomID] = roomMarker{Version: markerVersion, Ladder: cfg.RootID, Number: number}
	if err := f.host.Actions().AddOrderedSpaceChild(ctx, dest, roomID, order); err != nil {
		// The room is fully identifiable by its initial marker. The next
		// reconciliation repairs the link instead of creating a duplicate.
		return fmt.Errorf("link voice channel into Space: %w", err)
	}
	return nil
}

// currentSpaceOwner resolves a live Space owner at creation time instead of
// granting owner power to a historical actor ID forever.
func (f *Feature) currentSpaceOwner(ctx context.Context, root id.RoomID) id.UserID {
	if err := f.ensureFresh(ctx, root); err != nil {
		return ""
	}
	info, ok := f.host.Rooms().Info(root)
	if !ok || !info.IsSpace() {
		return ""
	}
	candidates := make(map[id.UserID]struct{})
	if info.Creator != "" {
		candidates[info.Creator] = struct{}{}
	}
	if info.PowerLevels != nil {
		for userID, level := range info.PowerLevels.Users {
			if level >= 100 {
				candidates[userID] = struct{}{}
			}
		}
	}
	ids := make([]id.UserID, 0, len(candidates))
	for userID := range candidates {
		if !f.host.IsProtectedUser(userID) && userID != f.host.UserID() {
			ids = append(ids, userID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, userID := range ids {
		state, known, err := f.host.Rooms().RefreshMember(ctx, root, userID)
		if err == nil && known && state.Membership == event.MembershipJoin {
			return userID
		}
	}
	return ""
}

func (f *Feature) resolveManagedRoom(ctx context.Context, cfg LadderConfig, ref string) (roomFact, error) {
	markers, err := f.discover(ctx, true)
	if err != nil {
		return roomFact{}, err
	}
	rooms, err := f.facts(ctx, id.RoomID(cfg.RootID), markers)
	if err != nil {
		return roomFact{}, err
	}
	ref = strings.TrimSpace(ref)
	var match *roomFact
	for i := range rooms {
		room := &rooms[i]
		matches := string(room.ID) == ref || strings.TrimSpace(room.Info.Name) == ref
		if !matches {
			continue
		}
		if match != nil {
			return roomFact{}, errors.New("more than one managed voice channel has that name; use its room ID")
		}
		match = room
	}
	if match == nil {
		return roomFact{}, fmt.Errorf("no managed voice channel named %q", ref)
	}
	return *match, nil
}
