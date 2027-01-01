// SPDX-License-Identifier: GPL-3.0-or-later

// Package moderation implements durable Space and standalone-room moderation.
// Matrix remains authoritative for hierarchy, membership and power; PocketBase
// stores only the ban/kick intent that cannot be reconstructed and cleanup
// work that has not settled.
package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key = "moderation"

	jobCleanup   = "cleanup"
	queueCleanup = "cleanup"
)

type Feature struct {
	host *framework.Host
	log  zerolog.Logger
	wake chan struct{}

	mu      sync.Mutex
	pending map[promptKey]cleanupPrompt
	now     func() time.Time
}

type promptKey struct {
	room  id.RoomID
	actor id.UserID
}

type cleanupPrompt struct {
	ScopeKind framework.Kind
	ScopeID   id.RoomID
	UserID    id.UserID
	Actor     id.UserID
	Rooms     []id.RoomID
	StartAt   time.Time
	EndAt     time.Time
	Reason    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

func New() *Feature {
	return &Feature{now: time.Now, pending: make(map[promptKey]cleanupPrompt)}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:            Key,
		Name:           "Moderation",
		Description:    "Kick and ban users from a Space and its rooms, or from a standalone room, with optional message cleanup.",
		Role:           framework.Moderator,
		Chat:           false,
		RequiresEnable: true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	if host == nil {
		return nil
	}
	f.host = host
	f.log = host.Log()
	f.wake = make(chan struct{}, 1)
	if err := host.CommandGroup(framework.CommandGroupSpec{Path: []string{"moderation"}, Summary: "Moderate a Space or a standalone room", Order: 55}); err != nil {
		return err
	}
	owner := &framework.AccessRule{Role: framework.Owner}
	specs := []framework.CommandSpec{
		{
			Group: []string{"moderation"}, Order: 5, Name: "enable",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Access: owner, Applicable: f.host.EnabledTargetApplicability(false), Effect: framework.EffectChange,
			Confirm: "enable moderation in {target}",
			Summary: "Enable automatic adoption of native Matrix moderation events for a Space or standalone room",
			Handler: f.cmdEnable,
		},
		{
			Group: []string{"moderation"}, Order: 6, Name: "disable",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Access: owner, Applicable: f.host.EnabledTargetApplicability(true), Effect: framework.EffectChange,
			Confirm: "disable moderation in {target}",
			Summary: "Disable automatic adoption of native Matrix moderation events for a Space or standalone room",
			Handler: f.cmdDisable,
		},
		{
			Group: []string{"moderation"}, Order: 10, Name: "ban",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect:  framework.EffectDestructive,
			Summary: "Ban a user from a Space subtree or a standalone room",
			Confirm: "ban {user} from {target}",
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.banInput(ctx, c)
				return err
			},
			Parameters: []framework.Parameter{
				{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true},
				{Name: "duration", Summary: "Ban duration", Type: framework.ParameterEnum, Required: true, Values: []string{"1h", "24h", "7d", "30d", "permanent"}},
				{Name: "reason", Summary: "Optional single-token reason", Type: framework.ParameterWord},
			},
			Handler: f.cmdBan,
		},
		{
			Group: []string{"moderation"}, Order: 20, Name: "kick",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect: framework.EffectDestructive, Summary: "Kick a user from a Space subtree or a standalone room",
			Confirm: "kick {user} from {target}",
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.kickInput(ctx, c)
				return err
			},
			Parameters: []framework.Parameter{{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true}},
			Handler:    f.cmdKick,
		},
		{
			Group: []string{"moderation"}, Order: 30, Name: "unban",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect: framework.EffectChange, Summary: "Lift a ban from a Space subtree or a standalone room",
			Confirm: "lift the ban for {user} from {target}",
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, err := f.unbanInput(ctx, c)
				return err
			},
			Parameters: []framework.Parameter{{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true}},
			Handler:    f.cmdUnban,
		},
		{
			Group: []string{"moderation"}, Order: 35, Name: "restore",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect: framework.EffectChange, Summary: "Clear a Space kick restriction and allow automatic enrollment again",
			Confirm: "allow automatic enrollment again for {user} in {target}",
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, err := f.restoreInput(ctx, c)
				return err
			},
			Parameters: []framework.Parameter{{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true}},
			Handler:    f.cmdRestore,
		},
		{
			Group: []string{"moderation"}, Order: 40, Name: "cleanup",
			DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect: framework.EffectDestructive, Summary: "Remove one user's messages in a fixed recent window",
			Confirm: "remove {user}'s messages from {target}",
			Preflight: func(ctx context.Context, c *framework.CommandContext) error {
				_, _, _, err := f.cleanupInput(ctx, c)
				return err
			},
			Parameters: []framework.Parameter{
				{Name: "user", Summary: "Matrix user ID or localpart", Type: framework.ParameterUser, Required: true},
				{Name: "period", Summary: "How far back to remove messages", Type: framework.ParameterEnum, Required: true, Values: []string{"1h", "1d", "1w", "30d", "all"}},
			},
			Handler: f.cmdCleanup,
		},
		{
			Group: []string{"moderation"}, Order: 50, Name: "bans",
			DirectOnly: true, HiddenFromChat: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
			Effect: framework.EffectReadOnly, Summary: "List active Butler moderation policies",
			Handler: f.cmdBans,
		},
	}
	for _, spec := range specs {
		if err := host.Command(spec); err != nil {
			return err
		}
	}
	host.Subscribe(framework.Subscription{Name: Key, Kinds: []events.Kind{events.KindMember}, Handler: f.onMember})
	host.RegisterFollowUp(f.onFollowUp)
	host.OnStart(f.run)
	return nil
}

