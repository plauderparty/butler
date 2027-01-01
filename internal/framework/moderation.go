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
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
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
	ID        string           `json:"id"`
	ScopeKind Kind             `json:"scope_kind"`
	ScopeID   id.RoomID        `json:"scope_id"`
	UserID    id.UserID        `json:"user_id"`
	Actor     id.UserID        `json:"actor"`
	Reason    string           `json:"reason,omitempty"`
	CreatedAt time.Time        `json:"created_at"`
	ExpiresAt time.Time        `json:"expires_at,omitempty"`
	Action    ModerationAction `json:"action"`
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
	Walk(context.Context, id.RoomID, spaces.WalkVisitor) bool
}

const (
	moderationFeature  = "moderation"
	moderationPolicies = "policies"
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
	if userID == "" || m.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	if m.Protects(roomID, userID) {
		return ErrProtectedRoom
	}
	return m.bot.BanUser(ctx, roomID, userID, reason)
}

func (m *ModerationAPI) UnbanRoom(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if userID == "" || m.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
	if m.Protects(roomID, userID) {
		return ErrProtectedRoom
	}
	return m.bot.UnbanUser(ctx, roomID, userID, reason)
}

func (m *ModerationAPI) KickRoom(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if userID == "" || m.bot.IsProtectedUser(userID) {
		return ErrProtectedUser
	}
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

// DefaultModerationReason is the fallback reason for Butler-issued moderation.
const DefaultModerationReason = "Removed by Butler moderation"

// IsModerationRedactionEventType reports whether a timeline event is content
// Butler may remove as part of a moderation history cleanup. State, reactions
// and redactions themselves are deliberately excluded.
func IsModerationRedactionEventType(eventType string) bool {
	switch eventType {
	case event.EventMessage.Type, event.EventEncrypted.Type, "m.sticker", "m.poll.start", "m.poll.response":
		return true
	default:
		return false
	}
}

// ShouldRedactModerationEvent reports whether one history observation falls
// inside a sender's fixed cleanup window and is content Butler may remove.
func ShouldRedactModerationEvent(evt matrix.HistoryEvent, sender id.UserID, start, end time.Time) bool {
	if evt.Sender != sender || evt.State || evt.Redacted || !IsModerationRedactionEventType(evt.Type) {
		return false
	}
	if !start.IsZero() && evt.Timestamp.Before(start) {
		return false
	}
	if !end.IsZero() && evt.Timestamp.After(end) {
		return false
	}
	return true
}

// ModerationReason adds the stable marker that lets Butler recognize a Matrix
// ban or kick it issued without storing a separate copy of membership state.
// An empty id returns the plain reason.
func ModerationReason(base, markerID string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = DefaultModerationReason
	}
	if markerID == "" {
		return base
	}
	return base + " [butler-" + markerID + "]"
}

// HasModerationMarker reports whether a Matrix reason carries Butler's marker.
// With an empty markerID any Butler marker matches; a non-empty id requires
// that exact obligation.
func HasModerationMarker(reason, markerID string) bool {
	reason = strings.TrimSpace(reason)
	start := strings.LastIndex(reason, "[butler-")
	if start < 0 || !strings.HasSuffix(reason, "]") {
		return false
	}
	marker := reason[start+1 : len(reason)-1]
	if markerID == "" {
		return strings.HasPrefix(marker, "butler-") && len(marker) > len("butler-")
	}
	return marker == "butler-"+markerID
}

func newModerationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// SavePolicy persists either a ban or a kick restriction. Action is the single
// discriminator; bans and kicks are never stored in parallel registries.
func (m *ModerationAPI) SavePolicy(ctx context.Context, policy ModerationPolicy) (ModerationPolicy, error) {
	if policy.Action != ModerationBan && policy.Action != ModerationKick {
		return ModerationPolicy{}, errors.New("moderation policy must be a ban or kick")
	}
	if policy.ID == "" {
		policy.ID = newModerationID()
	}
	if policy.ScopeID == "" || policy.UserID == "" || policy.Actor == "" {
		return ModerationPolicy{}, errors.New("moderation policy requires scope, user and actor")
	}
	if policy.Action == ModerationKick {
		policy.ExpiresAt = time.Time{}
	}
	if m.Protects(policy.ScopeID, policy.UserID) || m.bot.IsProtectedUser(policy.Actor) {
		return ModerationPolicy{}, ErrProtectedRoom
	}
	return policy, m.store.PutDocument(ctx, moderationFeature, moderationPolicies, policy.ID, policy)
}

