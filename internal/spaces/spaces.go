// SPDX-License-Identifier: GPL-3.0-or-later

// Package spaces provides verified Space hierarchy traversal and contextual
// role resolution. A channel with a declared parent Space is governed by that
// Space's owner, not by the channel's own power levels.
package spaces

import (
	"context"
	"errors"
	"sort"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/pb"
)

type Kind string

const (
	KindSpace Kind = pb.RoomTypeSpace
	KindRoom  Kind = pb.RoomTypeRoom
)

type Target struct {
	Kind Kind
	ID   id.RoomID
}

type Node struct {
	RoomID   id.RoomID
	Kind     Kind
	ParentID id.RoomID
	// Order is the parent's m.space.child order value used by Matrix clients
	// to sort children. Empty means the client sorts it after ordered entries.
	Order    string
	Via      []string
	Joined   bool
	Verified bool
	Info     matrix.RoomInfo
}

type Service struct {
	bot *matrix.Bot
	log zerolog.Logger
}

func New(bot *matrix.Bot, log zerolog.Logger) *Service {
	return &Service{bot: bot, log: log.With().Str("component", "spaces").Logger()}
}

// KindFor maps room metadata to its contextual target kind.
func KindFor(info matrix.RoomInfo) Kind {
	if info.IsSpace() {
		return KindSpace
	}
	return KindRoom
}

// TargetFor determines whether a room is a Space or a regular channel.
func (s *Service) TargetFor(roomID id.RoomID) (Target, bool) {
	if s.bot.IsProtectedRoom(roomID) {
		return Target{}, false
	}
	info, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return Target{}, false
	}
	return Target{Kind: KindFor(info), ID: roomID}, true
}

// Child is one direct m.space.child reference of a Space.
type Child struct {
	RoomID     id.RoomID
	Order      string
	Via        []string
	Info       matrix.RoomInfo
	Known      bool
	Reciprocal bool
}

// Children returns the direct child references of a Space in deterministic
// order. Reciprocal is true only when both the parent's m.space.child and the
// child's m.space.parent declare each other.
func (s *Service) Children(parentID id.RoomID) []Child {
	if s.bot.IsProtectedRoom(parentID) {
		return nil
	}
	parent, ok := s.bot.RoomInfo(parentID)
	if !ok {
		return nil
	}
	ids := make([]id.RoomID, 0, len(parent.SpaceChildren))
	for childID := range parent.SpaceChildren {
		ids = append(ids, childID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]Child, 0, len(ids))
	for _, childID := range ids {
		if s.bot.IsProtectedRoom(childID) {
			continue
		}
		out = append(out, s.child(parentID, parent, childID))
	}
	return out
}

// Child resolves one direct m.space.child reference of parentID. It is used
// after a join refreshes room state without having to re-enumerate siblings.
func (s *Service) Child(parentID, childID id.RoomID) (Child, bool) {
	if s.bot.IsProtectedRoom(parentID) || s.bot.IsProtectedRoom(childID) {
		return Child{}, false
	}
	parent, ok := s.bot.RoomInfo(parentID)
	if !ok {
		return Child{}, false
	}
	if _, ok := parent.SpaceChildren[childID]; !ok {
		return Child{}, false
	}
	return s.child(parentID, parent, childID), true
}

func (s *Service) child(parentID id.RoomID, parent matrix.RoomInfo, childID id.RoomID) Child {
	ref := parent.SpaceChildren[childID]
	childInfo, known := s.bot.RoomInfo(childID)
	via := append([]string(nil), ref.Via...)
	if known {
		if parentRef, ok := childInfo.SpaceParents[parentID]; ok {
			via = append(via, parentRef.Via...)
		}
	}
	child := Child{RoomID: childID, Order: ref.Order, Via: routeServers(via, childID), Info: childInfo, Known: known}
	if known {
		child.Reciprocal = reciprocal(childID, childInfo, parentID, parent)
	}
	return child
}

// routeServers normalizes declared via servers and falls back only to the
// homeserver embedded in legacy room IDs. Serverless room IDs carry no routing
// information, so Butler's own homeserver is never invented as a candidate.
func routeServers(via []string, roomID id.RoomID) []string {
	out := matrixid.UniqueServerNames(via)
	if len(out) == 0 {
		if server := matrixid.ServerName(string(roomID)); server != "" {
			out = []string{server}
		}
	}
	return out
}

// JoinableRule reports whether a room can be joined without an invite.
func JoinableRule(rule event.JoinRule) bool {
	return rule == event.JoinRulePublic || rule == event.JoinRuleRestricted
}

