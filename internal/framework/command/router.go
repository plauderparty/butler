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

	mu             sync.Mutex
	pending        map[pendingKey]pendingCommand
	pendingTarget  map[pendingKey]pendingChatTarget
	pendingConfirm map[pendingKey]pendingChatConfirm
	chat           ChatHandler
	now            func() time.Time
}

func New(bot *matrix.Bot, sp *spaces.Service, registry *framework.Registry, log zerolog.Logger) *Router {
	return &Router{
		bot: bot, spaces: sp, registry: registry,
		log:            log.With().Str("component", "commands").Logger(),
		actorLimit:     work.NewRateLimiter(30, 5, 2048),
		roomLimit:      work.NewRateLimiter(60, 10, 1024),
		commandGate:    work.NewCooldownGate(commandCooldown, 4096),
		pending:        make(map[pendingKey]pendingCommand),
		pendingTarget:  make(map[pendingKey]pendingChatTarget),
		pendingConfirm: make(map[pendingKey]pendingChatConfirm),
		now:            time.Now,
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

	if strings.HasPrefix(body, "!butler") && (len(body) == len("!butler") || body[len("!butler")] == ' ' || body[len("!butler")] == '\n' || body[len("!butler")] == '\t') {
		r.clearPending(key)
		if isDM && !r.actorInDM(evt.Sender) {
			r.reply(ctx, evt, "Permission denied: direct commands require an operator or verified target owner.")
			return
		}
		r.handleCommand(ctx, evt, isDM, strings.TrimSpace(strings.TrimPrefix(body, "!butler")))
		return
	}
	if pending, ok := r.takePending(key); ok {
		r.resolvePendingReply(ctx, evt, isDM, pending, body)
		return
	}
	chat := r.chatHandler()
	if chat == nil {
		return
	}
	// A pending chat target/confirmation is answered by the actor with a
	// plain reply, including in group rooms where no new mention is needed.
	if msg, ok := r.followUpMessage(evt, body, isDM); ok {
		chat.Offer(msg)
		return
	}
	msg, ok := r.chatMessage(evt, body, isDM)
	if !ok {
		return
	}
	chat.Offer(msg)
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
	if len(args) == 0 || strings.EqualFold(args[0], "help") {
		r.reply(ctx, evt, r.helpText())
		return
	}
	featureKey := strings.ToLower(args[0])
	if _, ok := r.registry.Manifest(featureKey); !ok {
		r.reply(ctx, evt, fmt.Sprintf("Unknown feature %q. Use !butler help.", featureKey))
		return
	}
	if len(args) < 2 || strings.EqualFold(args[1], "help") {
		if len(args) == 1 {
			if spec, manifest, ok := r.registry.DefaultCommand(featureKey); ok {
				r.dispatch(ctx, evt, isDM, featureKey, spec, manifest, []string{})
				return
			}
		}
		r.reply(ctx, evt, r.featureHelp(featureKey))
		return
	}
	command := strings.ToLower(args[1])
	rawArgs := args[2:]
	spec, manifest, ok := r.registry.Command(featureKey, command)
	if !ok {
		var hasDefault bool
		spec, manifest, hasDefault = r.registry.DefaultCommand(featureKey)
		if !hasDefault {
			r.reply(ctx, evt, fmt.Sprintf("Unknown command %s for %s.\n%s", command, featureKey, r.featureHelp(featureKey)))
			return
		}
		rawArgs = args[1:]
		command = spec.Name
	}
	rest, explicit, err := parseTargetFlags(rawArgs)
	if err != nil {
		r.reply(ctx, evt, err.Error())
		return
	}
	r.dispatchParsed(ctx, evt, isDM, featureKey, command, spec, manifest, rest, explicit)
}

func (r *Router) dispatch(ctx context.Context, evt *event.Event, isDM bool, featureKey string, spec framework.CommandSpec, manifest framework.Manifest, rawArgs []string) {
	rest, explicit, err := parseTargetFlags(rawArgs)
	if err != nil {
		r.reply(ctx, evt, err.Error())
		return
	}
	r.dispatchParsed(ctx, evt, isDM, featureKey, spec.Name, spec, manifest, rest, explicit)
}

func parseCLIArguments(spec framework.CommandSpec, positional []string) (framework.Arguments, error) {
	listIndex := -1
	if len(spec.Parameters) > 0 && spec.Parameters[len(spec.Parameters)-1].Type == framework.ParameterList {
		listIndex = len(spec.Parameters) - 1
	}
	fixed := len(spec.Parameters)
	if listIndex >= 0 {
		fixed = listIndex
	}
	if len(positional) > fixed && listIndex < 0 {
		return nil, errors.New("too many arguments")
	}
	input := make(map[string]string, len(spec.Parameters))
	for i := 0; i < fixed && i < len(positional); i++ {
		input[spec.Parameters[i].Name] = positional[i]
	}
	if listIndex >= 0 && len(positional) > fixed {
		input[spec.Parameters[listIndex].Name] = strings.Join(positional[fixed:], ",")
	}
	return spec.ValidateArguments(input)
}

func (r *Router) dispatchParsed(ctx context.Context, evt *event.Event, isDM bool, featureKey, command string, spec framework.CommandSpec, manifest framework.Manifest, rest []string, explicit *explicitTarget) {
	arguments, err := parseCLIArguments(spec, rest)
	if err != nil {
		r.reply(ctx, evt, fmt.Sprintf("%s\nUsage: %s", err.Error(), commandUsage(featureKey, spec)))
		return
	}
	o, ok := r.originForEvent(evt, isDM)
	if !ok {
		r.reply(ctx, evt, "I am not joined to this room, so I cannot determine a target.")
		return
	}
	if explicit != nil {
		target, err := r.resolveExplicitTarget(ctx, o, *explicit)
		if err != nil {
			r.reply(ctx, evt, "Target error: "+err.Error())
			return
		}
		r.execute(ctx, evt, o, manifest, spec, target, arguments, "command")
		return
	}
	choices := r.commandTargets(o, manifest, spec)
	if len(choices) == 0 {
		r.reply(ctx, evt, r.noTargetReply(o, manifest, spec))
		return
	}
	if !isDM {
		if selected, ok := currentChoice(o, choices); ok {
			r.execute(ctx, evt, o, manifest, spec, r.targetByChoice(ctx, selected), arguments, "command")
			return
		}
		if r.currentKindAllowed(o, spec) {
			// The current room/Space type is the default. Never fall through
			// to a parent Space merely because the actor lacks local authority.
			info, _ := r.bot.RoomInfo(o.RoomID)
			_, problem := r.invocationError(o, manifest, spec, framework.Target{Kind: spaces.KindFor(info), ID: info.RoomID})
			r.reply(ctx, evt, problem)
			return
		}
		if len(choices) == 1 {
			r.execute(ctx, evt, o, manifest, spec, r.targetByChoice(ctx, choices[0]), arguments, "command")
			return
		}
	}
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}
	choices = capChoices(choices)
	if r.setPending(key, pendingCommand{
		feature: manifest.Key, command: spec.Name, arguments: arguments,
		candidates: choices, expires: r.now().Add(pendingTTL),
	}) {
		r.reply(ctx, evt, r.targetPrompt(manifest, spec, choices))
	} else {
		r.reply(ctx, evt, "Too many pending requests. Finish or cancel an earlier request first.")
	}
}