func (f *Feature) cmdEnable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, true, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Moderation enabled for %s. Butler will adopt native bans, kicks and unbans in scope.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdDisable(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: fmt.Sprintf("Moderation disabled for %s. Native moderation events will no longer be adopted; explicit moderation commands still work.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) run(ctx context.Context) {
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: 15 * time.Second, Initial: time.Second, Debounce: 250 * time.Millisecond,
	}, func(cycle context.Context) {
		if !f.host.Ready() {
			return
		}
		f.reconcile(cycle)
		f.processCleanup(cycle)
		f.expirePrompts()
	})
}

func (f *Feature) expirePrompts() {
	now := f.now()
	f.mu.Lock()
	for key, prompt := range f.pending {
		if now.After(prompt.ExpiresAt) {
			delete(f.pending, key)
		}
	}
	f.mu.Unlock()
}

func (f *Feature) user(raw string) (id.UserID, error) {
	userID, ok := framework.NormalizeUserID(strings.TrimSpace(raw), string(f.host.UserID()))
	if !ok {
		return "", fmt.Errorf("%q is not a valid Matrix user ID or localpart", strings.TrimSpace(raw))
	}
	if userID == f.host.UserID() {
		return "", errors.New("Butler itself cannot be a moderation target")
	}
	if f.host.IsProtectedUser(userID) {
		return "", errors.New("protected server accounts cannot be moderated")
	}
	return userID, nil
}

func (f *Feature) scope(parent *framework.CommandContext) (framework.Kind, id.RoomID, error) {
	kind, roomID := parent.Target.Kind, parent.Target.ID
	if kind == framework.KindRoom {
		parents := f.host.Moderation().Parents(roomID)
		if len(parents) > 0 {
			return "", "", errors.New("this room is governed by a Space; select that Space for moderation")
		}
	}
	if kind != framework.KindSpace && kind != framework.KindRoom {
		return "", "", errors.New("moderation requires a Space or a standalone room")
	}
	if f.host.Rooms().Protected(roomID) {
		return "", "", framework.ErrProtectedRoom
	}
	return kind, roomID, nil
}

func (f *Feature) allowed(ctx context.Context, kind framework.Kind, scopeID id.RoomID, actor, target id.UserID, action framework.ModerationAction) error {
	ok, err := f.host.Moderation().Allows(ctx, kind, scopeID, actor, target, action)
	if err != nil {
		return fmt.Errorf("check Matrix authority: %w", err)
	}
	if !ok {
		return errors.New("you do not have the required room power for this action against this user")
	}
	return nil
}

