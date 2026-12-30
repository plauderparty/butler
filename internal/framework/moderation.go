// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
)

// ModerationAction identifies an operation that has its own Matrix power-level
// threshold. Kick, ban and redaction are deliberately not collapsed into one
// "moderator" check.
type ModerationAction string

const (
	ModerationKick   ModerationAction = "kick"
	ModerationBan    ModerationAction = "ban"
	ModerationUnban  ModerationAction = "unban"
	ModerationRedact ModerationAction = "redact"
)

// ModerationPolicy is an explicit Space or standalone-room moderation intent.
// It is not a cache of Matrix state: Matrix supplies the current hierarchy and
// membership whenever the policy is applied.
type ModerationPolicy struct {
	ID            string           `json:"id"`
	ScopeKind     Kind             `json:"scope_kind"`
	ScopeID       id.RoomID        `json:"scope_id"`
	UserID        id.UserID        `json:"user_id"`
	Actor         id.UserID        `json:"actor"`
	Reason        string           `json:"reason,omitempty"`
	Source        string           `json:"source"`
	SourceEventID string           `json:"source_event_id,omitempty"`
	CreatedAt     time.Time        `json:"created_at"`
	ExpiresAt     time.Time        `json:"expires_at,omitempty"`
	Action        ModerationAction `json:"action"`
}

// ModerationAPI is the framework-owned moderation boundary. Features receive
// no Matrix client; live authority, policy persistence and room mutations all
// pass through here.
type ModerationAPI struct {
	bot    *matrix.Bot
	spaces spacesService
	store  *store.Store
}

// A tiny interface keeps this file independent of the concrete spaces package
// while still using its verified-parent implementation.
type spacesService interface {
	VerifiedParents(id.RoomID) []id.RoomID
	Children(id.RoomID) []Child
}

const moderationFeature = "moderation"

var (
	moderationBanNamespace  = "bans"
	moderationKickNamespace = "kicks"
)

func newModerationAPI(bot *matrix.Bot, sp spacesService, st *store.Store) *ModerationAPI {
	return &ModerationAPI{bot: bot, spaces: sp, store: st}
}

func (m *ModerationAPI) Protects(roomID id.RoomID, userID id.UserID) bool {
	return m.bot.IsProtectedRoom(roomID) || m.bot.IsProtectedUser(userID)
}

// Allows evaluates the actor's live authority and strict rank over the target
// in one concrete scope. A Space scope uses the Space's power levels; a room
// scope uses that room's power levels.
func (m *ModerationAPI) Allows(ctx context.Context, kind Kind, scopeID id.RoomID, actor, target id.UserID, action ModerationAction) (bool, error) {
	if actor == "" || target == "" || scopeID == "" {
		return false, errors.New("actor, target and scope are required")
	}
	if m.Protects(scopeID, actor) || m.Protects(scopeID, target) || actor == m.bot.UserID() || target == m.bot.UserID() || actor == target {
		return false, nil
	}
	levels, err := m.bot.RoomPowerLevels(ctx, scopeID)
	if err != nil {
		return false, err
	}
	return levelAllows(levels, actor, target, action), nil
}

// BotAllows checks Butler's own live power in a destination room. It is a
// separate decision from the moderator's authority in the governing scope.
func (m *ModerationAPI) BotAllows(ctx context.Context, roomID id.RoomID, target id.UserID, action ModerationAction) (bool, error) {
	if roomID == "" || target == "" || m.Protects(roomID, target) {
		return false, nil
	}
	levels, err := m.bot.RoomPowerLevels(ctx, roomID)
	if err != nil {
		return false, err
	}
	return levelAllows(levels, m.bot.UserID(), target, action), nil
}

func levelAllows(levels *event.PowerLevelsEventContent, actor, target id.UserID, action ModerationAction) bool {
	if levels == nil {
		return false
	}
	actorLevel := moderationUserLevel(levels, actor)
	targetLevel := moderationUserLevel(levels, target)
	threshold := 50
	switch action {
	case ModerationKick:
		threshold = levels.Kick()
	case ModerationBan, ModerationUnban:
		threshold = levels.Ban()
	case ModerationRedact:
		threshold = levels.Redact()
	default:
		return false
	}
	return actorLevel >= threshold && actorLevel > targetLevel
}

func moderationUserLevel(levels *event.PowerLevelsEventContent, userID id.UserID) int {
	if _, ok := levels.Users[userID]; ok {
		return levels.GetUserLevel(userID)
	}
	return levels.UsersDefault
}

func (m *ModerationAPI) BanRoom(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if m.Protects(roomID, userID) {
		return ErrProtectedRoom
	}
	return m.bot.BanUser(ctx, roomID, userID, reason)
}

func (m *ModerationAPI) UnbanRoom(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if m.Protects(roomID, userID) {
		return ErrProtectedRoom
	}
	return m.bot.UnbanUser(ctx, roomID, userID, reason)
}

func (m *ModerationAPI) KickRoom(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if m.Protects(roomID, userID) {
		return ErrProtectedRoom
	}
	return m.bot.KickUser(ctx, roomID, userID, reason)
}

func (m *ModerationAPI) Redact(ctx context.Context, roomID id.RoomID, eventID id.EventID, reason string) error {
	if m.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	return m.bot.RedactEvent(ctx, roomID, eventID, reason)
}

func (m *ModerationAPI) MemberContent(ctx context.Context, roomID id.RoomID, userID id.UserID) (event.MemberEventContent, error) {
	if m.bot.IsProtectedRoom(roomID) || m.bot.IsProtectedUser(userID) {
		return event.MemberEventContent{}, ErrProtectedRoom
	}
	return m.bot.MemberEventContent(ctx, roomID, userID)
}

