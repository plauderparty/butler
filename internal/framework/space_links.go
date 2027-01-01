// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
)

var (
	// ErrSpaceLinkExists means the child is already linked under the parent.
	ErrSpaceLinkExists = errors.New("that room or Space is already linked in this Space")
	// ErrSpaceLinkMissing means the parent has no child link to remove.
	ErrSpaceLinkMissing = errors.New("that room or Space is not directly linked in this Space")
)

// SpaceLinkChild is one verified direct child of a Space.
type SpaceLinkChild struct {
	ID   id.RoomID
	Name string
}

// SpaceLinkList is a bounded view of verified direct children. Omitted counts
// children Butler could not verify or that are protected; their identifiers
// are deliberately not exposed.
type SpaceLinkList struct {
	Children []SpaceLinkChild
	Omitted  int
}

// SpaceLinksAPI owns verified Space relationship management. Matrix state is
// authoritative; every decision refreshes the relevant rooms and checks live
// membership and effective power levels.
type SpaceLinksAPI struct {
	bot    *matrix.Bot
	spaces *spaces.Service
}

func (a *SpaceLinksAPI) freshJoined(ctx context.Context, roomID id.RoomID) (matrix.RoomInfo, error) {
	if roomID == "" {
		return matrix.RoomInfo{}, errors.New("room ID is required")
	}
	if a.bot.IsProtectedRoom(roomID) {
		return matrix.RoomInfo{}, ErrProtectedRoom
	}
	info, ok := a.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		return matrix.RoomInfo{}, errors.New("Butler is not joined to that room")
	}
	if err := a.bot.RefreshRoomMetadata(ctx, roomID); err != nil {
		return matrix.RoomInfo{}, fmt.Errorf("refresh room state: %w", err)
	}
	info, ok = a.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		return matrix.RoomInfo{}, errors.New("Butler is not joined to that room")
	}
	botMember, ok, err := a.bot.RefreshMember(ctx, roomID, a.bot.UserID())
	if err != nil {
		return matrix.RoomInfo{}, fmt.Errorf("verify Butler membership: %w", err)
	}
	if !ok || botMember.Membership != event.MembershipJoin {
		return matrix.RoomInfo{}, errors.New("Butler is not joined to that room")
	}
	protected, err := a.bot.HasProtectedMember(ctx, roomID)
	if err != nil {
		return matrix.RoomInfo{}, fmt.Errorf("verify room protection: %w", err)
	}
	if protected {
		return matrix.RoomInfo{}, ErrProtectedRoom
	}
	return info, nil
}

func spaceLinkName(info matrix.RoomInfo) string {
	return RoomLabel(RoomInfo(info))
}

func (a *SpaceLinksAPI) powerReady(actor id.UserID, info matrix.RoomInfo, eventType string) bool {
	if actor == "" || a.bot.IsProtectedRoom(info.RoomID) {
		return false
	}
	member, ok := a.bot.Member(info.RoomID, actor)
	if !ok || member.Membership != event.MembershipJoin {
		return false
	}
	required := requiredStatePower(info, eventType)
	return info.ActorPowerLevel(actor) >= required && info.ActorPowerLevel(a.bot.UserID()) >= required
}

func requiredStatePower(info matrix.RoomInfo, eventType string) int {
	if info.PowerLevels == nil {
		return 50
	}
	if level, ok := info.PowerLevels.Events[eventType]; ok {
		return level
	}
	if info.PowerLevels.StateDefaultPtr != nil {
		return *info.PowerLevels.StateDefaultPtr
	}
	return 50
}

func (a *SpaceLinksAPI) requirePower(ctx context.Context, info matrix.RoomInfo, actor id.UserID, eventType string) error {
	required := requiredStatePower(info, eventType)
	if actor == "" {
		return errors.New("sender is required")
	}
	state, ok, err := a.bot.RefreshMember(ctx, info.RoomID, actor)
	if err != nil {
		return fmt.Errorf("verify sender membership: %w", err)
	}
	if !ok || state.Membership != event.MembershipJoin {
		return errors.New("you are not joined to that room or Space")
	}
	if info.ActorPowerLevel(actor) < required {
		return fmt.Errorf("you lack Matrix permission to update %s in that room or Space", eventType)
	}
	botState, ok, err := a.bot.RefreshMember(ctx, info.RoomID, a.bot.UserID())
	if err != nil {
		return fmt.Errorf("verify Butler membership: %w", err)
	}
	if !ok || botState.Membership != event.MembershipJoin {
		return errors.New("Butler is not joined to that room or Space")
	}
	if info.ActorPowerLevel(a.bot.UserID()) < required {
		return fmt.Errorf("Butler lacks Matrix permission to update %s in that room or Space", eventType)
	}
	return nil
}

func (a *SpaceLinksAPI) verifyParent(ctx context.Context, parentID id.RoomID) (matrix.RoomInfo, error) {
	info, err := a.freshJoined(ctx, parentID)
	if err != nil {
		return matrix.RoomInfo{}, err
	}
	if !info.IsSpace() {
		return matrix.RoomInfo{}, errors.New("the selected target is not a Space")
	}
	return info, nil
}