func (f *Feature) banInput(ctx context.Context, c *framework.CommandContext) (id.UserID, time.Duration, error) {
	kind, scopeID, err := f.scope(c)
	if err != nil {
		return "", 0, err
	}
	userID, err := f.user(c.Arguments.String("user"))
	if err != nil {
		return "", 0, err
	}
	if err := f.allowed(ctx, kind, scopeID, c.Actor, userID, framework.ModerationBan); err != nil {
		return "", 0, err
	}
	duration, err := parseBanDuration(c.Arguments.String("duration"))
	if err != nil {
		return "", 0, err
	}
	rooms, err := f.host.Moderation().CoveredRooms(ctx, kind, scopeID)
	if err != nil {
		return "", 0, err
	}
	if len(rooms) == 0 {
		return "", 0, errors.New("no joined rooms are available under this moderation scope")
	}
	can := false
	for _, roomID := range rooms {
		ok, checkErr := f.host.Moderation().BotAllows(ctx, roomID, userID, framework.ModerationBan)
		if checkErr == nil && ok {
			can = true
			break
		}
	}
	if !can {
		return "", 0, errors.New("Butler cannot ban this user in any room of this scope")
	}
	return userID, duration, nil
}

func parseBanDuration(raw string) (time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "permanent":
		return 0, nil
	case "1h":
		return time.Hour, nil
	case "24h":
		return 24 * time.Hour, nil
	case "7d":
		return 7 * 24 * time.Hour, nil
	case "30d":
		return 30 * 24 * time.Hour, nil
	default:
		return 0, errors.New("duration must be 1h, 24h, 7d, 30d or permanent")
	}
}

func (f *Feature) baseReason() string { return framework.DefaultModerationReason }

func (f *Feature) policies(ctx context.Context, action framework.ModerationAction) ([]framework.ModerationPolicy, error) {
	all, err := f.host.Moderation().Policies(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]framework.ModerationPolicy, 0, len(all))
	for _, policy := range all {
		if policy.Action == action {
			out = append(out, policy)
		}
	}
	return out, nil
}

// savePolicy replaces the same actor-facing policy for a scope/user. Ban and
// kick records share one store but never replace a policy of the other action.
func (f *Feature) savePolicy(ctx context.Context, policy framework.ModerationPolicy) (framework.ModerationPolicy, error) {
	old, err := f.policies(ctx, policy.Action)
	if err != nil {
		return framework.ModerationPolicy{}, err
	}
	// Reuse the existing record ID so replacing a timed ban with a permanent
	// one is a single atomic upsert rather than delete-then-insert.
	if policy.ID == "" {
		for _, existing := range old {
			if existing.ScopeID == policy.ScopeID && existing.UserID == policy.UserID {
				policy.ID = existing.ID
				break
			}
		}
	}
	return f.host.Moderation().SavePolicy(ctx, policy)
}

func (f *Feature) enforceBan(ctx context.Context, policy framework.ModerationPolicy) (applied, already, skipped, failed int, lastErr error) {
	rooms, err := f.host.Moderation().CoveredRooms(ctx, policy.ScopeKind, policy.ScopeID)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	for _, roomID := range rooms {
		if ctx.Err() != nil {
			failed++
			lastErr = ctx.Err()
			break
		}
		state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, policy.UserID)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		if known && state.Membership == event.MembershipBan {
			already++
			continue
		}
		ok, err := f.host.Moderation().BotAllows(ctx, roomID, policy.UserID, framework.ModerationBan)
		if err != nil || !ok {
			skipped++
			if err != nil {
				lastErr = err
			}
			continue
		}
		if err := f.host.Moderation().BanRoom(ctx, roomID, policy.UserID, framework.ModerationReason(policy.Reason, policy.ID)); err != nil {
			failed++
			lastErr = err
			continue
		}
		applied++
	}
	return
}

