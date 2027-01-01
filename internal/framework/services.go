// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

var (
	// ErrProtectedRoom is returned for every feature-facing operation on a
	// room containing a protected account. Such rooms are never manageable.
	ErrProtectedRoom = errors.New("this room is reserved for server administration and unavailable to Butler")
	// ErrProtectedUser is returned when a target or recipient is a sealed
	// protected account.
	ErrProtectedUser = errors.New("this account is protected and unavailable to Butler")
)

// RoomsAPI exposes read-only room state and bounded refresh operations.
// Features never receive the Matrix client or transport bot.
type RoomsAPI struct {
	bot *matrix.Bot
}

// Protected reports whether a room is sealed by a protected account. It is
// exposed only so callers can give an actionable refusal; the room itself is
// invisible through every other method and action.
func (r *RoomsAPI) Protected(roomID id.RoomID) bool { return r.bot.IsProtectedRoom(roomID) }

// HasProtectedMember verifies protected-account membership, including rooms
// Butler has not joined. Errors mean membership is unknown and callers must
// fail closed.
func (r *RoomsAPI) HasProtectedMember(ctx context.Context, roomID id.RoomID) (bool, error) {
	return r.bot.HasProtectedMember(ctx, roomID)
}

func (r *RoomsAPI) IDs() []id.RoomID {
	all := r.bot.RoomIDs()
	out := all[:0]
	for _, roomID := range all {
		if !r.Protected(roomID) {
			out = append(out, roomID)
		}
	}
	return out
}

func (r *RoomsAPI) Info(roomID id.RoomID) (RoomInfo, bool) {
	if r.Protected(roomID) {
		return RoomInfo{}, false
	}
	return r.bot.RoomInfo(roomID)
}

func (r *RoomsAPI) JoinedMembers(roomID id.RoomID) []id.UserID {
	if r.Protected(roomID) {
		return nil
	}
	return r.bot.JoinedMembers(roomID)
}

// Members returns a copy of the cached membership states for a room.
func (r *RoomsAPI) Members(roomID id.RoomID) map[id.UserID]MemberState {
	if r.Protected(roomID) {
		return nil
	}
	return r.bot.Members(roomID)
}

func (r *RoomsAPI) Member(roomID id.RoomID, userID id.UserID) (MemberState, bool) {
	if r.Protected(roomID) {
		return MemberState{}, false
	}
	return r.bot.Member(roomID, userID)
}

func (r *RoomsAPI) ActiveCallMembers(roomID id.RoomID, now time.Time) map[id.UserID]CallMember {
	if r.Protected(roomID) {
		return nil
	}
	return r.bot.ActiveCallMembers(roomID, now)
}

func (r *RoomsAPI) Fresh(roomID id.RoomID) bool {
	return !r.Protected(roomID) && r.bot.RoomMetadataFresh(roomID)
}

func (r *RoomsAPI) RefreshMetadata(ctx context.Context, roomID id.RoomID) error {
	if r.Protected(roomID) {
		return ErrProtectedRoom
	}
	return r.bot.RefreshRoomMetadata(ctx, roomID)
}

func (r *RoomsAPI) RefreshState(ctx context.Context, roomID id.RoomID, source string) error {
	if r.Protected(roomID) {
		return ErrProtectedRoom
	}
	return r.bot.RefreshRoomState(ctx, roomID, source)
}

func (r *RoomsAPI) RefreshMember(ctx context.Context, roomID id.RoomID, userID id.UserID) (MemberState, bool, error) {
	if r.Protected(roomID) {
		return MemberState{}, false, ErrProtectedRoom
	}
	return r.bot.RefreshMember(ctx, roomID, userID)
}

func (r *RoomsAPI) Quarantined(roomID id.RoomID) bool {
	return !r.Protected(roomID) && r.bot.IsQuarantined(roomID)
}

// ResolveRoom resolves a complete room ID or room alias to a room ID.
func (r *RoomsAPI) ResolveRoom(ctx context.Context, raw string) (id.RoomID, error) {
	roomID, err := r.bot.ResolveRoom(ctx, raw)
	if err != nil {
		return "", err
	}
	if r.Protected(roomID) {
		return "", ErrProtectedRoom
	}
	return roomID, nil
}

// StateEvent reads one state event content from the homeserver.
func (r *RoomsAPI) StateEvent(ctx context.Context, roomID id.RoomID, eventType, stateKey string) (map[string]any, bool, error) {
	if r.Protected(roomID) {
		return nil, false, ErrProtectedRoom
	}
	return r.bot.StateEventContent(ctx, roomID, eventType, stateKey)
}

