// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/pb"
)

// CallRoomType is the MSC3417 creation content type for MatrixRTC call rooms.
const CallRoomType = "org.matrix.msc3417.call"

// OwnerPowerLevel is the Matrix power level for room owners.
const OwnerPowerLevel = 100

// ResolveRoom resolves a complete room ID (with or without a homeserver part)
// or #alias:server reference.
func (b *Bot) ResolveRoom(ctx context.Context, raw string) (id.RoomID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty target")
	}
	identifier, ok := matrixid.Parse(raw)
	if !ok {
		switch raw[0] {
		case '#':
			return "", fmt.Errorf("invalid room alias %q: use #alias:server", raw)
		case '!':
			return "", fmt.Errorf("invalid room ID %q: use !id or !id:server", raw)
		default:
			return "", fmt.Errorf("expected a room/Space ID or #alias:server, got %q", raw)
		}
	}
	switch identifier.Kind {
	case matrixid.KindRoomAlias:
		cli := b.Client()
		if cli == nil {
			return "", errors.New("matrix client is not connected")
		}
		resolveCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		resp, err := cli.ResolveAlias(resolveCtx, id.RoomAlias(identifier.Raw))
		if err != nil {
			return "", fmt.Errorf("resolve alias %s: %w", identifier.Raw, err)
		}
		if resp == nil || resp.RoomID == "" {
			return "", fmt.Errorf("alias %s did not resolve", identifier.Raw)
		}
		return resp.RoomID, nil
	case matrixid.KindRoomID:
		return id.RoomID(identifier.Raw), nil
	default:
		return "", fmt.Errorf("expected a room/Space ID or #alias:server, got %q", raw)
	}
}

// RoomStateSpec is one initial state event supplied when creating a room.
type RoomStateSpec struct {
	Type     string
	StateKey string
	Content  map[string]any
}

// CreateRoomRequest describes a room Butler creates and joins immediately.
type CreateRoomRequest struct {
	Name           string
	Topic          string
	RoomType       string
	JoinRule       event.JoinRule
	AllowedRoomIDs []id.RoomID
	Owner          id.UserID
	InitialState   []RoomStateSpec
}

// CreateRoom creates a room with atomic initial state and power levels. Butler
// is the Matrix creator and therefore has implicit owner power. The creator is
// deliberately omitted from the power-level users map (required by current
// room versions); Owner, when supplied and different from Butler, receives
// explicit owner power so they can administer the room.
func (b *Bot) CreateRoom(ctx context.Context, req CreateRoomRequest) (id.RoomID, error) {
	cli := b.Client()
	if cli == nil {
		return "", errors.New("matrix client is not connected")
	}
	if strings.TrimSpace(req.Name) == "" {
		return "", errors.New("room name is required")
	}
	joinRule := req.JoinRule
	if joinRule == "" {
		joinRule = event.JoinRuleInvite
	}

	levels := &event.PowerLevelsEventContent{
		Users: map[id.UserID]int{},
	}
	// Room version 12+ rejects creator user IDs in m.room.power_levels.users;
	// the creator already has implicit full power. Never list Butler there.
	if req.Owner != "" && req.Owner != b.UserID() {
		levels.Users[req.Owner] = OwnerPowerLevel
	}
	fifty := 50
	levels.UsersDefault = 0
	levels.EventsDefault = 0
	levels.StateDefaultPtr = &fifty
	levels.InvitePtr = &fifty
	levels.KickPtr = &fifty
	levels.BanPtr = &fifty
	levels.RedactPtr = &fifty
	levels.Notifications = &event.NotificationPowerLevels{RoomPtr: &fifty}

	create := &mautrix.ReqCreateRoom{
		Visibility:         "private",
		Name:               req.Name,
		Topic:              req.Topic,
		Preset:             "private_chat",
		PowerLevelOverride: levels,
	}
	if req.RoomType != "" {
		create.CreationContent = map[string]any{"type": req.RoomType}
	}

	initial := make([]*event.Event, 0, 1+len(req.InitialState))
	initial = append(initial, stateEvent(event.StateJoinRules, "", joinRulesContent(joinRule, req.AllowedRoomIDs)))
	for _, state := range req.InitialState {
		if strings.TrimSpace(state.Type) == "" {
			continue
		}
		typ := event.Type{Type: state.Type, Class: event.StateEventType}
		initial = append(initial, stateEvent(typ, state.StateKey, state.Content))
	}
	create.InitialState = initial

	resp, err := cli.CreateRoom(ctx, create)
	if err != nil {
		return "", err
	}
	if resp == nil || resp.RoomID == "" {
		return "", errors.New("homeserver returned an empty room ID")
	}
	roomID := resp.RoomID
	roomType := pb.RoomTypeRoom
	switch req.RoomType {
	case CallRoomType:
		roomType = pb.RoomTypeCall
	case string(event.RoomTypeSpace):
		roomType = pb.RoomTypeSpace
	}
	joinRulesStruct := JoinRules{Rule: joinRule}
	if joinRule == event.JoinRuleRestricted {
		joinRulesStruct.Allows = append([]id.RoomID(nil), req.AllowedRoomIDs...)
	}
	b.mutateRoom(roomID, func(info *RoomInfo) {
		info.Name = req.Name
		info.Topic = req.Topic
		info.Type = roomType
		info.JoinRules = joinRulesStruct
		info.PowerLevels = levels.Clone()
		info.Creator = b.UserID()
		info.Membership = event.MembershipJoin
		info.JoinSource = "created"
		info.BlockedReason = ""
	})

	if err := b.hydrateRoomState(ctx, roomID); err != nil {
		b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to hydrate newly created room state")
		b.mutateRoom(roomID, func(info *RoomInfo) {
			info.Membership = event.MembershipJoin
			info.BlockedReason = ""
		})
	}
	return roomID, nil
}

