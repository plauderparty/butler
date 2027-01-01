// SPDX-License-Identifier: GPL-3.0-or-later

// Package guard enforces the two non-waivable authority rules: only the
// contextual Owner may invite Butler, and Butler only honours an Owner kick.
// Other kicks cause a rejoin attempt when the room permits it and Butler is
// not banned.
package guard

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
)

type cooldownKey struct {
	room    id.RoomID
	inviter id.UserID
}

type Service struct {
	bot     *matrix.Bot
	spaces  *spaces.Service
	bus     *events.Bus
	log     zerolog.Logger
	invites chan events.Event
	wg      sync.WaitGroup

	mu            sync.Mutex
	cooldowns     map[cooldownKey]time.Time
	rejoinPending map[id.RoomID]struct{}
	ctx           context.Context
	now           func() time.Time
	kickDelay     time.Duration
}

func New(bot *matrix.Bot, sp *spaces.Service, bus *events.Bus, log zerolog.Logger) *Service {
	return &Service{
		bot: bot, spaces: sp, bus: bus,
		log:           log.With().Str("component", "guard").Logger(),
		invites:       make(chan events.Event, 64),
		cooldowns:     make(map[cooldownKey]time.Time),
		rejoinPending: make(map[id.RoomID]struct{}),
		now:           time.Now,
		kickDelay:     2 * time.Second,
	}
}

func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	s.bus.Subscribe(events.Subscription{
		Name:  "guard",
		Kinds: []events.Kind{events.KindInvite, events.KindMember},
		Handler: func(_ context.Context, evt events.Event) error {
			switch evt.Kind {
			case events.KindInvite:
				select {
				case s.invites <- evt:
				default:
					s.log.Warn().Str("room_id", string(evt.RoomID)).Msg("invite queue full; dropping invite")
				}
			case events.KindMember:
				s.handleMemberEvent(evt)
			}
			return nil
		},
	})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case evt := <-s.invites:
				s.processInvite(ctx, evt)
			}
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) processInvite(ctx context.Context, evt events.Event) {
	roomID := evt.RoomID
	inviter := evt.Actor
	if roomID == "" || inviter == "" || inviter == s.bot.UserID() {
		return
	}
	if s.cooling(roomID, inviter) {
		s.log.Debug().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("invite suppressed by verification cooldown")
		return
	}
	if s.isDMInvite(evt) {
		s.handleDMInvite(ctx, evt)
		return
	}
	if info, ok := s.bot.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
		return
	}
	s.log.Info().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("verifying invite authority by temporary join")
	s.bot.QuarantineRoom(roomID, "invite authority verification")
	joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err := s.bot.JoinRoomNow(joinCtx, roomID, nil, "invite authority verification", matrix.JoinSourceVerification)
	cancel()
	if err != nil {
		s.bot.ReleaseQuarantine(roomID)
		s.setCooldown(roomID, inviter)
		leaveCtx, leaveCancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = s.bot.LeaveRoom(leaveCtx, roomID, "invite verification join failed")
		leaveCancel()
		s.log.Info().Err(err).Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("invite rejected: temporary join failed")
		return
	}
	target, _ := s.spaces.TargetFor(roomID)
	role := s.spaces.Role(target, inviter)
	if role.AtLeast(access.Owner) {
		s.bot.ReleaseQuarantine(roomID)
		s.bot.UpdateRoomMeta(roomID, func(info *matrix.RoomInfo) {
			info.JoinSource = matrix.JoinSourceOwnerInvite
			info.OwnerKicked = false
		})
		s.log.Info().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("invite accepted: inviter is target owner")
		return
	}
	leaveCtx, leaveCancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = s.bot.LeaveRoom(leaveCtx, roomID, "invite rejected: inviter is not the target owner")
	leaveCancel()
	if err != nil {
		s.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to leave room after rejected invite")
	}
	s.bot.ReleaseQuarantine(roomID)
	s.setCooldown(roomID, inviter)
	s.log.Info().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Str("role", role.String()).Msg("invite rejected: inviter is not target owner")
}

func (s *Service) handleDMInvite(ctx context.Context, evt events.Event) {
	roomID := evt.RoomID
	inviter := evt.Actor
	allowed := s.isOperator(inviter) || s.spaces.OwnsAnyKnownTarget(inviter)
	if !allowed {
		leaveCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_ = s.bot.LeaveRoom(leaveCtx, roomID, "direct-chat invite rejected: no operator or owner relationship")
		cancel()
		s.setCooldown(roomID, inviter)
		return
	}
	joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := s.bot.JoinRoomNow(joinCtx, roomID, nil, "direct chat", matrix.JoinSourceDMInvite); err != nil {
		s.log.Info().Err(err).Str("room_id", string(roomID)).Msg("direct-chat invite join failed")
	}
}