func (m *ModerationAPI) History(ctx context.Context, roomID id.RoomID, from string, limit int) ([]matrix.HistoryEvent, string, error) {
	if m.bot.IsProtectedRoom(roomID) {
		return nil, "", ErrProtectedRoom
	}
	return m.bot.RoomMessages(ctx, roomID, from, limit)
}

func (m *ModerationAPI) Parents(roomID id.RoomID) []id.RoomID {
	if m.bot.IsProtectedRoom(roomID) {
		return nil
	}
	return m.spaces.VerifiedParents(roomID)
}

func (m *ModerationAPI) Children(roomID id.RoomID) []Child {
	if m.bot.IsProtectedRoom(roomID) {
		return nil
	}
	return m.spaces.Children(roomID)
}

func newModerationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (m *ModerationAPI) SaveBan(ctx context.Context, policy ModerationPolicy) (ModerationPolicy, error) {
	if policy.ID == "" {
		policy.ID = newModerationID()
	}
	policy.Action = ModerationBan
	if policy.ScopeID == "" || policy.UserID == "" || policy.Actor == "" {
		return ModerationPolicy{}, errors.New("moderation ban requires scope, user and actor")
	}
	if m.Protects(policy.ScopeID, policy.UserID) || m.bot.IsProtectedUser(policy.Actor) {
		return ModerationPolicy{}, ErrProtectedRoom
	}
	return policy, m.store.PutDocument(ctx, moderationFeature, moderationBanNamespace, policy.ID, policy)
}

func (m *ModerationAPI) Ban(ctx context.Context, id string) (ModerationPolicy, bool, error) {
	var policy ModerationPolicy
	raw, ok, err := m.store.GetDocument(ctx, moderationFeature, moderationBanNamespace, id)
	if err != nil || !ok {
		return ModerationPolicy{}, ok, err
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		return ModerationPolicy{}, false, err
	}
	if m.Protects(policy.ScopeID, policy.UserID) {
		return ModerationPolicy{}, false, nil
	}
	return policy, true, nil
}

func (m *ModerationAPI) Bans(ctx context.Context) ([]ModerationPolicy, error) {
	items, err := m.store.ListDocuments(ctx, moderationFeature, moderationBanNamespace)
	if err != nil {
		return nil, err
	}
	out := make([]ModerationPolicy, 0, len(items))
	for _, item := range items {
		var policy ModerationPolicy
		if json.Unmarshal(item.Value, &policy) != nil || m.Protects(policy.ScopeID, policy.UserID) {
			continue
		}
		out = append(out, policy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *ModerationAPI) DeleteBan(ctx context.Context, id string) error {
	return m.store.DeleteDocument(ctx, moderationFeature, moderationBanNamespace, id)
}

func (m *ModerationAPI) SaveKick(ctx context.Context, policy ModerationPolicy) (ModerationPolicy, error) {
	if policy.ID == "" {
		policy.ID = newModerationID()
	}
	policy.Action = ModerationKick
	policy.ExpiresAt = time.Time{}
	if policy.ScopeID == "" || policy.UserID == "" || policy.Actor == "" {
		return ModerationPolicy{}, errors.New("moderation kick requires scope, user and actor")
	}
	if m.Protects(policy.ScopeID, policy.UserID) || m.bot.IsProtectedUser(policy.Actor) {
		return ModerationPolicy{}, ErrProtectedRoom
	}
	return policy, m.store.PutDocument(ctx, moderationFeature, moderationKickNamespace, policy.ID, policy)
}

func (m *ModerationAPI) Kicks(ctx context.Context) ([]ModerationPolicy, error) {
	items, err := m.store.ListDocuments(ctx, moderationFeature, moderationKickNamespace)
	if err != nil {
		return nil, err
	}
	out := make([]ModerationPolicy, 0, len(items))
	for _, item := range items {
		var policy ModerationPolicy
		if json.Unmarshal(item.Value, &policy) != nil || m.Protects(policy.ScopeID, policy.UserID) {
			continue
		}
		out = append(out, policy)
	}
	return out, nil
}

func (m *ModerationAPI) DeleteKick(ctx context.Context, id string) error {
	return m.store.DeleteDocument(ctx, moderationFeature, moderationKickNamespace, id)
}

// AutoPlacementAllowed reports whether automatic enrollment may add userID to
// roomID. A kick policy at the room itself or any verified parent Space blocks
// automation. It does not prohibit a voluntary join.
func (m *ModerationAPI) AutoPlacementAllowed(ctx context.Context, roomID id.RoomID, userID id.UserID) (bool, error) {
	if m.Protects(roomID, userID) {
		return false, nil
	}
	kicks, err := m.Kicks(ctx)
	if err != nil {
		return false, err
	}
	scopes := map[id.RoomID]bool{roomID: true}
	queue := []id.RoomID{roomID}
	seen := map[id.RoomID]bool{roomID: true}
	for depth := 0; len(queue) > 0 && depth < 16; depth++ {
		next := make([]id.RoomID, 0)
		for _, child := range queue {
			for _, parent := range m.Parents(child) {
				if seen[parent] {
					continue
				}
				seen[parent] = true
				scopes[parent] = true
				next = append(next, parent)
			}
		}
		queue = next
	}
	for _, policy := range kicks {
		if policy.UserID == userID && scopes[policy.ScopeID] {
			return false, nil
		}
	}
	return true, nil
}
