// SPDX-License-Identifier: GPL-3.0-or-later

// Package spaces provides verified Space hierarchy traversal and contextual
// role resolution. A channel with a declared parent Space is governed by that
// Space's owner, not by the channel's own power levels.
package spaces

import (
	"context"
	"sort"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

type Kind string

const (
	KindSpace Kind = "space"
	KindRoom  Kind = "room"
)

type Target struct {
	Kind Kind
	ID   id.RoomID
}

type Node struct {
	RoomID   id.RoomID
	Kind     Kind
	ParentID id.RoomID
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

// TargetFor determines whether a room is a Space or a regular channel.
func (s *Service) TargetFor(roomID id.RoomID) (Target, bool) {
	info, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return Target{}, false
	}
	if info.Kind() == pb.RoomTypeSpace {
		return Target{Kind: KindSpace, ID: roomID}, true
	}
	return Target{Kind: KindRoom, ID: roomID}, true
}

func (s *Service) IsJoinedSpace(roomID id.RoomID) bool {
	info, ok := s.bot.RoomInfo(roomID)
	return ok && info.Membership == event.MembershipJoin && info.Kind() == pb.RoomTypeSpace
}

// VerifiedParents returns parents that both declare the child and are declared
// by the child with a via address. This reciprocal check prevents an unrelated
// Space from claiming a private room.
func (s *Service) VerifiedParents(roomID id.RoomID) []id.RoomID {
	child, ok := s.bot.RoomInfo(roomID)
	if !ok || len(child.SpaceParents) == 0 {
		return nil
	}
	parents := make([]id.RoomID, 0)
	for parentID, childParent := range child.SpaceParents {
		if len(childParent.Via) == 0 {
			continue
		}
		parent, ok := s.bot.RoomInfo(parentID)
		if !ok || parent.Membership != event.MembershipJoin || parent.Kind() != pb.RoomTypeSpace {
			continue
		}
		childRef, exists := parent.SpaceChildren[roomID]
		if !exists || len(childRef.Via) == 0 {
			continue
		}
		parents = append(parents, parentID)
	}
	sort.Slice(parents, func(i, j int) bool { return parents[i] < parents[j] })
	return parents
}

func (s *Service) isReciprocal(roomID, parentID id.RoomID) bool {
	child, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return false
	}
	if _, ok := child.SpaceParents[parentID]; !ok {
		return false
	}
	parent, ok := s.bot.RoomInfo(parentID)
	if !ok || parent.Membership != event.MembershipJoin {
		return false
	}
	_, ok = parent.SpaceChildren[roomID]
	return ok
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
	if depth > 32 {
		return access.Member
	}
	if info.Kind() != pb.RoomTypeSpace && s.hasDeclaredParent(roomID, info) {
		// A channel governed by a Space derives authority from verified parent
		// Spaces only. The channel's own power levels and an unverified parent
		// therefore fail closed.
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
	best := access.Member
	if s.joined(roomID, actor) {
		best = access.RoomRole(info, actor)
	}
	if info.Kind() == pb.RoomTypeSpace {
		for _, parentID := range s.VerifiedParents(roomID) {
			parent, ok := s.bot.RoomInfo(parentID)
			if !ok {
				continue
			}
			if r := s.roleFor(parentID, parent, actor, depth+1); r > best {
				best = r
			}
		}
	}
	return best
}

func (s *Service) hasDeclaredParent(roomID id.RoomID, info matrix.RoomInfo) bool {
	if len(info.SpaceParents) > 0 {
		return true
	}
	for _, candidate := range s.allRooms() {
		if candidate.Kind() != pb.RoomTypeSpace || candidate.Membership != event.MembershipJoin {
			continue
		}
		if _, ok := candidate.SpaceChildren[roomID]; ok {
			return true
		}
	}
	return false
}

func (s *Service) joined(roomID id.RoomID, actor id.UserID) bool {
	if member, ok := s.bot.Member(roomID, actor); ok {
		return member.Membership == event.MembershipJoin
	}
	return false
}

// Tree expands a target. A Space returns its verified subtree (including the
// root); a room returns only that room.
func (s *Service) Tree(ctx context.Context, target Target) []Node {
	if target.ID == "" {
		return nil
	}
	info, ok := s.bot.RoomInfo(target.ID)
	if !ok {
		return nil
	}
	if target.Kind == KindRoom || info.Kind() != pb.RoomTypeSpace {
		return []Node{{RoomID: target.ID, Kind: KindRoom, Joined: info.Membership == event.MembershipJoin, Verified: true, Info: info}}
	}
	maxDepth := s.bot.Settings().SpaceMaxDepth
	if maxDepth <= 0 {
		maxDepth = s.bot.Config().Matrix.SpaceMaxDepth
	}
	type queueItem struct {
		id    id.RoomID
		depth int
		info  matrix.RoomInfo
	}
	rootJoined := info.Membership == event.MembershipJoin
	root := Node{RoomID: target.ID, Kind: KindSpace, Joined: rootJoined, Verified: rootJoined, Info: info}
	out := []Node{root}
	queue := []queueItem{{id: target.ID, depth: 0, info: info}}
	visited := map[id.RoomID]struct{}{target.ID: {}}
	for len(queue) > 0 && len(out) < 1000 {
		if ctx.Err() != nil {
			break
		}
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxDepth {
			continue
		}
		children := make([]id.RoomID, 0, len(cur.info.SpaceChildren))
		for childID := range cur.info.SpaceChildren {
			children = append(children, childID)
		}
		sort.Slice(children, func(i, j int) bool { return children[i] < children[j] })
		for _, childID := range children {
			if _, seen := visited[childID]; seen {
				continue
			}
			visited[childID] = struct{}{}
			ref := cur.info.SpaceChildren[childID]
			via := append([]string(nil), ref.Via...)
			if len(via) == 0 {
				via = []string{serverName(childID)}
			}
			childInfo, known := s.bot.RoomInfo(childID)
			node := Node{
				RoomID:   childID,
				Kind:     KindRoom,
				ParentID: cur.id,
				Via:      via,
				Joined:   known && childInfo.Membership == event.MembershipJoin,
				Verified: known && s.isReciprocal(childID, cur.id),
				Info:     childInfo,
			}
			if known && childInfo.Kind() == pb.RoomTypeSpace {
				node.Kind = KindSpace
			}
			out = append(out, node)
			if node.Kind == KindSpace && known && node.Joined && node.Verified {
				queue = append(queue, queueItem{id: childID, depth: cur.depth + 1, info: childInfo})
			}
		}
	}
	return out
}

// CanManage reports whether actor holds at least required on target.
func (s *Service) CanManage(target Target, actor id.UserID, required access.Role) (access.Role, bool) {
	role := s.Role(target, actor)
	return role, role.AtLeast(required)
}

// OwnsAnyKnownTarget reports whether actor is an owner of any Space or room
// Butler is already joined to. It is used only to admit a direct-chat invite.
func (s *Service) OwnsAnyKnownTarget(actor id.UserID) bool {
	if actor == "" {
		return false
	}
	seen := map[id.RoomID]struct{}{}
	for _, info := range s.allRooms() {
		if info.Membership != event.MembershipJoin {
			continue
		}
		if _, ok := seen[info.RoomID]; ok {
			continue
		}
		seen[info.RoomID] = struct{}{}
		target := Target{Kind: KindRoom, ID: info.RoomID}
		if info.Kind() == pb.RoomTypeSpace {
			target.Kind = KindSpace
		}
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
		if info, ok := b.RoomInfo(roomID); ok {
			out = append(out, info)
		}
	}
	return out
}

// KnownTargetsFor lists bot-joined Spaces the actor owns. The command
// framework may use it to offer choices in a direct chat.
func (s *Service) OwnedSpaces(actor id.UserID) []matrix.RoomInfo {
	out := make([]matrix.RoomInfo, 0)
	for _, info := range s.allRooms() {
		if info.Kind() != pb.RoomTypeSpace || info.Membership != event.MembershipJoin {
			continue
		}
		if s.Role(Target{Kind: KindSpace, ID: info.RoomID}, actor) == access.Owner {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
}

func serverName(idLike any) string {
	s := ""
	switch v := idLike.(type) {
	case id.RoomID:
		s = string(v)
	case string:
		s = v
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return s[i+1:]
		}
	}
	return ""
}