// RequiresReciprocal reports whether a declared child needs a reverse
// m.space.parent link. Sub-Spaces and public/restricted channels are declared
// by the followed parent; private channels need the stronger verification.
func RequiresReciprocal(info matrix.RoomInfo) bool {
	return !info.IsSpace() && !JoinableRule(info.JoinRules.Rule)
}

// reciprocal checks mutual parent/child declarations. Routing metadata such
// as via is optional on m.space.parent and is handled separately when joining.
func reciprocal(childID id.RoomID, child matrix.RoomInfo, parentID id.RoomID, parent matrix.RoomInfo) bool {
	if !parent.IsSpace() || parent.Membership != event.MembershipJoin {
		return false
	}
	if _, ok := child.SpaceParents[parentID]; !ok {
		return false
	}
	_, ok := parent.SpaceChildren[childID]
	return ok
}

// VerifiedParents returns parents that both declare the child and are declared
// by the child. This reciprocal check prevents an unrelated Space from claiming
// a private room.
func (s *Service) VerifiedParents(roomID id.RoomID) []id.RoomID {
	if s.bot.IsProtectedRoom(roomID) {
		return nil
	}
	child, ok := s.bot.RoomInfo(roomID)
	if !ok || len(child.SpaceParents) == 0 {
		return nil
	}
	parents := make([]id.RoomID, 0)
	for parentID := range child.SpaceParents {
		if s.bot.IsProtectedRoom(parentID) {
			continue
		}
		parent, ok := s.bot.RoomInfo(parentID)
		if !ok || !reciprocal(roomID, child, parentID, parent) {
			continue
		}
		parents = append(parents, parentID)
	}
	sort.Slice(parents, func(i, j int) bool { return parents[i] < parents[j] })
	return parents
}

// LocalRole resolves the actor's role from the room's own Matrix power levels
// only. It intentionally ignores parent Space authority and is used by
// room-scoped features that operate on a single channel.
func (s *Service) LocalRole(roomID id.RoomID, actor id.UserID) access.Role {
	if actor == "" || roomID == "" {
		return access.Member
	}
	info, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return access.Member
	}
	return s.localRoomRole(roomID, info, actor)
}

func (s *Service) localRoomRole(roomID id.RoomID, info matrix.RoomInfo, actor id.UserID) access.Role {
	if !s.joined(roomID, actor) {
		return access.Member
	}
	return access.RoomRole(info, actor)
}

var ErrProtectedRoom = errors.New("room is protected")

