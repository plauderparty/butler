// SPDX-License-Identifier: GPL-3.0-or-later

// Package command implements the framework-owned !butler command surface and
// the boundary for optional natural-language chat.
package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/work"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

const (
	commandTimeout  = 2 * time.Minute
	commandCooldown = time.Second
)

type Router struct {
	bot      *matrix.Bot
	spaces   *spaces.Service
	registry *framework.Registry
	log      zerolog.Logger

	actorLimit  *work.RateLimiter
	roomLimit   *work.RateLimiter
	commandGate *work.CooldownGate

	mu      sync.Mutex
	pending map[pendingKey]pendingFlow
	chat    ChatHandler
	now     func() time.Time
}

func New(bot *matrix.Bot, sp *spaces.Service, registry *framework.Registry, log zerolog.Logger) *Router {
	return &Router{
		bot: bot, spaces: sp, registry: registry,
		log:         log.With().Str("component", "commands").Logger(),
		actorLimit:  work.NewRateLimiter(30, 5, 2048),
		roomLimit:   work.NewRateLimiter(60, 10, 1024),
		commandGate: work.NewCooldownGate(commandCooldown, 4096),
		pending:     make(map[pendingKey]pendingFlow),
		now:         time.Now,
	}
}

// SetNow controls time for pending expiry and command cooldowns. It exists for
// deterministic tests, matching the framework RateLimiter helper.
func (r *Router) SetNow(fn func() time.Time) {
	r.mu.Lock()
	r.now = fn
	r.mu.Unlock()
	r.commandGate.SetNow(fn)
}

// SetChat enables the optional natural-language bridge.
func (r *Router) SetChat(h ChatHandler) {
	r.mu.Lock()
	r.chat = h
	r.mu.Unlock()
}

func (r *Router) chatHandler() ChatHandler {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chat
}

// HandleMatrixEvent implements matrix.Sink.
func (r *Router) HandleMatrixEvent(ctx context.Context, evt *event.Event) {
	if evt == nil || evt.Sender == r.bot.UserID() {
		return
	}
	if r.bot.IsProtectedRoom(evt.RoomID) || r.bot.IsProtectedUser(evt.Sender) {
		return
	}
	if r.bot.Ready() && r.bot.Client() != nil {
		if protected, err := r.bot.HasProtectedMember(ctx, evt.RoomID); err != nil || protected {
			return
		}
	}
	body := messageBody(evt)
	if body == "" {
		return
	}
	if !r.allowEvent(evt.RoomID, evt.Sender) {
		r.log.Debug().Str("room_id", string(evt.RoomID)).Str("actor", string(evt.Sender)).Msg("rate limit exceeded; dropping message")
		return
	}
	info, _ := r.bot.RoomInfo(evt.RoomID)
	isDM := info.IsDM()
	body = strings.TrimSpace(body)
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}

	if spec, manifest, args, ok := r.registry.ParseShorthand(body); ok {
		r.clearPending(key)
		if r.allowDirectCommand(ctx, evt, isDM) {
			r.dispatchParsed(ctx, evt, isDM, spec, manifest, args, nil)
		}
		return
	}

	if commandText, ok := r.registry.CanonicalCommand(body); ok {
		r.clearPending(key)
		if r.allowDirectCommand(ctx, evt, isDM) {
			r.handleCommand(ctx, evt, isDM, commandText)
		}
		return
	}
	if flow, ok := r.peekPending(key); ok && flow.surface == surfaceCommand {
		if flow, ok = r.takePending(key); ok {
			r.resolvePendingReply(ctx, evt, isDM, flow, body)
			return
		}
	}
	if r.registry != nil {
		for _, followUp := range r.registry.FollowUps() {
			if followUp.Handler == nil {
				continue
			}
			if handled, reply := followUp.Handler(ctx, evt.Sender, evt.RoomID, body); handled {
				if strings.TrimSpace(reply) != "" {
					r.reply(ctx, evt, reply)
				}
				return
			}
		}
	}
	chat := r.chatHandler()
	if chat == nil {
		return
	}
	// A pending chat prompt is answered by the actor with a plain reply,
	// including in group rooms where no new mention is needed. Clarification
	// replies still pass through model admission and consume the pending note
	// only once they are accepted.
	if msg, ok := r.followUpMessage(evt, body, isDM); ok {
		if chat.Offer(msg) && msg.Clarification != nil {
			r.clearClarification(key, *msg.Clarification)
		}
		return
	}
	msg, ok := r.chatMessage(ctx, evt, body, isDM)
	if !ok {
		return
	}
	chat.Offer(msg)
}

// allowDirectCommand applies the direct-chat participant check shared by
// canonical commands and shorthands. Explicit command handling returns before
// the assistant path, so command messages never reach the model.
func (r *Router) allowDirectCommand(ctx context.Context, evt *event.Event, isDM bool) bool {
	if !isDM || r.actorInDM(evt.Sender) {
		return true
	}
	r.reply(ctx, evt, "Permission denied: direct commands require an operator or verified target owner.")
	return false
}

