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
	access "github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/framework/work"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

const commandTimeout = 2 * time.Minute

type Router struct {
	bot      *matrix.Bot
	spaces   *spaces.Service
	registry *framework.Registry
	log      zerolog.Logger

	actorLimit *work.RateLimiter
	roomLimit  *work.RateLimiter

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
		pending:        make(map[pendingKey]pendingCommand),
		pendingTarget:  make(map[pendingKey]pendingChatTarget),
		pendingConfirm: make(map[pendingKey]pendingChatConfirm),
		now:            time.Now,
	}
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
	if isDM {
		if pending, ok := r.takePending(key); ok {
			r.resolveDMReply(ctx, evt, pending, body)
			return
		}
	}
	chat := r.chatHandler()
	if chat == nil {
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

// ChatActorAllowed applies the admission gate for natural-language chat.
// Direct chats require an operator or a verified owner of a known target.
// Group chats require the sender to be allowed to use at least one chat-enabled
// feature in the current room scope; individual command permissions and
// channel policies are still enforced per feature.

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
	if len(positional) > len(spec.Parameters) {
		return nil, errors.New("too many arguments")
	}
	input := make(map[string]string, len(positional))
	for i, value := range positional {
		input[spec.Parameters[i].Name] = value
	}
	return spec.ValidateArguments(input)
}

func (r *Router) dispatchParsed(ctx context.Context, evt *event.Event, isDM bool, featureKey, command string, spec framework.CommandSpec, manifest framework.Manifest, rest []string, explicit *explicitTarget) {
	arguments, err := parseCLIArguments(spec, rest)
	if err != nil {
		r.reply(ctx, evt, fmt.Sprintf("%s\nUsage: %s", err.Error(), commandUsage(featureKey, spec)))
		return
	}
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}
	if explicit != nil {
		target, err := r.resolveTarget(ctx, *explicit)
		if err != nil {
			r.reply(ctx, evt, "Target error: "+err.Error())
			return
		}
		r.execute(ctx, evt, manifest, spec, target, arguments, "command")
		return
	}
	if !isDM {
		info, ok := r.bot.RoomInfo(evt.RoomID)
		if !ok || info.Membership != event.MembershipJoin {
			r.reply(ctx, evt, "I am not joined to this room, so I cannot determine a target. Use --space or --room explicitly.")
			return
		}
		target := spaces.Target{Kind: spaces.KindFor(info), ID: info.RoomID}
		r.execute(ctx, evt, manifest, spec, r.expand(ctx, target), arguments, "command")
		return
	}
	if r.setPending(key, pendingCommand{feature: featureKey, command: command, arguments: arguments, expires: r.now().Add(pendingTTL)}) {
		r.reply(ctx, evt, r.targetPrompt(evt.Sender, manifest, spec))
	} else {
		r.reply(ctx, evt, "Too many pending requests. Finish or cancel an earlier request first.")
	}
}

func (r *Router) resolveDMReply(ctx context.Context, evt *event.Event, pending pendingCommand, text string) {
	spec, manifest, ok := r.registry.Command(pending.feature, pending.command)
	if !ok {
		r.reply(ctx, evt, "That command is no longer available.")
		return
	}
	target, err := r.targetFromDMReply(ctx, evt.Sender, manifest, spec, strings.TrimSpace(text))
	if err != nil {
		key := pendingKey{room: evt.RoomID, actor: evt.Sender}
		pending.expires = r.now().Add(pendingTTL)
		r.setPending(key, pending)
		r.reply(ctx, evt, "I could not resolve that target: "+err.Error()+". Please reply with a Space/room ID, #alias:server, or listed number.")
		return
	}
	r.execute(ctx, evt, manifest, spec, target, pending.arguments, "command")
}

func (r *Router) invocationError(spec framework.CommandSpec, manifest framework.Manifest, target framework.Target, actor id.UserID, sourceRoom id.RoomID, isDM bool) string {
	if len(spec.Targets) > 0 && !targetAllowed(spec.Targets, target.Kind) {
		need := "a Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "a room"
		}
		return fmt.Sprintf("This command requires %s target. Use --space <id-or-alias> or --room <id-or-alias>.", need)
	}
	if !isDM {
		if ok, reason := r.channelPolicy(manifest, sourceRoom, spec.Name, false); !ok {
			return "Permission denied: " + reason + "."
		}
	}
	required := spec.MinimumRole(manifest)
	role := r.roleFor(actor, target.Kind, target.ID, spec)
	if !role.AtLeast(required) {
		return fmt.Sprintf("Permission denied: %s requires the %s role for this target; you are %s.", manifest.Name, required.String(), role.String())
	}
	return ""
}

func (r *Router) execute(ctx context.Context, evt *event.Event, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, origin string) (string, bool) {
	info, _ := r.bot.RoomInfo(evt.RoomID)
	isDM := info.IsDM()
	if msg := r.invocationError(spec, manifest, target, evt.Sender, evt.RoomID, isDM); msg != "" {
		return r.send(ctx, evt, msg, origin)
	}
	cctx := &framework.CommandContext{
		Feature: manifest.Key, Actor: evt.Sender,
		Role:       r.roleFor(evt.Sender, target.Kind, target.ID, spec),
		SourceRoom: evt.RoomID, InDM: isDM, Target: target, Arguments: args,
	}
	runCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	resp, err := spec.Handler(runCtx, cctx)
	if err != nil {
		return r.send(ctx, evt, "Error: "+err.Error(), origin)
	}
	if strings.TrimSpace(resp.Text) == "" {
		return "", false
	}
	return r.send(ctx, evt, resp.Text, origin)
}

func (r *Router) roleFor(actor id.UserID, kind spaces.Kind, roomID id.RoomID, spec framework.CommandSpec) access.Role {
	if kind == spaces.KindRoom && spec.UsesLocalRoomAuthority() {
		return r.spaces.LocalRole(roomID, actor)
	}
	return r.spaces.Role(spaces.Target{Kind: kind, ID: roomID}, actor)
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

// SubmitChatAction validates an assistant-proposed command against the same