// HierarchyRoom is the framework view of a Matrix /hierarchy room chunk.
type HierarchyRoom struct {
	RoomID           id.RoomID
	Name             string
	Topic            string
	CanonicalAlias   id.RoomAlias
	JoinRule         event.JoinRule
	AllowedRoomIDs   []id.RoomID
	RoomType         string
	NumJoinedMembers int
	Order            string
}

// Hierarchy fetches a bounded, paginated child-room list. Callers treat
// failures as best-effort metadata unavailability.
func (r *RoomsAPI) Hierarchy(ctx context.Context, roomID id.RoomID, maxDepth int) ([]HierarchyRoom, error) {
	if r.Protected(roomID) {
		return nil, ErrProtectedRoom
	}
	cli := r.bot.Client()
	if cli == nil {
		return nil, nil
	}
	depthLimit := maxDepth
	if depthLimit < 1 {
		depthLimit = 1
	}
	from := ""
	chunks := make([]*mautrix.ChildRoomsChunk, 0)
	var clientErr error
	for page := 0; page < 20; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := cli.Hierarchy(ctx, roomID, &mautrix.ReqHierarchy{Limit: 200, MaxDepth: &depthLimit, From: from})
		if err != nil {
			clientErr = err
			break
		}
		if resp == nil {
			break
		}
		for _, chunk := range resp.Rooms {
			if chunk != nil && chunk.RoomID != "" && !r.Protected(id.RoomID(chunk.RoomID)) {
				chunks = append(chunks, chunk)
			}
		}
		from = resp.NextBatch
		if from == "" {
			break
		}
	}
	orders := hierarchyChildOrders(chunks, roomID)
	out := make([]HierarchyRoom, 0, len(chunks))
	for _, chunk := range chunks {
		if chunk.RoomID == roomID {
			continue
		}
		allowed := make([]id.RoomID, 0, len(chunk.AllowedRoomIDs))
		for _, allowedRoom := range chunk.AllowedRoomIDs {
			if r.Protected(id.RoomID(allowedRoom)) {
				continue
			}
			allowed = append(allowed, id.RoomID(allowedRoom))
		}
		roomType := RoomTypeRoom
		if chunk.RoomType == event.RoomTypeSpace {
			roomType = RoomTypeSpace
		}
		out = append(out, HierarchyRoom{
			RoomID:           id.RoomID(chunk.RoomID),
			Name:             chunk.Name,
			Topic:            chunk.Topic,
			CanonicalAlias:   id.RoomAlias(chunk.CanonicalAlias),
			JoinRule:         chunk.JoinRule,
			AllowedRoomIDs:   allowed,
			RoomType:         roomType,
			NumJoinedMembers: chunk.NumJoinedMembers,
			Order:            orders[id.RoomID(chunk.RoomID)],
		})
	}
	return out, clientErr
}

func hierarchyChildOrders(chunks []*mautrix.ChildRoomsChunk, parentID id.RoomID) map[id.RoomID]string {
	orders := make(map[id.RoomID]string)
	for _, chunk := range chunks {
		if chunk == nil || chunk.RoomID != parentID {
			continue
		}
		for _, evt := range chunk.ChildrenState {
			if evt == nil || evt.StateKey == nil || evt.Type.Type != event.StateSpaceChild.Type {
				continue
			}
			childID := id.RoomID(*evt.StateKey)
			if childID == "" {
				continue
			}
			if order, ok := evt.Content.Raw["order"].(string); ok && order != "" {
				orders[childID] = order
			}
		}
	}
	return orders
}

// SpaceAPI exposes verified Space hierarchy queries.
type SpaceAPI struct {
	service *spaces.Service
}

func (s *SpaceAPI) Children(parentID id.RoomID) []Child { return s.service.Children(parentID) }

func (s *SpaceAPI) Child(parentID, childID id.RoomID) (Child, bool) {
	return s.service.Child(parentID, childID)
}

func (s *SpaceAPI) Parents(roomID id.RoomID) []spaces.Parent { return s.service.Parents(roomID) }

func (s *SpaceAPI) VerifiedParents(roomID id.RoomID) []id.RoomID {
	return s.service.VerifiedParents(roomID)
}