func eventContent(typ event.Type, content map[string]any) event.Content {
	raw, _ := json.Marshal(content)
	body := event.Content{Raw: content, VeryRaw: raw}
	_ = body.ParseRaw(typ)
	return body
}

func stateEvent(typ event.Type, stateKey string, content map[string]any) *event.Event {
	if typ.Class == 0 {
		typ.Class = event.StateEventType
	}
	key := stateKey
	return &event.Event{Type: typ, StateKey: &key, Content: eventContent(typ, content)}
}

func joinRulesContent(rule event.JoinRule, allowed []id.RoomID) map[string]any {
	content := map[string]any{"join_rule": string(rule)}
	if rule != event.JoinRuleRestricted {
		return content
	}
	entries := make([]map[string]any, 0, len(allowed))
	for _, roomID := range allowed {
		if roomID == "" {
			continue
		}
		entries = append(entries, map[string]any{
			"type":    string(event.JoinRuleAllowRoomMembership),
			"room_id": string(roomID),
		})
	}
	if len(entries) > 0 {
		content["allow"] = entries
	}
	return content
}

// SetRoomJoinRule updates the room join rule and keeps the cache in sync.
func (b *Bot) SetRoomJoinRule(ctx context.Context, roomID id.RoomID, rule event.JoinRule, allowed []id.RoomID) error {
	if roomID == "" || rule == "" {
		return errors.New("room and join rule are required")
	}
	return b.sendAndApplyState(ctx, roomID, event.StateJoinRules, "", joinRulesContent(rule, allowed))
}