func (f *Feature) withdrawBan(ctx context.Context, policy framework.ModerationPolicy, remaining []framework.ModerationPolicy) (lifted, kept, failed int, lastErr error) {
	rooms, err := f.host.Moderation().CoveredRooms(ctx, policy.ScopeKind, policy.ScopeID)
	if err != nil {
		// If hierarchy is unavailable, still try the originating scope room.
		rooms = []id.RoomID{policy.ScopeID}
	}
	covered := make(map[id.RoomID]bool, len(rooms))
	for _, roomID := range rooms {
		covered[roomID] = true
	}
	// A room may have left the Space while the policy was active. Inspect
	// other rooms only when the exact policy marker is present there; never
	// lift an unrelated automod or moderator ban.
	for _, roomID := range f.host.Rooms().IDs() {
		if !covered[roomID] && !f.host.Rooms().Protected(roomID) {
			covered[roomID] = true
			rooms = append(rooms, roomID)
		}
	}
	for _, roomID := range rooms {
		if ctx.Err() != nil {
			failed++
			lastErr = ctx.Err()
			break
		}
		state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, policy.UserID)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		if !known || state.Membership != event.MembershipBan {
			continue
		}
		if !f.host.Moderation().Covers(policy.ScopeID, roomID) {
			content, contentErr := f.host.Moderation().MemberContent(ctx, roomID, policy.UserID)
			if contentErr != nil {
				failed++
				lastErr = contentErr
				continue
			}
			if !framework.HasModerationMarker(content.Reason, policy.ID) {
				continue
			}
		}
		var other *framework.ModerationPolicy
		for i := range remaining {
			other = &remaining[i]
			if other.UserID != policy.UserID {
				continue
			}
			if f.host.Moderation().Covers(other.ScopeID, roomID) {
				break
			}
			other = nil
		}
		if other != nil {
			if ok, allowErr := f.host.Moderation().BotAllows(ctx, roomID, policy.UserID, framework.ModerationBan); allowErr != nil {
				failed++
				lastErr = allowErr
				continue
			} else if ok {
				if err := f.host.Moderation().BanRoom(ctx, roomID, policy.UserID, framework.ModerationReason(other.Reason, other.ID)); err != nil {
					failed++
					lastErr = err
					continue
				}
			}
			kept++
			continue
		}
		content, err := f.host.Moderation().MemberContent(ctx, roomID, policy.UserID)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		if !framework.HasModerationMarker(content.Reason, policy.ID) {
			kept++
			continue
		}
		ok, allowErr := f.host.Moderation().BotAllows(ctx, roomID, policy.UserID, framework.ModerationUnban)
		if allowErr != nil {
			failed++
			lastErr = allowErr
			continue
		}
		if !ok {
			failed++
			continue
		}
		if err := f.host.Moderation().UnbanRoom(ctx, roomID, policy.UserID, "Butler moderation policy withdrawn"); err != nil {
			failed++
			lastErr = err
			continue
		}
		lifted++
	}
	return
}

// retireBan withdraws room bans while treating this policy as already absent
// from the active set. The policy row is deleted only after every required
// withdrawal succeeded; a failed withdrawal leaves it as a retryable obligation.
func (f *Feature) retireBan(ctx context.Context, policy framework.ModerationPolicy) (lifted, kept, failed int, lastErr error) {
	all, err := f.policies(ctx, framework.ModerationBan)
	if err != nil {
		return 0, 0, 1, err
	}
	remaining := make([]framework.ModerationPolicy, 0, len(all))
	for _, other := range all {
		if other.ID != policy.ID {
			remaining = append(remaining, other)
		}
	}
	lifted, kept, failed, lastErr = f.withdrawBan(ctx, policy, remaining)
	if failed == 0 {
		if err := f.host.Moderation().DeletePolicy(ctx, policy.ID); err != nil {
			return lifted, kept, 1, err
		}
	}
	return lifted, kept, failed, lastErr
}

// expireBan marks a policy inactive before attempting withdrawal. If Matrix is
// temporarily unavailable the expired row remains as unfinished work and the
// reconciler retries it without ever treating the ban as active again.
func (f *Feature) expireBan(ctx context.Context, policy framework.ModerationPolicy) (int, int, int, error) {
	if policy.ExpiresAt.IsZero() || policy.ExpiresAt.After(f.now().UTC()) {
		policy.ExpiresAt = f.now().UTC()
		var err error
		policy, err = f.host.Moderation().SavePolicy(ctx, policy)
		if err != nil {
			return 0, 0, 1, err
		}
	}
	return f.retireBan(ctx, policy)
}

func (f *Feature) enforceKick(ctx context.Context, policy framework.ModerationPolicy) (removed, skipped, failed int, lastErr error) {
	rooms, err := f.host.Moderation().CoveredRooms(ctx, policy.ScopeKind, policy.ScopeID)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, roomID := range rooms {
		if ctx.Err() != nil {
			failed++
			lastErr = ctx.Err()
			break
		}
		state, known, err := f.host.Rooms().RefreshMember(ctx, roomID, policy.UserID)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		if !known || (state.Membership != event.MembershipJoin && state.Membership != event.MembershipInvite) {
			continue
		}
		ok, err := f.host.Moderation().BotAllows(ctx, roomID, policy.UserID, framework.ModerationKick)
		if err != nil || !ok {
			skipped++
			if err != nil {
				lastErr = err
			}
			continue
		}
		if err := f.host.Moderation().KickRoom(ctx, roomID, policy.UserID, framework.ModerationReason(policy.Reason, policy.ID)); err != nil {
			failed++
			lastErr = err
			continue
		}
		removed++
	}
	return
}