func (r *Router) allowEvent(roomID id.RoomID, actor id.UserID) bool {
	if !r.actorLimit.Allow(string(actor)) {
		return false
	}
	return r.roomLimit.Allow(string(roomID))
}

func messageBody(evt *event.Event) string {
	raw := evt.Content.Raw
	if raw == nil {
		return ""
	}
	msgtype, _ := raw["msgtype"].(string)
	if msgtype != "" && msgtype != "m.text" && msgtype != "m.notice" {
		return ""
	}
	if relates, ok := raw["m.relates_to"].(map[string]any); ok {
		if relType, _ := relates["rel_type"].(string); relType == "m.replace" {
			return ""
		}
	}
	body, _ := raw["body"].(string)
	format, _ := raw["format"].(string)
	formatted, _ := raw["formatted_body"].(string)
	return richtext.Text(body, format, formatted)
}

func (r *Router) handleCommand(ctx context.Context, evt *event.Event, isDM bool, text string) {
	args := strings.Fields(text)
	if len(args) == 0 {
		r.reply(ctx, evt, r.helpText(isDM))
		return
	}
	if strings.EqualFold(args[0], "help") {
		if len(args) == 1 {
			r.reply(ctx, evt, r.helpText(isDM))
			return
		}
		r.reply(ctx, evt, r.pathHelp(args[1:], isDM))
		return
	}
	if len(args) > 1 && strings.EqualFold(args[1], "help") {
		r.reply(ctx, evt, r.pathHelp(args[:1], isDM))
		return
	}
	if spec, manifest, consumed, ok := r.registry.MatchCommand(args); ok {
		r.dispatchParsed(ctx, evt, isDM, spec, manifest, args[consumed:], nil)
		return
	}
	if group, ok := r.registry.MatchGroup(args); ok {
		if spec, manifest, ok := r.registry.DefaultCommandAt(group); ok {
			r.dispatchParsed(ctx, evt, isDM, spec, manifest, args[len(group):], nil)
			return
		}
		if len(args) == len(group) {
			r.reply(ctx, evt, r.pathHelp(group, isDM))
			return
		}
		r.reply(ctx, evt, fmt.Sprintf("Unknown command %q under %s.\n%s",
			strings.Join(args[len(group):], " "), strings.Join(group, " "), r.pathHelp(group, isDM)))
		return
	}
	if _, ok := r.registry.Manifest(args[0]); ok {
		r.reply(ctx, evt, r.featureHelp(args[0], isDM))
		return
	}
	r.reply(ctx, evt, fmt.Sprintf("Unknown command %q. Use !butler help.", strings.Join(args, " ")))
}

func parseCLIArguments(spec framework.CommandSpec, positional []string) (framework.Arguments, error) {
	tailIndex := -1
	if len(spec.Parameters) > 0 {
		last := spec.Parameters[len(spec.Parameters)-1].Type
		if last == framework.ParameterList || last == framework.ParameterText {
			tailIndex = len(spec.Parameters) - 1
		}
	}
	fixed := len(spec.Parameters)
	if tailIndex >= 0 {
		fixed = tailIndex
	}
	if len(positional) > fixed && tailIndex < 0 {
		return nil, errors.New("too many arguments")
	}
	input := make(map[string]string, len(spec.Parameters))
	for i := 0; i < fixed && i < len(positional); i++ {
		input[spec.Parameters[i].Name] = positional[i]
	}
	if tailIndex >= 0 && len(positional) > fixed {
		separator := ","
		if spec.Parameters[tailIndex].Type == framework.ParameterText {
			separator = " "
		}
		input[spec.Parameters[tailIndex].Name] = strings.Join(positional[fixed:], separator)
	}
	return spec.ValidateArguments(input)
}

func (r *Router) dispatchParsed(ctx context.Context, evt *event.Event, isDM bool, spec framework.CommandSpec, manifest framework.Manifest, rest []string, _ *explicitTarget) {
	if spec.DirectOnly && !isDM {
		r.reply(ctx, evt, "This command is only available in a direct chat with Butler.")
		return
	}
	flagLimit := -1
	if len(spec.Parameters) > 0 {
		last := spec.Parameters[len(spec.Parameters)-1].Type
		if last == framework.ParameterList || last == framework.ParameterText {
			flagLimit = len(spec.Parameters) - 1
		}
	}
	rest, explicit, err := parseTargetFlags(rest, flagLimit)
	if err != nil {
		r.reply(ctx, evt, err.Error())
		return
	}
	arguments, err := parseCLIArguments(spec, rest)
	if err != nil {
		r.reply(ctx, evt, fmt.Sprintf("%s\nUsage: %s", err.Error(), commandUsage(spec)))
		return
	}
	o, ok := r.originForEvent(evt, isDM)
	if !ok {
		r.reply(ctx, evt, "I am not joined to this room, so I cannot determine a target.")
		return
	}
	if explicit != nil && spec.ContextOnly {
		r.reply(ctx, evt, "This command uses the room where it is sent and does not accept --space or --room.")
		return
	}
	if explicit != nil {
		target, err := r.resolveRawTarget(ctx, o, &explicit.kind, explicit.raw)
		if err != nil {
			r.reply(ctx, evt, "Target error: "+err.Error())
			return
		}
		r.execute(ctx, evt, o, manifest, spec, target, arguments, surfaceCommand)
		return
	}
	plan, err := r.planTargetChoices(ctx, o, manifest, spec, surfaceCommand, arguments)
	if err != nil {
		r.reply(ctx, evt, "Error: "+err.Error())
		return
	}
	if plan.problem != "" {
		r.reply(ctx, evt, plan.problem)
		return
	}
	if plan.hasTarget {
		r.execute(ctx, evt, o, manifest, spec, plan.target, arguments, surfaceCommand)
		return
	}
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}
	choices := capChoices(plan.choices)
	if r.setPending(key, pendingFlow{
		kind: pendingTarget, surface: surfaceCommand,
		feature: manifest.Key, command: spec.ID(), arguments: arguments,
		candidates: choices, expires: r.now().Add(pendingTTL),
	}) {
		r.reply(ctx, evt, targetPrompt(manifest, choices))
	} else {
		r.reply(ctx, evt, "Too many pending requests. Finish or cancel an earlier request first.")
	}
}