// KickUser removes one user (joined or invited) from a room and updates the
// local membership cache after the homeserver accepts the change.
func (b *Bot) KickUser(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if roomID == "" || userID == "" {
		return errors.New("room and user are required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	kickCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := cli.KickUser(kickCtx, roomID, &mautrix.ReqKickUser{UserID: userID, Reason: reason}); err != nil {
		return err
	}
	b.applyLocalMembership(ctx, roomID, userID, event.MembershipLeave)
	return nil
}

// applyLocalMembership folds a successful membership action into the room
// cache and publishes the corresponding normalised event.
func (b *Bot) applyLocalMembership(ctx context.Context, roomID id.RoomID, userID id.UserID, membership event.Membership) {
	key := string(userID)
	content := eventContent(event.StateMember, map[string]any{"membership": string(membership)})
	evt := &event.Event{
		RoomID: roomID, Sender: b.UserID(), StateKey: &key, Type: event.StateMember,
		Timestamp: time.Now().UnixMilli(), Content: content,
	}
	b.applyStateGuarded(evt)
	b.updateStateStore(ctx, evt)
	b.publishStateEvent(ctx, evt)
}

// AddSpaceChild creates a reciprocal parent/child link so the room appears in
// the Space and can be verified by Space-governed features. If the child link
// fails after the parent link succeeded, the parent link is rolled back.
func (b *Bot) AddSpaceChild(ctx context.Context, parentID, childID id.RoomID) error {
	return b.AddOrderedSpaceChild(ctx, parentID, childID, "")
}

// AddOrderedSpaceChild creates a reciprocal parent/child link and, when order
// is non-empty, records the lexicographic display order on the parent's child
// reference. Re-applying the call updates the order without unlinking.
func (b *Bot) AddOrderedSpaceChild(ctx context.Context, parentID, childID id.RoomID, order string) error {
	if parentID == "" || childID == "" {
		return errors.New("parent and child room IDs are required")
	}
	via := matrixid.UniqueServerNames([]string{
		matrixid.ServerName(string(childID)),
		matrixid.ServerName(string(parentID)),
	})
	if b.cfg != nil && b.cfg.Matrix.ServerName != "" {
		via = matrixid.UniqueServerNames(append(via, b.cfg.Matrix.ServerName))
	}
	if len(via) == 0 {
		return errors.New("cannot determine homeserver for Space link via")
	}
	parentContent := map[string]any{"via": via, "canonical": false}
	if err := b.sendAndApplyState(ctx, childID, event.StateSpaceParent, string(parentID), parentContent); err != nil {
		return err
	}
	childContent := map[string]any{"via": via}
	if order != "" {
		childContent["order"] = order
	}
	if err := b.sendAndApplyState(ctx, parentID, event.StateSpaceChild, string(childID), childContent); err != nil {
		_ = b.sendAndApplyState(ctx, childID, event.StateSpaceParent, string(parentID), map[string]any{})
		return err
	}
	return nil
}

// RemoveSpaceLink removes both sides of a parent/child Space link. It is
// idempotent and attempts both events even if one fails.
func (b *Bot) RemoveSpaceLink(ctx context.Context, parentID, childID id.RoomID) error {
	if parentID == "" || childID == "" {
		return errors.New("parent and child room IDs are required")
	}
	var errs []error
	if err := b.RemoveSpaceChild(ctx, parentID, childID); err != nil {
		errs = append(errs, fmt.Errorf("remove m.space.child: %w", err))
	}
	if err := b.RemoveSpaceParent(ctx, childID, parentID); err != nil {
		errs = append(errs, fmt.Errorf("remove m.space.parent: %w", err))
	}
	return errors.Join(errs...)
}

// SetRoomStateContent sends a state event and immediately folds it into the
// disposable projection. It is used for feature-owned room-state markers.
func (b *Bot) SetRoomStateContent(ctx context.Context, roomID id.RoomID, eventType, stateKey string, content map[string]any) error {
	if strings.TrimSpace(eventType) == "" {
		return errors.New("state event type is required")
	}
	return b.sendAndApplyState(ctx, roomID, event.Type{Type: eventType, Class: event.StateEventType}, stateKey, content)
}

// StateEventContent fetches one single state event content for a room.
func (b *Bot) StateEventContent(ctx context.Context, roomID id.RoomID, eventType, stateKey string) (map[string]any, bool, error) {
	if roomID == "" || strings.TrimSpace(eventType) == "" {
		return nil, false, errors.New("room and state event type are required")
	}
	cli := b.Client()
	if cli == nil {
		return nil, false, errors.New("matrix client is not connected")
	}
	var content map[string]any
	err := cli.StateEvent(ctx, roomID, event.Type{Type: eventType, Class: event.StateEventType}, stateKey, &content)
	if err != nil {
		if errors.Is(err, mautrix.MNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return content, true, nil
}

func (b *Bot) sendAndApplyState(ctx context.Context, roomID id.RoomID, eventType event.Type, stateKey string, content map[string]any) error {
	if roomID == "" {
		return errors.New("room is required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := cli.SendStateEvent(sendCtx, roomID, eventType, stateKey, content)
	if err != nil {
		return err
	}
	if eventType.Class == 0 {
		eventType.Class = event.StateEventType
	}
	eventID := id.EventID("")
	if resp != nil {
		eventID = resp.EventID
	}
	key := stateKey
	evt := &event.Event{
		ID: eventID, RoomID: roomID, Sender: b.UserID(), StateKey: &key,
		Type: eventType, Timestamp: time.Now().UnixMilli(), Content: eventContent(eventType, content),
	}
	b.applyStateGuarded(evt)
	b.updateStateStore(ctx, evt)
	b.publishStateEvent(ctx, evt)
	return nil
}

func (b *Bot) updateStateStore(ctx context.Context, evt *event.Event) {
	if b.service == nil || evt == nil || evt.StateKey == nil {
		return
	}
	as := b.service.AppService()
	if as == nil || as.StateStore == nil {
		return
	}
	mautrix.UpdateStateStore(ctx, as.StateStore, evt)
}