func (r *Router) noTargetReply(o origin, manifest framework.Manifest, spec framework.CommandSpec) string {
	if !o.IsDM {
		for _, loc := range r.locationTargets(o.RoomID) {
			if !r.targetAllowed(spec, loc.Kind) {
				continue
			}
			_, problem := r.invocationError(o, manifest, spec, framework.Target{Kind: loc.Kind, ID: loc.ID})
			if problem != "" {
				return problem
			}
		}
		need := "Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "room"
		}
		return fmt.Sprintf("This command requires a %s target, but this conversation is not inside one. Use a direct chat with Butler to choose an authorized target.", need)
	}
	return fmt.Sprintf("Permission denied: no authorized target is available for %s.", manifest.Name)
}

func (r *Router) resolvePendingReply(ctx context.Context, evt *event.Event, isDM bool, pending pendingCommand, text string) {
	answer := strings.ToLower(strings.TrimSpace(text))
	if answer == "no" || answer == "cancel" {
		r.reply(ctx, evt, "Cancelled.")
		return
	}
	spec, manifest, ok := r.registry.Command(pending.feature, pending.command)
	if !ok {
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
		r.reply(ctx, evt, "I could not resolve that target: "+err.Error()+". Please reply with a listed number, Space/room ID, #alias:server, or cancel.")
		return
	}
	r.execute(ctx, evt, o, manifest, spec, target, pending.arguments, "command")
}

// execute is the single command execution boundary. Every surface reaches it
// only after resolving a target, and it revalidates scope, policy and role
// before the per-actor command gate and feature callback.
func (r *Router) execute(ctx context.Context, evt *event.Event, o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, originLabel string) (string, bool) {
	role, problem := r.invocationError(o, manifest, spec, target)
	if problem != "" {
		return r.send(ctx, evt, problem, originLabel)
	}
	if !r.commandGate.TryStart(string(o.Actor)) {
		return r.send(ctx, evt, "Please wait a second before running another command.", originLabel)
	}
	defer r.commandGate.Finish(string(o.Actor))
	cctx := &framework.CommandContext{
		Feature: manifest.Key, Actor: o.Actor, Role: role,
		SourceRoom: o.RoomID, InDM: o.IsDM, Target: target, Arguments: args,
	}
	runCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	resp, err := spec.Handler(runCtx, cctx)
	if err != nil {
		return r.send(ctx, evt, "Error: "+err.Error(), originLabel)
	}
	if strings.TrimSpace(resp.Text) == "" {
		return "", false
	}
	return r.send(ctx, evt, resp.Text, originLabel)
}

func (r *Router) reply(ctx context.Context, evt *event.Event, text string) {
	r.send(ctx, evt, text, "command")
}

func (r *Router) send(ctx context.Context, evt *event.Event, text, origin string) (string, bool) {
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	if _, err := r.bot.Reply(ctx, evt, text, matrix.SendOptions{Origin: origin}); err != nil {
		r.log.Warn().Err(err).Str("room_id", string(evt.RoomID)).Msg("failed to reply")
		return "", false
	}
	return text, true
}

// SendChatText sends a bounded conversational reply.
func (r *Router) SendChatText(ctx context.Context, evt *event.Event, text string) (string, bool) {
	return r.send(ctx, evt, text, "assistant")
}