// LiveRole refreshes the target, verified parents and actor membership from
// the homeserver before resolving authority. The warm projection may nominate
// targets, but it never authorizes a mutation while the connection is ready.
func (s *Service) LiveRole(ctx context.Context, target Target, actor id.UserID) (access.Role, error) {
	if target.ID == "" || actor == "" {
		return access.Member, nil
	}
	if !s.bot.Ready() || s.bot.Client() == nil {
		return s.Role(target, actor), nil
	}
	if protected, err := s.bot.HasProtectedMember(ctx, target.ID); err != nil {
		return access.Member, err
	} else if protected {
		return access.Member, ErrProtectedRoom
	}
	visited := make(map[id.RoomID]bool)
	var refresh func(roomID id.RoomID, depth int) error
	refresh = func(roomID id.RoomID, depth int) error {
		if roomID == "" || visited[roomID] || depth > s.MaxDepth() {
			return nil
		}
		visited[roomID] = true
		if protected, err := s.bot.HasProtectedMember(ctx, roomID); err != nil {
			return err
		} else if protected {
			return ErrProtectedRoom
		}
		if err := s.bot.RefreshRoomMetadata(ctx, roomID); err != nil {
			if !errors.Is(err, matrix.ErrEmptyRoomState) || !s.bot.RoomMetadataFresh(roomID) {
				return err
			}
		}
		if _, _, err := s.bot.RefreshMember(ctx, roomID, actor); err != nil {
			return err
		}
		info, ok := s.bot.RoomInfo(roomID)
		if !ok {
			return nil
		}
		if info.IsSpace() || len(s.VerifiedParents(roomID)) > 0 {
			for _, parent := range s.VerifiedParents(roomID) {
				if err := refresh(parent, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := refresh(target.ID, 0); err != nil {
		return access.Member, err
	}
	role := s.Role(target, actor)
	if role == access.Member && target.Kind == KindRoom && len(s.Parents(target.ID)) > 0 {
		// A channel governed by a verified parent Space derives authority from
		// that parent. Parent metadata was refreshed above recursively.
		if len(s.VerifiedParents(target.ID)) == 0 {
			return access.Member, nil
		}
	}
	return role, nil
}

// LiveRoleLocal refreshes one room's own metadata and actor membership without
// consulting parent Spaces, for room-local authority commands.
func (s *Service) LiveRoleLocal(ctx context.Context, roomID id.RoomID, actor id.UserID) (access.Role, error) {
	if roomID == "" || actor == "" {
		return access.Member, nil
	}
	if !s.bot.Ready() || s.bot.Client() == nil {
		return s.LocalRole(roomID, actor), nil
	}
	if protected, err := s.bot.HasProtectedMember(ctx, roomID); err != nil {
		return access.Member, err
	} else if protected {
		return access.Member, ErrProtectedRoom
	}
	if err := s.bot.RefreshRoomMetadata(ctx, roomID); err != nil {
		if !errors.Is(err, matrix.ErrEmptyRoomState) || !s.bot.RoomMetadataFresh(roomID) {
			return access.Member, err
		}
	}
	if _, _, err := s.bot.RefreshMember(ctx, roomID, actor); err != nil {
		return access.Member, err
	}
	return s.LocalRole(roomID, actor), nil
}

// Role resolves the fixed contextual role of actor for a target. A channel
// with declared Space parents never grants owner authority from its own power
// levels; only a verified parent Space owner qualifies.
func (s *Service) Role(target Target, actor id.UserID) access.Role {
	if actor == "" || target.ID == "" {
		return access.Member
	}
	info, ok := s.bot.RoomInfo(target.ID)
	if !ok {
		return access.Member
	}
	return s.roleFor(target.ID, info, actor, 0)
}

func (s *Service) roleFor(roomID id.RoomID, info matrix.RoomInfo, actor id.UserID, depth int) access.Role {
	if depth > s.MaxDepth() {
		return access.Member
	}
	if !info.IsSpace() && len(s.Parents(roomID)) > 0 {
		// A channel governed by a Space derives authority from verified parent
		// Spaces only. The channel's own power levels and an unverified parent
		// therefore fail closed.
		return s.parentRole(roomID, actor, depth)
	}
	best := s.localRoomRole(roomID, info, actor)
	if info.IsSpace() {
		if r := s.parentRole(roomID, actor, depth); r > best {
			best = r
		}
	}
	return best
}

func (s *Service) parentRole(roomID id.RoomID, actor id.UserID, depth int) access.Role {
	best := access.Member
	for _, parentID := range s.VerifiedParents(roomID) {
		parent, ok := s.bot.RoomInfo(parentID)
		if !ok {
			continue
		}
		if r := s.roleFor(parentID, parent, actor, depth+1); r > best {
			best = r
		}
	}
	return best
}

func (s *Service) joined(roomID id.RoomID, actor id.UserID) bool {
	if member, ok := s.bot.Member(roomID, actor); ok {
		return member.Membership == event.MembershipJoin
	}
	return false
}

// WalkItem describes one declared child encountered while walking a Space.
type WalkItem struct {
	ParentID id.RoomID
	Depth    int
	Child    Child
}

// WalkVisitor is called once for every child in a Space tree. Returning true
// descends into that child when it is a known joined sub-Space.
type WalkVisitor func(WalkItem) bool

// MaxDepth returns the configured Space tree traversal limit, falling back to
// the static configuration when no runtime setting is present.
func (s *Service) MaxDepth() int {
	maxDepth := s.bot.Settings().SpaceMaxDepth
	if maxDepth <= 0 {
		maxDepth = s.bot.Config().Matrix.SpaceMaxDepth
	}
	return maxDepth
}

// Walk traverses the declared Space hierarchy breadth-first. It visits each
// child once, bounds recursion by space_max_depth and stops on context
// cancellation. The return value is false when part of the tree could not be
// traversed due to the depth limit or cancellation.
func (s *Service) Walk(ctx context.Context, spaceID id.RoomID, visit WalkVisitor) bool {
	if spaceID == "" || visit == nil {
		return true
	}
	if s.bot.IsProtectedRoom(spaceID) {
		return true
	}
	info, ok := s.bot.RoomInfo(spaceID)
	if !ok || !info.IsSpace() {
		return true
	}
	maxDepth := s.MaxDepth()
	type queueItem struct {
		id    id.RoomID
		depth int
	}
	queue := []queueItem{{id: spaceID}}
	visited := map[id.RoomID]struct{}{spaceID: {}}
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return false
		}
		cur := queue[0]
		queue = queue[1:]
		parent, ok := s.bot.RoomInfo(cur.id)
		if !ok || parent.Membership != event.MembershipJoin || !parent.IsSpace() {
			continue
		}
		if cur.depth >= maxDepth {
			if len(parent.SpaceChildren) > 0 {
				return false
			}
			continue
		}
		for _, child := range s.Children(cur.id) {
			if _, seen := visited[child.RoomID]; seen {
				continue
			}
			visited[child.RoomID] = struct{}{}
			if visit(WalkItem{ParentID: cur.id, Depth: cur.depth + 1, Child: child}) {
				queue = append(queue, queueItem{id: child.RoomID, depth: cur.depth + 1})
			}
		}
	}
	return true
}

// Tree expands a target. A Space returns its declared subtree (including the
// root); a room returns only that room. Reciprocal links remain recorded via
// Node.Verified for private-channel and authority checks.
func (s *Service) Tree(ctx context.Context, target Target) []Node {
	if target.ID == "" || s.bot.IsProtectedRoom(target.ID) {
		return nil
	}
	info, ok := s.bot.RoomInfo(target.ID)
	if !ok {
		return nil
	}
	if target.Kind == KindRoom || !info.IsSpace() {
		return []Node{{RoomID: target.ID, Kind: KindRoom, Joined: info.Membership == event.MembershipJoin, Verified: true, Info: info}}
	}
	rootJoined := info.Membership == event.MembershipJoin
	root := Node{RoomID: target.ID, Kind: KindSpace, Joined: rootJoined, Verified: rootJoined, Info: info}
	out := []Node{root}
	s.Walk(ctx, target.ID, func(item WalkItem) bool {
		if len(out) >= 1000 {
			return false
		}
		child := item.Child
		node := Node{
			RoomID:   child.RoomID,
			Kind:     KindRoom,
			ParentID: item.ParentID,
			Order:    child.Order,
			Via:      child.Via,
			Joined:   child.Known && child.Info.Membership == event.MembershipJoin,
			Verified: child.Known && child.Reciprocal,
			Info:     child.Info,
		}
		if child.Known && child.Info.IsSpace() {
			node.Kind = KindSpace
		}
		out = append(out, node)
		return node.Kind == KindSpace && child.Known && node.Joined
	})
	return out
}

// Parent describes a Space that declares or is declared as a parent of a room.
type Parent struct {
	RoomID id.RoomID
	Via    []string
}

// Parents returns structural parent Spaces for roomID from both m.space.parent
// and cached parent m.space.child declarations, with deterministic ordering.
// It defines hierarchy and visibility, not authority; use VerifiedParents for
// permission checks.
func (s *Service) Parents(roomID id.RoomID) []Parent {
	if s.bot.IsProtectedRoom(roomID) {
		return nil
	}
	info, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return nil
	}
	viaByParent := make(map[id.RoomID][]string)
	add := func(parentID id.RoomID, via []string) {
		if parentID == "" || parentID == roomID || s.bot.IsProtectedRoom(parentID) {
			return
		}
		if parentInfo, known := s.bot.RoomInfo(parentID); known && !parentInfo.IsSpace() {
			return
		}
		viaByParent[parentID] = append(viaByParent[parentID], via...)
	}
	for parentID, ref := range info.SpaceParents {
		add(parentID, ref.Via)
	}
	for _, candidate := range s.allRooms() {
		if !candidate.IsSpace() {
			continue
		}
		ref, declared := candidate.SpaceChildren[roomID]
		if !declared {
			continue
		}
		add(candidate.RoomID, ref.Via)
	}
	ids := make([]id.RoomID, 0, len(viaByParent))
	for parentID := range viaByParent {
		ids = append(ids, parentID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]Parent, 0, len(ids))
	for _, parentID := range ids {
		out = append(out, Parent{RoomID: parentID, Via: routeServers(viaByParent[parentID], parentID)})
	}
	return out
}

// OwnsAnyKnownTarget reports whether actor is an owner of any joined Space or
// non-direct room. Direct rooms are excluded so participation in a DM can
// never bootstrap authority over that DM. It is used only to admit direct
// chats (invite and assistant).
func (s *Service) OwnsAnyKnownTarget(actor id.UserID) bool {
	if actor == "" {
		return false
	}
	seen := map[id.RoomID]struct{}{}
	for _, info := range s.allRooms() {
		if info.Membership != event.MembershipJoin || info.IsDM() {
			continue
		}
		if _, ok := seen[info.RoomID]; ok {
			continue
		}
		seen[info.RoomID] = struct{}{}
		target := Target{Kind: KindFor(info), ID: info.RoomID}
		if s.Role(target, actor) == access.Owner {
			return true
		}
	}
	return false
}

func (s *Service) allRooms() []matrix.RoomInfo {
	b := s.bot
	// RoomInfo is intentionally the only public read path into the state cache;
	// enumerate known rooms through the ids exposed by the bot.
	ids := b.RoomIDs()
	out := make([]matrix.RoomInfo, 0, len(ids))
	for _, roomID := range ids {
		if b.IsProtectedRoom(roomID) {
			continue
		}
		if info, ok := b.RoomInfo(roomID); ok {
			out = append(out, info)
		}
	}
	return out
}