// Policies returns every active moderation intent. Callers filter by Action,
// scope and user; the store never owns feature-level policy semantics.
func (m *ModerationAPI) Policies(ctx context.Context) ([]ModerationPolicy, error) {
	items, err := m.store.ListDocuments(ctx, moderationFeature, moderationPolicies)
	if err != nil {
		return nil, err
	}
	out := make([]ModerationPolicy, 0, len(items))
	for _, item := range items {
		var policy ModerationPolicy
		if json.Unmarshal(item.Value, &policy) != nil || m.Protects(policy.ScopeID, policy.UserID) {
			continue
		}
		if policy.Action != ModerationBan && policy.Action != ModerationKick {
			continue
		}
		out = append(out, policy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *ModerationAPI) DeletePolicy(ctx context.Context, id string) error {
	return m.store.DeleteDocument(ctx, moderationFeature, moderationPolicies, id)
}

// Covers reports whether a Space policy scope governs roomID, or whether both
// refer to the same standalone room. This is the single hierarchy relation
// used by moderation application and automatic-placement checks.
func (m *ModerationAPI) Covers(scopeID, roomID id.RoomID) bool {
	if scopeID == "" || roomID == "" || m.bot.IsProtectedRoom(scopeID) || m.bot.IsProtectedRoom(roomID) {
		return false
	}
	if scopeID == roomID {
		return true
	}
	seen := map[id.RoomID]bool{roomID: true}
	queue := []id.RoomID{roomID}
	for depth := 0; len(queue) > 0 && depth < 16; depth++ {
		next := make([]id.RoomID, 0)
		for _, child := range queue {
			for _, parent := range m.Parents(child) {
				if parent == scopeID {
					return true
				}
				if seen[parent] {
					continue
				}
				seen[parent] = true
				next = append(next, parent)
			}
		}
		queue = next
	}
	return false
}

// CoveredRooms resolves the live moderation scope to joined, non-protected
// rooms. A Space includes itself and every verified descendant Space/room; a
// standalone room is only itself. The hierarchy must be complete, otherwise
// the scope fails closed rather than acting on a partial community.
func (m *ModerationAPI) CoveredRooms(ctx context.Context, kind Kind, scopeID id.RoomID) ([]id.RoomID, error) {
	if scopeID == "" || m.bot.IsProtectedRoom(scopeID) {
		return nil, nil
	}
	if kind == KindRoom {
		info, ok := m.bot.RoomInfo(scopeID)
		if !ok || info.Membership != event.MembershipJoin {
			return nil, nil
		}
		return []id.RoomID{scopeID}, nil
	}
	if kind != KindSpace {
		return nil, fmt.Errorf("unsupported moderation scope kind %q", kind)
	}
	_ = m.bot.RefreshRoomMetadata(ctx, scopeID)
	rooms := make([]id.RoomID, 0, 8)
	seen := make(map[id.RoomID]bool)
	if info, ok := m.bot.RoomInfo(scopeID); ok && info.Membership == event.MembershipJoin {
		rooms = append(rooms, scopeID)
		seen[scopeID] = true
	}
	complete := m.spaces.Walk(ctx, scopeID, func(item WalkItem) bool {
		roomID := item.Child.RoomID
		if seen[roomID] || !item.Child.Known || item.Child.Info.Membership != event.MembershipJoin || m.bot.IsProtectedRoom(roomID) {
			return false
		}
		if !item.Child.Reciprocal && RequiresReciprocal(item.Child.Info) {
			return false
		}
		seen[roomID] = true
		rooms = append(rooms, roomID)
		return true
	})
	if !complete {
		return nil, fmt.Errorf("the Space hierarchy is incomplete or too deep; refusing an incomplete moderation scope")
	}
	sort.Slice(rooms, func(i, j int) bool { return rooms[i] < rooms[j] })
	return rooms, nil
}

// AutoPlacementAllowed reports whether automatic enrollment may add userID to
// roomID. A kick policy at the room itself or any verified parent Space blocks
// automation. It does not prohibit a voluntary join.
func (m *ModerationAPI) AutoPlacementAllowed(ctx context.Context, roomID id.RoomID, userID id.UserID) (bool, error) {
	if m.Protects(roomID, userID) {
		return false, nil
	}
	policies, err := m.Policies(ctx)
	if err != nil {
		return false, err
	}
	for _, policy := range policies {
		if policy.Action == ModerationKick && policy.UserID == userID && m.Covers(policy.ScopeID, roomID) {
			return false, nil
		}
	}
	return true, nil
}