func (s *Service) handleMemberEvent(evt events.Event) {
	if evt.Replayed || evt.StateKey == nil || *evt.StateKey != string(s.bot.UserID()) || evt.Actor == s.bot.UserID() {
		return
	}
	membership := evt.Membership
	if membership == "" {
		membership = event.Membership(contentString(evt.Content, "membership"))
	}
	previous := evt.PreviousMembership
	if membership != event.MembershipLeave && membership != event.MembershipBan {
		return
	}
	// Only a transition out of joined is a kick/ban. Unbans (ban→leave),
	// revoked invites (invite→leave) and replays are not unauthorised kicks.
	if previous != event.MembershipJoin && previous != event.MembershipInvite {
		return
	}
	roomID := evt.RoomID
	if roomID == "" || s.bot.WasIntentionalLeave(roomID) {
		return
	}
	info, ok := s.bot.RoomInfo(roomID)
	if !ok {
		return
	}
	if info.OwnerKicked {
		return
	}
	target := spaces.Target{Kind: spaces.KindFor(info), ID: roomID}
	role := s.spaces.Role(target, evt.Actor)
	if role.AtLeast(access.Owner) {
		s.bot.UpdateRoomMeta(roomID, func(info *matrix.RoomInfo) {
			info.OwnerKicked = true
			info.BlockedReason = matrix.BlockedReasonOwnerKicked
		})
		s.log.Info().Str("room_id", string(roomID)).Str("actor", string(evt.Actor)).Msg("owner kick honoured; Butler will not rejoin")
		return
	}
	if membership == event.MembershipBan {
		s.log.Info().Str("room_id", string(roomID)).Str("actor", string(evt.Actor)).Msg("bot banned; rejoin suppressed")
		return
	}
	if previous != event.MembershipJoin {
		return
	}
	// Non-owner kicks from a joined room are unauthorised. Rejoin if allowed.
	s.scheduleRejoin(roomID)
}

func (s *Service) scheduleRejoin(roomID id.RoomID) {
	s.mu.Lock()
	if _, exists := s.rejoinPending[roomID]; exists {
		s.mu.Unlock()
		return
	}
	s.rejoinPending[roomID] = struct{}{}
	ctx := s.ctx
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	delay := s.kickDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.rejoinPending, roomID)
			s.mu.Unlock()
		}()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		info, ok := s.bot.RoomInfo(roomID)
		if !ok || info.OwnerKicked || info.Membership == event.MembershipJoin || s.bot.WasIntentionalLeave(roomID) {
			return
		}
		joinCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err := s.bot.JoinRoomNow(joinCtx, roomID, nil, "rejoining after unauthorised kick", matrix.JoinSourceRejoin); err != nil {
			s.log.Info().Err(err).Str("room_id", string(roomID)).Msg("rejoin after non-owner kick failed")
		}
	}()
}

func (s *Service) isDMInvite(evt events.Event) bool {
	// Invite content is attacker-controlled and must not switch a shared-room
	// invite into the lower-scrutiny direct-chat path. Only the bot's own
	// direct-chat state (or trusted event metadata) counts.
	return evt.IsDM || s.bot.IsDirectRoom(evt.RoomID)
}

func decodeContent(raw json.RawMessage) map[string]any {
	var obj map[string]any
	_ = json.Unmarshal(raw, &obj)
	return obj
}

func (s *Service) isOperator(actor id.UserID) bool {
	for _, mxid := range s.bot.Config().Bot.OwnerMXIDs {
		if mxid == string(actor) {
			return true
		}
	}
	return false
}

func (s *Service) cooling(roomID id.RoomID, inviter id.UserID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := cooldownKey{roomID, inviter}
	until, ok := s.cooldowns[key]
	if !ok {
		return false
	}
	if !s.now().Before(until) {
		delete(s.cooldowns, key)
		return false
	}
	return true
}

func (s *Service) setCooldown(roomID id.RoomID, inviter id.UserID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.cooldowns) >= 256 {
		for key, until := range s.cooldowns {
			if !now.Before(until) {
				delete(s.cooldowns, key)
			}
		}
	}
	for len(s.cooldowns) >= 4096 {
		for key := range s.cooldowns {
			delete(s.cooldowns, key)
			break
		}
	}
	s.cooldowns[cooldownKey{roomID, inviter}] = now.Add(time.Hour)
}

func contentString(raw json.RawMessage, key string) string {
	v, _ := decodeContent(raw)[key].(string)
	return strings.TrimSpace(v)
}