func (f *Feature) reconcile(ctx context.Context) {
	bans, err := f.policies(ctx, framework.ModerationBan)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to list moderation bans")
		return
	}
	now := f.now()
	for _, policy := range bans {
		if ctx.Err() != nil {
			return
		}
		exists, known := f.policyScopeState(policy)
		if !known || !exists {
			// Metadata being unavailable is not proof that the scope is gone.
			// Keep the durable intent and retry once Matrix state is reachable.
			continue
		}
		if !policy.ExpiresAt.IsZero() && !now.Before(policy.ExpiresAt) {
			f.retireBan(ctx, policy)
			continue
		}
		f.enforceBan(ctx, policy)
	}
	kicks, err := f.policies(ctx, framework.ModerationKick)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to list moderation kicks")
		return
	}
	for _, policy := range kicks {
		if ctx.Err() != nil {
			return
		}
		exists, known := f.policyScopeState(policy)
		if !known || !exists {
			continue
		}
		f.enforceKick(ctx, policy)
	}
}

// policyScopeState distinguishes a definitively usable scope from unverified
// or temporarily unavailable metadata. Callers must not settle durable policy
// on an unknown result.
func (f *Feature) policyScopeState(policy framework.ModerationPolicy) (exists, known bool) {
	if policy.ScopeID == "" || f.host.Rooms().Protected(policy.ScopeID) {
		return false, true
	}
	if err := f.host.Rooms().RefreshMetadata(context.Background(), policy.ScopeID); err != nil {
		return false, false
	}
	info, ok := f.host.Rooms().Info(policy.ScopeID)
	if !ok {
		return false, false
	}
	if policy.ScopeKind == framework.KindSpace && !info.IsSpace() {
		return false, true
	}
	return true, true
}

func (f *Feature) onMember(ctx context.Context, evt framework.Event) error {
	if !f.host.Ready() || evt.Replayed || evt.Type != event.StateMember || evt.Member == "" || evt.Actor == f.host.UserID() {
		return nil
	}
	target := evt.Member
	if f.host.IsProtectedUser(target) || f.host.Rooms().Protected(evt.RoomID) {
		return nil
	}
	if enabled, err := f.host.EnabledForRoom(ctx, evt.RoomID); err != nil || !enabled {
		return nil
	}
	switch {
	case evt.Membership == event.MembershipBan && evt.PreviousMembership != event.MembershipBan:
		f.observedBan(evt, target)
	case evt.PreviousMembership == event.MembershipBan && evt.Membership != event.MembershipBan && evt.Membership != "":
		f.observedUnban(evt, target)
	case evt.Membership == event.MembershipLeave && (evt.PreviousMembership == event.MembershipJoin || evt.PreviousMembership == event.MembershipInvite) && evt.Actor != target:
		f.observedKick(evt, target)
	case evt.Membership == event.MembershipJoin && evt.Actor == target:
		f.observedReturn(evt, target)
	}
	return nil
}

func (f *Feature) adoptedScope(ctx context.Context, roomID id.RoomID) (framework.Kind, id.RoomID, bool) {
	_ = f.host.Rooms().RefreshMetadata(ctx, roomID)
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || f.host.Rooms().Protected(roomID) {
		return "", "", false
	}
	if info.IsSpace() {
		return framework.KindSpace, roomID, true
	}
	parents := f.host.Moderation().Parents(roomID)
	if len(parents) != 1 {
		return "", "", false
	}
	return framework.KindSpace, parents[0], true
}