func (s *SpaceAPI) Tree(ctx context.Context, kind Kind, roomID id.RoomID) []Node {
	return s.service.Tree(ctx, spaces.Target{Kind: kind, ID: roomID})
}

func (s *SpaceAPI) Walk(ctx context.Context, spaceID id.RoomID, visit func(WalkItem) bool) bool {
	return s.service.Walk(ctx, spaceID, visit)
}

func (s *SpaceAPI) MaxDepth() int { return s.service.MaxDepth() }

// JoinRequest describes a rate-limited outbox join request.
type JoinRequest struct {
	RoomID    id.RoomID
	Via       []string
	Reason    string
	Source    string
	OnFailure func(error)
}

// RoomStateEvent is one initial room state event supplied at creation time.
type RoomStateEvent struct {
	Type     string
	StateKey string
	Content  map[string]any
}

// RoomCreateRequest describes a room created through the framework. The
// framework sets Butler and Owner to owner power and keeps Butler joined so
// the creating feature can manage and clean up the room.
type RoomCreateRequest struct {
	Name           string
	Topic          string
	RoomType       string
	JoinRule       event.JoinRule
	AllowedRoomIDs []id.RoomID
	Owner          id.UserID
	InitialState   []RoomStateEvent
}

// ActionsAPI owns mutating Matrix operations. Features request intent here;
// the adapter applies transport rules, queueing and outbox delivery.
type ActionsAPI struct {
	bot *matrix.Bot
}

// CreateRoom creates a room with framework-enforced creator power levels and
// hydrates its state into the shared cache.
func (a *ActionsAPI) CreateRoom(ctx context.Context, req RoomCreateRequest) (id.RoomID, error) {
	if a.bot.IsProtectedUser(req.Owner) {
		return "", ErrProtectedUser
	}
	for _, roomID := range req.AllowedRoomIDs {
		if a.bot.IsProtectedRoom(roomID) {
			return "", ErrProtectedRoom
		}
	}
	initial := make([]matrix.RoomStateSpec, 0, len(req.InitialState))
	for _, state := range req.InitialState {
		initial = append(initial, matrix.RoomStateSpec{
			Type: state.Type, StateKey: state.StateKey, Content: state.Content,
		})
	}
	return a.bot.CreateRoom(ctx, matrix.CreateRoomRequest{
		Name: req.Name, Topic: req.Topic, RoomType: req.RoomType,
		JoinRule: req.JoinRule, AllowedRoomIDs: append([]id.RoomID(nil), req.AllowedRoomIDs...),
		Owner: req.Owner, InitialState: initial,
	})
}

// SetRoomJoinRule updates a room's join rule and routing cache.
func (a *ActionsAPI) SetRoomJoinRule(ctx context.Context, roomID id.RoomID, rule event.JoinRule, allowed ...id.RoomID) error {
	if a.deny(append([]id.RoomID{roomID}, allowed...)...) {
		return ErrProtectedRoom
	}
	return a.bot.SetRoomJoinRule(ctx, roomID, rule, allowed)
}

// KickUser removes a joined or invited user from a room.
func (a *ActionsAPI) KickUser(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if a.deny(roomID) {
		return ErrProtectedRoom
	}
	if a.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	return a.bot.KickUser(ctx, roomID, userID, reason)
}

// SetRoomState writes one state event into a room Butler can manage. It is
// protected by the same sealing checks as every other mutation.
func (a *ActionsAPI) SetRoomState(ctx context.Context, roomID id.RoomID, eventType, stateKey string, content map[string]any) error {
	if a.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	if protected, err := a.bot.HasProtectedMember(ctx, roomID); err != nil {
		return err
	} else if protected {
		return ErrProtectedRoom
	}
	return a.bot.SetRoomStateContent(ctx, roomID, eventType, stateKey, content)
}

// AddSpaceChild adds a reciprocal parent/child Space link.
func (a *ActionsAPI) AddSpaceChild(ctx context.Context, parentID, childID id.RoomID) error {
	if a.deny(parentID, childID) {
		return ErrProtectedRoom
	}
	return a.bot.AddSpaceChild(ctx, parentID, childID)
}

// AddOrderedSpaceChild adds a reciprocal parent/child Space link with an
// explicit lexicographic order value. Applying it again updates the order.
func (a *ActionsAPI) AddOrderedSpaceChild(ctx context.Context, parentID, childID id.RoomID, order string) error {
	if a.deny(parentID, childID) {
		return ErrProtectedRoom
	}
	return a.bot.AddOrderedSpaceChild(ctx, parentID, childID, order)
}