// List returns direct, verified children of one kind. It refreshes the parent
// hierarchy and omits protected or unverifiable references.
func (a *SpaceLinksAPI) List(ctx context.Context, parentID id.RoomID, kind spaces.Kind) (SpaceLinkList, error) {
	parent, err := a.verifyParent(ctx, parentID)
	if err != nil {
		return SpaceLinkList{}, err
	}
	const maxListedChildren = 100
	ids := make([]id.RoomID, 0, len(parent.SpaceChildren))
	for childID := range parent.SpaceChildren {
		ids = append(ids, childID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var out SpaceLinkList
	for _, childID := range ids {
		if err := ctx.Err(); err != nil {
			return SpaceLinkList{}, err
		}
		if a.bot.IsProtectedRoom(childID) {
			out.Omitted++
			continue
		}
		if len(out.Children) >= maxListedChildren {
			out.Omitted++
			continue
		}
		info, err := a.freshJoined(ctx, childID)
		if err != nil {
			out.Omitted++
			continue
		}
		if spaces.KindFor(info) != kind {
			continue
		}
		out.Children = append(out.Children, SpaceLinkChild{ID: childID, Name: spaceLinkName(info)})
	}
	return out, nil
}

// AddCandidates returns a bounded, discovery-only set of rooms the actor
// appears able to link under parentID. It uses the in-memory projection only;
// CheckAdd and Add repeat live membership and permission checks before any
// confirmation or write.
func (a *SpaceLinksAPI) AddCandidates(actor id.UserID, parentID id.RoomID, kind spaces.Kind) []SpaceLinkChild {
	parent, ok := a.bot.RoomInfo(parentID)
	if !ok || !parent.IsSpace() || parent.Membership != event.MembershipJoin || a.bot.IsProtectedRoom(parentID) {
		return nil
	}
	if !a.powerReady(actor, parent, event.StateSpaceChild.Type) {
		return nil
	}
	out := make([]SpaceLinkChild, 0)
	for _, roomID := range a.bot.RoomIDs() {
		if roomID == parentID || a.bot.IsProtectedRoom(roomID) {
			continue
		}
		if _, linked := parent.SpaceChildren[roomID]; linked {
			continue
		}
		info, ok := a.bot.RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || spaces.KindFor(info) != kind {
			continue
		}
		if !a.powerReady(actor, info, event.StateSpaceParent.Type) {
			continue
		}
		out = append(out, SpaceLinkChild{ID: roomID, Name: spaceLinkName(info)})
		if len(out) == 50 {
			break
		}
	}
	return out
}

// AddChoices returns discovery-only candidates across every Space the actor
// appears able to manage. Callers use these to build trusted model choices;
// Add revalidates the chosen target and child live.
func (a *SpaceLinksAPI) AddChoices(actor id.UserID, kind spaces.Kind) []SpaceLinkChild {
	seen := make(map[id.RoomID]bool)
	out := make([]SpaceLinkChild, 0)
	for _, roomID := range a.bot.RoomIDs() {
		info, ok := a.bot.RoomInfo(roomID)
		if !ok || !info.IsSpace() || info.Membership != event.MembershipJoin || a.bot.IsProtectedRoom(roomID) {
			continue
		}
		for _, child := range a.AddCandidates(actor, roomID, kind) {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			out = append(out, child)
			if len(out) >= 25 {
				return out
			}
		}
	}
	return out
}

// RemoveChoices returns discovery-only direct children across Spaces the
// actor appears able to manage. Live checks run again during preflight and
// removal; unverified or protected children are never offered.
func (a *SpaceLinksAPI) RemoveChoices(actor id.UserID, kind spaces.Kind) []SpaceLinkChild {
	seen := make(map[id.RoomID]bool)
	out := make([]SpaceLinkChild, 0)
	for _, roomID := range a.bot.RoomIDs() {
		parent, ok := a.bot.RoomInfo(roomID)
		if !ok || !parent.IsSpace() || parent.Membership != event.MembershipJoin || a.bot.IsProtectedRoom(roomID) {
			continue
		}
		if !a.powerReady(actor, parent, event.StateSpaceChild.Type) {
			continue
		}
		children := make([]id.RoomID, 0, len(parent.SpaceChildren))
		for childID := range parent.SpaceChildren {
			children = append(children, childID)
		}
		sort.Slice(children, func(i, j int) bool { return children[i] < children[j] })
		for _, childID := range children {
			if seen[childID] || a.bot.IsProtectedRoom(childID) {
				continue
			}
			info, ok := a.bot.RoomInfo(childID)
			if !ok || info.Membership != event.MembershipJoin || spaces.KindFor(info) != kind {
				continue
			}
			seen[childID] = true
			out = append(out, SpaceLinkChild{ID: childID, Name: spaceLinkName(info)})
			if len(out) >= 25 {
				return out
			}
		}
	}
	return out
}

// CheckAdd verifies every precondition for linking childRef under parentID.
// It is read-only and may be called by preflight and immediately before the
// mutation; the mutation path repeats these checks.
func (a *SpaceLinksAPI) CheckAdd(ctx context.Context, actor id.UserID, parentID id.RoomID, childRef string, kind spaces.Kind) (id.RoomID, error) {
	parent, err := a.verifyParent(ctx, parentID)
	if err != nil {
		return "", err
	}
	childID, err := a.bot.ResolveRoom(ctx, childRef)
	if err != nil {
		return "", err
	}
	if childID == parentID {
		return "", errors.New("a Space cannot contain itself")
	}
	if a.bot.IsProtectedRoom(childID) {
		return "", ErrProtectedRoom
	}
	if _, exists := parent.SpaceChildren[childID]; exists {
		return "", ErrSpaceLinkExists
	}
	child, err := a.freshJoined(ctx, childID)
	if err != nil {
		return "", err
	}
	if kind == spaces.KindSpace && !child.IsSpace() {
		return "", errors.New("that room is not a Space")
	}
	if kind == spaces.KindRoom && child.IsSpace() {
		return "", errors.New("that target is a Space; use a subspace command")
	}
	if kind == spaces.KindSpace {
		cycle := false
		complete := a.spaces.Walk(ctx, childID, func(item spaces.WalkItem) bool {
			if item.Child.RoomID == parentID {
				cycle = true
				return false
			}
			return true
		})
		if cycle {
			return "", errors.New("that Space already contains this Space")
		}
		if !complete {
			return "", errors.New("could not verify that the Space hierarchy is acyclic")
		}
	}
	if err := a.requirePower(ctx, parent, actor, event.StateSpaceChild.Type); err != nil {
		return "", err
	}
	if err := a.requirePower(ctx, child, actor, event.StateSpaceParent.Type); err != nil {
		return "", err
	}
	return childID, nil
}

// Add links an existing, joined child under a Space after repeating every
// live check. It never creates, joins, invites or otherwise alters access to
// the child.
func (a *SpaceLinksAPI) Add(ctx context.Context, actor id.UserID, parentID id.RoomID, childRef string, kind spaces.Kind) (id.RoomID, error) {
	childID, err := a.CheckAdd(ctx, actor, parentID, childRef, kind)
	if err != nil {
		return "", err
	}
	if err := a.bot.AddSpaceChild(ctx, parentID, childID); err != nil {
		return "", err
	}
	return childID, nil
}

func singleSpaceLinkRef(raw string) (string, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" || strings.EqualFold(ref, "all") || ref == "*" || strings.ContainsAny(ref, " \t\r\n,") {
		return "", errors.New("removal accepts exactly one concrete room or Space at a time; wildcard and bulk removal are not supported")
	}
	return ref, nil
}

// CheckRemove verifies that parentID directly links exactly one concrete child
// and that actor and Butler may remove the parent's authoritative
// m.space.child event. Bulk and wildcard selection are deliberately rejected.
func (a *SpaceLinksAPI) CheckRemove(ctx context.Context, actor id.UserID, parentID id.RoomID, childRef string, kind spaces.Kind) (id.RoomID, error) {
	ref, err := singleSpaceLinkRef(childRef)
	if err != nil {
		return "", err
	}
	parent, err := a.verifyParent(ctx, parentID)
	if err != nil {
		return "", err
	}
	childID, err := a.bot.ResolveRoom(ctx, ref)
	if err != nil {
		return "", err
	}
	if a.bot.IsProtectedRoom(childID) {
		return "", ErrProtectedRoom
	}
	if _, exists := parent.SpaceChildren[childID]; !exists {
		return "", ErrSpaceLinkMissing
	}
	if info, ok := a.bot.RoomInfo(childID); ok && info.Membership == event.MembershipJoin {
		if info.IsSpace() != (kind == spaces.KindSpace) {
			return "", fmt.Errorf("that child is not a %s", kind)
		}
	}
	if err := a.requirePower(ctx, parent, actor, event.StateSpaceChild.Type); err != nil {
		return "", err
	}
	return childID, nil
}

// Remove deletes only the parent's direct link and returns an optional warning
// when best-effort reciprocal parent cleanup could not be completed. The
// authoritative parent unlink remains successful when a warning is returned.
func (a *SpaceLinksAPI) Remove(ctx context.Context, actor id.UserID, parentID id.RoomID, childRef string, kind spaces.Kind) (warning string, err error) {
	childID, err := a.CheckRemove(ctx, actor, parentID, childRef, kind)
	if err != nil {
		return "", err
	}
	if err := a.bot.RemoveSpaceChild(ctx, parentID, childID); err != nil {
		return "", err
	}
	child, err := a.freshJoined(ctx, childID)
	if err != nil {
		if errors.Is(err, ErrProtectedRoom) {
			return "the reciprocal parent link was left untouched", nil
		}
		return "Butler could not verify the child to remove the reciprocal parent link", nil
	}
	if err := a.requirePower(ctx, child, actor, event.StateSpaceParent.Type); err != nil {
		return "the reciprocal parent link was left in place: " + err.Error(), nil
	}
	if err := a.bot.RemoveSpaceParent(ctx, childID, parentID); err != nil {
		return "reciprocal parent cleanup failed: " + err.Error(), nil
	}
	return "", nil
}