func (f *Feature) observedBan(evt framework.Event, target id.UserID) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	reason := ""
	if len(evt.Content) > 0 {
		var content struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(evt.Content, &content)
		reason = content.Reason
	}
	if f.host.IsProtectedUser(evt.Actor) {
		return
	}
	if kind, scopeID, ok := f.adoptedScope(ctx, evt.RoomID); ok {
		allowed, err := f.host.Moderation().Allows(ctx, kind, scopeID, evt.Actor, target, framework.ModerationBan)
		if err == nil && allowed {
			policy, err := f.savePolicy(ctx, framework.ModerationPolicy{
				Action: framework.ModerationBan, ScopeKind: kind, ScopeID: scopeID, UserID: target, Actor: evt.Actor,
				Reason: reason, CreatedAt: evt.Timestamp,
			})
			if err == nil {
				f.enforceBan(ctx, policy)
				f.askCleanup(ctx, evt.RoomID, kind, scopeID, evt.Actor, target, reason, evt.Timestamp)
				f.Wake()
				return
			}
		}
	}
	// A standalone room has no governing Space, so its own moderators may
	// still remove messages there. Channels under a Space must not fall back
	// to room-local authority.
	if len(f.host.Moderation().Parents(evt.RoomID)) == 0 {
		if allowed, _ := f.host.Moderation().Allows(ctx, framework.KindRoom, evt.RoomID, evt.Actor, target, framework.ModerationRedact); allowed {
			f.askCleanup(ctx, evt.RoomID, framework.KindRoom, evt.RoomID, evt.Actor, target, reason, evt.Timestamp)
		}
	}
}

func (f *Feature) observedUnban(evt framework.Event, target id.UserID) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bans, err := f.policies(ctx, framework.ModerationBan)
	if err != nil {
		return
	}
	// Prefer the Space directly governing this room. If no policy exists at
	// that scope, a single active ancestor policy that the actor may lift is
	// unambiguous and is withdrawn as well.
	kind, scopeID, direct := f.adoptedScope(ctx, evt.RoomID)
	if direct {
		allowed, err := f.host.Moderation().Allows(ctx, kind, scopeID, evt.Actor, target, framework.ModerationUnban)
		if err == nil && allowed {
			removed := false
			for _, policy := range bans {
				if policy.UserID == target && policy.ScopeID == scopeID && policy.ScopeKind == kind {
					_, _, failed, _ := f.expireBan(ctx, policy)
					removed = removed || failed == 0
				}
			}
			if removed {
				f.Wake()
				return
			}
		}
	}
	var candidate *framework.ModerationPolicy
	ambiguous := false
	for i := range bans {
		policy := &bans[i]
		if policy.UserID != target || !f.host.Moderation().Covers(policy.ScopeID, evt.RoomID) {
			continue
		}
		allowed, err := f.host.Moderation().Allows(ctx, policy.ScopeKind, policy.ScopeID, evt.Actor, target, framework.ModerationUnban)
		if err != nil || !allowed {
			continue
		}
		if candidate != nil && candidate.ScopeID != policy.ScopeID {
			ambiguous = true
			break
		}
		candidate = policy
	}
	if candidate == nil || ambiguous {
		return
	}
	for _, policy := range bans {
		if policy.UserID == target && policy.ScopeID == candidate.ScopeID && policy.ScopeKind == candidate.ScopeKind {
			_, _, _, _ = f.expireBan(ctx, policy)
		}
	}
	f.Wake()
}

func (f *Feature) observedKick(evt framework.Event, target id.UserID) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	kind, scopeID, ok := f.adoptedScope(ctx, evt.RoomID)
	if !ok {
		return
	}
	allowed, err := f.host.Moderation().Allows(ctx, kind, scopeID, evt.Actor, target, framework.ModerationKick)
	if err != nil || !allowed {
		return
	}
	policy, err := f.savePolicy(ctx, framework.ModerationPolicy{
		Action: framework.ModerationKick, ScopeKind: kind, ScopeID: scopeID, UserID: target, Actor: evt.Actor,
		CreatedAt: evt.Timestamp,
	})
	if err == nil {
		f.enforceKick(ctx, policy)
		f.Wake()
	}
}

func (f *Feature) observedReturn(evt framework.Event, target id.UserID) {
	kicks, err := f.policies(context.Background(), framework.ModerationKick)
	if err != nil {
		return
	}
	for _, policy := range kicks {
		if policy.UserID != target {
			continue
		}
		if f.host.Moderation().Covers(policy.ScopeID, evt.RoomID) {
			_ = f.host.Moderation().DeletePolicy(context.Background(), policy.ID)
		}
	}
}