// RemoveSpaceLink removes both sides of a parent/child Space link.
func (a *ActionsAPI) RemoveSpaceLink(ctx context.Context, parentID, childID id.RoomID) error {
	if a.deny(parentID, childID) {
		return ErrProtectedRoom
	}
	return a.bot.RemoveSpaceLink(ctx, parentID, childID)
}

func (a *ActionsAPI) EnqueueJoin(req JoinRequest) bool {
	if a.deny(req.RoomID) {
		return false
	}
	return a.bot.EnqueueJoin(matrix.JoinRequest{
		RoomID: req.RoomID, Via: append([]string(nil), req.Via...),
		Reason: req.Reason, Source: req.Source, OnFailure: req.OnFailure,
	})
}

func (a *ActionsAPI) Leave(ctx context.Context, roomID id.RoomID, reason string) error {
	if a.deny(roomID) {
		return ErrProtectedRoom
	}
	return a.bot.LeaveRoom(ctx, roomID, reason)
}

func (a *ActionsAPI) Invite(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if a.deny(roomID) {
		return ErrProtectedRoom
	}
	if userID == "" || a.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	return a.bot.InviteUser(ctx, roomID, userID, reason)
}

func (a *ActionsAPI) RemoveSpaceChild(ctx context.Context, parentID, childID id.RoomID) error {
	if a.deny(parentID, childID) {
		return ErrProtectedRoom
	}
	return a.bot.RemoveSpaceChild(ctx, parentID, childID)
}

func (a *ActionsAPI) deny(roomIDs ...id.RoomID) bool {
	for _, roomID := range roomIDs {
		if a.bot.IsProtectedRoom(roomID) {
			return true
		}
	}
	return false
}

// MembersAPI wraps local membership and Tuwunel admin capabilities. All
// operations are expected to be called from bounded feature workers or command
// handlers, never from unbounded event callbacks.
type MembersAPI struct {
	bot    *matrix.Bot
	forced *forcedjoin.Service
}

func (m *MembersAPI) ForcedJoinAvailable(ctx context.Context) (bool, error) {
	return m.forced.Availability(ctx)
}

func (m *MembersAPI) InvalidateForcedJoin() { m.forced.Invalidate() }

func (m *MembersAPI) JoinLocalUser(ctx context.Context, roomID id.RoomID, userID id.UserID, via ...string) error {
	if m.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	if userID == "" || m.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	return m.forced.JoinLocalUser(ctx, roomID, userID, via...)
}

func (m *MembersAPI) MakeRoomAdmin(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	if m.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	if userID == "" || m.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	return m.forced.MakeRoomAdmin(ctx, roomID, userID)
}

func (m *MembersAPI) RoomExists(ctx context.Context, roomID id.RoomID) (bool, error) {
	if m.bot.IsProtectedRoom(roomID) {
		return false, ErrProtectedRoom
	}
	return m.forced.RoomExists(ctx, roomID)
}

func (m *MembersAPI) IsCapabilityError(err error) bool { return forcedjoin.IsCapabilityError(err) }

func (m *MembersAPI) IsNotServerAdmin(err error) bool {
	return errors.Is(err, forcedjoin.ErrNotServerAdmin)
}

// Sameness helpers re-exported for feature logic.
func CanSendEvent(info RoomInfo, actor id.UserID, typ event.Type) bool {
	return access.CanSendEvent(info, actor, typ)
}

func IsRoomUnresolvableError(err error) bool { return matrix.IsRoomUnresolvableError(err) }
func IsHydrationBlocked(info RoomInfo) bool  { return matrix.IsHydrationBlocked(info) }

func JoinRuleStateFromRoomInfo(info RoomInfo) JoinRuleState {
	return spaces.JoinRuleStateFromRoomInfo(info)
}

func RequiresReciprocal(info RoomInfo) bool { return spaces.RequiresReciprocal(info) }
func JoinableRule(rule event.JoinRule) bool { return spaces.JoinableRule(rule) }

func PubliclyJoinable(roomID id.RoomID, resolve func(id.RoomID) (JoinRuleState, bool)) bool {
	return spaces.PubliclyJoinable(roomID, resolve)
}

func ServerName(mxid string) string { return string(matrixid.ServerName(mxid)) }

func NormalizeUserID(raw, server string) (id.UserID, bool) {
	return matrixid.NormalizeUserID(raw, matrixid.ServerName(server))
}