func (r *Router) resolvePendingReply(ctx context.Context, evt *event.Event, isDM bool, pending pendingFlow, text string) {
	answer := strings.ToLower(strings.TrimSpace(text))
	if answer == "no" || answer == "cancel" {
		r.reply(ctx, evt, "Cancelled.")
		return
	}
	spec, manifest, ok := r.registry.Command(pending.command)
	if !ok || manifest.Key != pending.feature {
		r.reply(ctx, evt, "That command is no longer available.")
		return
	}
	o, ok := r.originForEvent(evt, isDM)
	if !ok {
		r.reply(ctx, evt, "I am not joined to this room anymore.")
		return
	}
	target, err := r.resolveTargetReply(ctx, o, strings.TrimSpace(text), pending.candidates)
	if err != nil {
		key := pendingKey{room: evt.RoomID, actor: evt.Sender}
		pending.expires = r.now().Add(pendingTTL)
		r.setPending(key, pending)
		r.reply(ctx, evt, targetFollowUpError(err))
		return
	}
	r.execute(ctx, evt, o, manifest, spec, target, pending.arguments, surfaceCommand)
}

// execute is the single command execution boundary. Every surface reaches it
// only after resolving a target, and it revalidates scope, policy, role and
// chat visibility before the per-actor command gate and feature callback.
func (r *Router) execute(ctx context.Context, evt *event.Event, o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, surface commandSurface) (string, bool) {
	role, problem := r.authorizationError(ctx, o, manifest, spec, target, args, surface)
	if problem != "" {
		return r.send(ctx, evt, problem, surface.origin())
	}
	cctx := r.commandContext(ctx, o, manifest, spec, target, args, role)
	if surface.chat() && spec.Applicable != nil && !spec.Applicable(ctx, cctx) {
		return r.send(ctx, evt, "That action is no longer available for this target.", surface.origin())
	}
	if !r.commandGate.TryStart(string(o.Actor)) {
		return r.send(ctx, evt, "Please wait a second before running another command.", surface.origin())
	}
	defer r.commandGate.Finish(string(o.Actor))
	runCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if err := invokePreflight(runCtx, spec, cctx); err != nil {
		return r.send(ctx, evt, "Error: "+err.Error(), surface.origin())
	}
	resp, err := spec.Handler(runCtx, cctx)
	if err != nil {
		return r.send(ctx, evt, "Error: "+err.Error(), surface.origin())
	}
	if strings.TrimSpace(resp.Text) == "" {
		return "", false
	}
	return r.send(ctx, evt, resp.Text, surface.origin())
}

func (r *Router) reply(ctx context.Context, evt *event.Event, text string) {
	r.send(ctx, evt, text, surfaceCommand.origin())
}

func (r *Router) send(ctx context.Context, evt *event.Event, text, origin string) (string, bool) {
	if strings.TrimSpace(text) == "" || evt == nil || r.bot.IsProtectedRoom(evt.RoomID) || r.bot.IsProtectedUser(evt.Sender) {
		return "", false
	}
	if r.bot.Ready() && r.bot.Client() != nil {
		if protected, err := r.bot.HasProtectedMember(ctx, evt.RoomID); err != nil || protected {
			return "", false
		}
	}
	if origin == surfaceAssistant.origin() {
		if turn := chatTurnFromContext(ctx); turn != nil {
			if claimed, err := turn.respond(ctx, text); claimed {
				if err == nil {
					return text, true
				}
				r.log.Warn().Err(err).Str("room_id", string(evt.RoomID)).Msg("failed to replace temporary assistant message; sending normally")
			}
		}
	}
	if _, err := r.bot.Reply(ctx, evt, text, matrix.SendOptions{Origin: origin}); err != nil {
		r.log.Warn().Err(err).Str("room_id", string(evt.RoomID)).Msg("failed to reply")
		return "", false
	}
	return text, true
}

// SendChatText sends a bounded conversational reply.
func (r *Router) SendChatText(ctx context.Context, evt *event.Event, text string) (string, bool) {
	return r.send(ctx, evt, text, surfaceAssistant.origin())
}
