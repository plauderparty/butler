// SPDX-License-Identifier: GPL-3.0-or-later

// Package commands implements the framework-owned !butler command surface and
// the optional natural-language chat bridge. It parses commands, validates
// declared arguments, resolves and expands targets, enforces hardcoded feature
// roles, invokes handlers and sends responses through the Matrix outbox.
package commands

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

const pendingTTL = 5 * time.Minute

type pendingKey struct {
	room  id.RoomID
	actor id.UserID
}

type pendingCommand struct {
	feature   string
	command   string
	arguments feature.Arguments
	expires   time.Time
}

// ChatMessage is an eligible natural-language message admitted by the router.
// Body has mentions removed and whitespace normalised.
type ChatMessage struct {
	Event    *event.Event
	RoomID   id.RoomID
	Actor    id.UserID
	Body     string
	Length   int // visible runes before whitespace normalisation
	IsDM     bool
	Received time.Time
}

// ChatTarget optionally overrides the target inferred from the source room.
type ChatTarget struct {
	Kind      spaces.Kind
	Reference string
}

// ChatAction is the untrusted structured proposal returned by the assistant.
// Arguments are validated before target or permission checks; the assistant
// never supplies command syntax or invokes a handler directly.
type ChatAction struct {
	Feature   string
	Command   string
	Arguments map[string]string
	Target    *ChatTarget
}

// ChatHandler runs the optional model-backed conversation worker. The router
// gates access and owns all execution and pending-action state.
type ChatHandler interface {
	Offer(ChatMessage)
	RecordExchange(roomID id.RoomID, userText, botText string)
}

type preparedCommand struct {
	feature    string
	command    string
	arguments  feature.Arguments
	targetKind spaces.Kind
	targetID   id.RoomID
}

type pendingChatTarget struct {
	action  ChatAction
	expires time.Time
}

type pendingChatConfirm struct {
	prepared preparedCommand
	expires  time.Time
}

type Router struct {
	bot      *matrix.Bot
	spaces   *spaces.Service
	registry *feature.Registry
	log      zerolog.Logger

	mu             sync.Mutex
	pending        map[pendingKey]pendingCommand
	pendingTarget  map[pendingKey]pendingChatTarget
	pendingConfirm map[pendingKey]pendingChatConfirm
	chat           ChatHandler
	now            func() time.Time
}

func New(bot *matrix.Bot, sp *spaces.Service, registry *feature.Registry, log zerolog.Logger) *Router {
	return &Router{
		bot: bot, spaces: sp, registry: registry,
		log:            log.With().Str("component", "commands").Logger(),
		pending:        make(map[pendingKey]pendingCommand),
		pendingTarget:  make(map[pendingKey]pendingChatTarget),
		pendingConfirm: make(map[pendingKey]pendingChatConfirm),
		now:            time.Now,
	}
}

// SetChat enables the optional natural-language bridge. The caller only wires
// this when the assistant is enabled in configuration.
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
	info, _ := r.bot.RoomInfo(evt.RoomID)
	isDM := info.IsDM()
	body = strings.TrimSpace(body)
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}

	if strings.HasPrefix(body, "!butler") && (len(body) == len("!butler") || body[len("!butler")] == ' ' || body[len("!butler")] == '\n' || body[len("!butler")] == '\t') {
		r.clearPending(key)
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

func messageBody(evt *event.Event) string {
	raw := evt.Content.Raw
	if raw == nil {
		return ""
	}
	msgtype, _ := raw["msgtype"].(string)
	if msgtype != "" && msgtype != "m.text" && msgtype != "m.notice" {
		return ""
	}
	// An edit must never be interpreted as a fresh command.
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

// ChatActorAllowed rechecks the hardcoded chat gate. Group chats require a
// moderator or higher role in that room; direct chats retain the existing
// operator or verified-owner admission rule. Command permissions remain a
// separate check on the eventual target.
func (r *Router) ChatActorAllowed(roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if actor == "" || actor == r.bot.UserID() {
		return false
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin || info.IsDM() != isDM {
		return false
	}
	if isDM {
		for _, owner := range r.bot.Config().Bot.OwnerMXIDs {
			if id.UserID(owner) == actor {
				return true
			}
		}
		return r.spaces.OwnsAnyKnownTarget(actor)
	}
	return r.spaces.Role(spaces.Target{Kind: spaces.KindFor(info), ID: roomID}, actor).AtLeast(access.Moderator)
}

func (r *Router) chatMessage(evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.ChatActorAllowed(evt.RoomID, evt.Sender, isDM) {
		return ChatMessage{}, false
	}
	text := expandedBody
	if !isDM {
		if mentionsUser(evt.Content.Raw, r.bot.UserID()) {
			text = r.withoutMention(evt)
		} else if remaining, matched := r.matchChatTrigger(expandedBody); matched {
			text = remaining
		} else {
			return ChatMessage{}, false
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return ChatMessage{}, false
	}
	length := utf8.RuneCountInString(text)
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ChatMessage{}, false
	}
	return ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(),
	}, true
}

func (r *Router) withoutMention(evt *event.Event) string {
	raw := evt.Content.Raw
	body, _ := raw["body"].(string)
	format, _ := raw["format"].(string)
	formatted, _ := raw["formatted_body"].(string)
	text := richtext.TextWithoutUser(body, format, formatted, string(r.bot.UserID()))
	text = stripPlainMention(text, r.bot.UserID(), r.bot.Config().Matrix.DisplayName)
	text = strings.TrimSpace(text)
	return strings.TrimSpace(strings.TrimLeft(text, ":,;-"))
}

func (r *Router) matchChatTrigger(text string) (string, bool) {
	for _, trigger := range r.registry.ChatTriggers() {
		if remaining, matched := trigger.Match(text); matched {
			return remaining, true
		}
	}
	return "", false
}

func mentionsUser(raw map[string]any, userID id.UserID) bool {
	mentions, ok := raw["m.mentions"].(map[string]any)
	if !ok {
		return false
	}
	switch ids := mentions["user_ids"].(type) {
	case []any:
		for _, value := range ids {
			if s, ok := value.(string); ok && s == string(userID) {
				return true
			}
		}
	case []string:
		for _, value := range ids {
			if value == string(userID) {
				return true
			}
		}
	}
	return false
}

func stripPlainMention(text string, bot id.UserID, displayName string) string {
	fields := strings.Fields(text)
	out := make([]string, 0, len(fields))
	removedLabel := false
	for _, field := range fields {
		if field == string(bot) || strings.HasPrefix(field, string(bot)+":") || strings.HasPrefix(field, string(bot)+",") {
			continue
		}
		if !removedLabel {
			label := strings.TrimRight(field, ":,;")
			if displayName != "" && strings.EqualFold(label, displayName) {
				removedLabel = true
				continue
			}
		}
		out = append(out, field)
	}
	return strings.Join(out, " ")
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

func (r *Router) dispatch(ctx context.Context, evt *event.Event, isDM bool, featureKey string, spec feature.CommandSpec, manifest feature.Manifest, rawArgs []string) {
	rest, explicit, err := parseTargetFlags(rawArgs)
	if err != nil {
		r.reply(ctx, evt, err.Error())
		return
	}
	r.dispatchParsed(ctx, evt, isDM, featureKey, spec.Name, spec, manifest, rest, explicit)
}

func parseCLIArguments(spec feature.CommandSpec, positional []string) (feature.Arguments, error) {
	if len(positional) > len(spec.Parameters) {
		return nil, errors.New("too many arguments")
	}
	input := make(map[string]string, len(positional))
	for i, value := range positional {
		input[spec.Parameters[i].Name] = value
	}
	return spec.ValidateArguments(input)
}

func (r *Router) dispatchParsed(ctx context.Context, evt *event.Event, isDM bool, featureKey, command string, spec feature.CommandSpec, manifest feature.Manifest, rest []string, explicit *explicitTarget) {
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
	r.setPending(key, pendingCommand{feature: featureKey, command: command, arguments: arguments, expires: r.now().Add(pendingTTL)})
	r.reply(ctx, evt, r.targetPrompt(evt.Sender, manifest, spec.Targets))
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

func (r *Router) invocationError(spec feature.CommandSpec, manifest feature.Manifest, target feature.Target, actor id.UserID) string {
	if len(spec.Targets) > 0 && !targetAllowed(spec.Targets, target.Kind) {
		need := "a Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "a room"
		}
		return fmt.Sprintf("This command requires %s target. Use --space <id-or-alias> or --room <id-or-alias>.", need)
	}
	role := r.spaces.Role(spaces.Target{Kind: target.Kind, ID: target.ID}, actor)
	if !role.AtLeast(manifest.Role) {
		return fmt.Sprintf("Permission denied: %s requires the %s role for this target; you are %s.", manifest.Name, manifest.Role.String(), role.String())
	}
	return ""
}

func (r *Router) execute(ctx context.Context, evt *event.Event, manifest feature.Manifest, spec feature.CommandSpec, target feature.Target, args feature.Arguments, origin string) (string, bool) {
	if msg := r.invocationError(spec, manifest, target, evt.Sender); msg != "" {
		return r.send(ctx, evt, msg, origin)
	}
	info, _ := r.bot.RoomInfo(evt.RoomID)
	cctx := &feature.CommandContext{
		Bot: r.bot, Feature: manifest.Key, Actor: evt.Sender, Role: r.spaces.Role(spaces.Target{Kind: target.Kind, ID: target.ID}, evt.Sender),
		SourceRoom: evt.RoomID, InDM: info.IsDM(),
		Target: target, Arguments: args,
	}
	resp, err := spec.Handler(ctx, cctx)
	if err != nil {
		return r.send(ctx, evt, "Error: "+err.Error(), origin)
	}
	if strings.TrimSpace(resp.Text) == "" {
		return "", false
	}
	return r.send(ctx, evt, resp.Text, origin)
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

// SendChatText sends a bounded conversational reply. The assistant is
// responsible for sanitising generated text before calling it.
func (r *Router) SendChatText(ctx context.Context, evt *event.Event, text string) (string, bool) {
	return r.send(ctx, evt, text, "assistant")
}

// SubmitChatAction validates an assistant-proposed command, then executes a
// read-only action or records a state-changing action for explicit
// confirmation. It never records history itself; the assistant does that
// after the canonical response is queued.
func (r *Router) SubmitChatAction(ctx context.Context, msg ChatMessage, action ChatAction) (string, bool) {
	spec, manifest, ok := r.registry.Command(action.Feature, action.Command)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", "assistant")
	}
	args, err := spec.ValidateArguments(action.Arguments)
	if err != nil {
		return r.send(ctx, msg.Event, "Invalid arguments: "+err.Error(), "assistant")
	}
	if action.Target != nil {
		if (action.Target.Kind != spaces.KindSpace && action.Target.Kind != spaces.KindRoom) || strings.TrimSpace(action.Target.Reference) == "" {
			return r.send(ctx, msg.Event, "Target error: expected a Space or room reference.", "assistant")
		}
		target, err := r.resolveTarget(ctx, explicitTarget{kind: action.Target.Kind, raw: action.Target.Reference})
		if err != nil {
			return r.send(ctx, msg.Event, "Target error: "+err.Error(), "assistant")
		}
		return r.submitChatTarget(ctx, msg, manifest, spec, args, target)
	}
	if !msg.IsDM {
		info, ok := r.bot.RoomInfo(msg.RoomID)
		if !ok || info.Membership != event.MembershipJoin {
			return r.send(ctx, msg.Event, "I am not joined to this room, so I cannot determine a target.", "assistant")
		}
		target := r.expand(ctx, spaces.Target{Kind: spaces.KindFor(info), ID: info.RoomID})
		return r.submitChatTarget(ctx, msg, manifest, spec, args, target)
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	r.setChatTarget(key, pendingChatTarget{action: action, expires: r.now().Add(pendingTTL)})
	return r.send(ctx, msg.Event, r.targetPrompt(msg.Actor, manifest, spec.Targets), "assistant")
}

func (r *Router) submitChatTarget(ctx context.Context, msg ChatMessage, manifest feature.Manifest, spec feature.CommandSpec, args feature.Arguments, target feature.Target) (string, bool) {
	if problem := r.invocationError(spec, manifest, target, msg.Actor); problem != "" {
		return r.send(ctx, msg.Event, problem, "assistant")
	}
	if spec.Effect == feature.EffectReadOnly {
		return r.execute(ctx, msg.Event, manifest, spec, target, args, "assistant")
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	r.setChatConfirm(key, pendingChatConfirm{
		prepared: preparedCommand{
			feature: manifest.Key, command: spec.Name, arguments: args,
			targetKind: target.Kind, targetID: target.ID,
		},
		expires: r.now().Add(pendingTTL),
	})
	preview := fmt.Sprintf("This changes state. Run: %s\nReply yes to confirm or no to cancel.", concreteUsage(manifest.Key, spec, args, target.Kind, target.ID))
	return r.send(ctx, msg.Event, preview, "assistant")
}

// HandleChatFollowUp consumes a pending DM target selection or confirmation.
// It is called by the assistant worker before availability and model checks so
// an already-validated confirmation does not depend on inference being up.
func (r *Router) HandleChatFollowUp(ctx context.Context, msg ChatMessage) bool {
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if p, ok := r.takeChatConfirm(key); ok {
		answer := strings.ToLower(strings.TrimSpace(msg.Body))
		switch answer {
		case "yes":
			spec, manifest, exists := r.registry.Command(p.prepared.feature, p.prepared.command)
			if !exists {
				return r.recordSend(ctx, msg, "That command is no longer available.")
			}
			target, problem := r.chatTargetByID(ctx, p.prepared.targetKind, p.prepared.targetID)
			if problem != "" {
				return r.recordSend(ctx, msg, problem)
			}
			args, err := spec.ValidateArguments(p.prepared.arguments)
			if err != nil {
				return r.recordSend(ctx, msg, "Invalid arguments: "+err.Error())
			}
			reply, sent := r.execute(ctx, msg.Event, manifest, spec, target, args, "assistant")
			if sent {
				r.record(msg, reply)
			}
			return true
		case "no", "cancel":
			return r.recordSend(ctx, msg, "Cancelled.")
		default:
			// A different request abandons the confirmation and is processed
			// normally by the assistant.
			return false
		}
	}
	if p, ok := r.takeChatTarget(key); ok {
		answer := strings.ToLower(strings.TrimSpace(msg.Body))
		if answer == "no" || answer == "cancel" {
			return r.recordSend(ctx, msg, "Cancelled.")
		}
		spec, manifest, exists := r.registry.Command(p.action.Feature, p.action.Command)
		if !exists {
			return r.recordSend(ctx, msg, "That command is no longer available.")
		}
		target, err := r.targetFromDMReply(ctx, msg.Actor, manifest, spec, strings.TrimSpace(msg.Body))
		if err != nil {
			r.setChatTarget(key, pendingChatTarget{action: p.action, expires: r.now().Add(pendingTTL)})
			return r.recordSend(ctx, msg, "I could not resolve that target: "+err.Error()+". Please reply with a Space/room ID, #alias:server, or listed number.")
		}
		args, err := spec.ValidateArguments(p.action.Arguments)
		if err != nil {
			return r.recordSend(ctx, msg, "Invalid arguments: "+err.Error())
		}
		reply, sent := r.submitChatTarget(ctx, msg, manifest, spec, args, target)
		if sent {
			r.record(msg, reply)
		}
		return true
	}
	return false
}

func (r *Router) recordSend(ctx context.Context, msg ChatMessage, text string) bool {
	reply, sent := r.send(ctx, msg.Event, text, "assistant")
	if sent {
		r.record(msg, reply)
	}
	return true
}

func (r *Router) record(msg ChatMessage, botText string) {
	if chat := r.chatHandler(); chat != nil {
		chat.RecordExchange(msg.RoomID, msg.Body, botText)
	}
}

func (r *Router) chatTargetByID(ctx context.Context, kind spaces.Kind, roomID id.RoomID) (feature.Target, string) {
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return feature.Target{}, fmt.Sprintf("Target error: %s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return feature.Target{}, fmt.Sprintf("Target error: butler is not joined to %s", roomID)
	}
	actual := spaces.KindFor(info)
	if kind == spaces.KindSpace && actual != spaces.KindSpace {
		return feature.Target{}, fmt.Sprintf("Target error: %s is a room, not a Space", roomID)
	}
	if kind == spaces.KindRoom && actual != spaces.KindRoom {
		return feature.Target{}, fmt.Sprintf("Target error: %s is a Space, not a room", roomID)
	}
	return r.expand(ctx, spaces.Target{Kind: actual, ID: roomID}), ""
}

type explicitTarget struct {
	kind spaces.Kind
	raw  string
}

func parseTargetFlags(args []string) ([]string, *explicitTarget, error) {
	rest := make([]string, 0, len(args))
	var target *explicitTarget
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var kind spaces.Kind
		var value string
		switch {
		case arg == "--space" || arg == "--room":
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s requires an ID or alias", arg)
			}
			i++
			value = args[i]
			if arg == "--space" {
				kind = spaces.KindSpace
			} else {
				kind = spaces.KindRoom
			}
		case strings.HasPrefix(arg, "--space="):
			kind, value = spaces.KindSpace, strings.TrimPrefix(arg, "--space=")
		case strings.HasPrefix(arg, "--room="):
			kind, value = spaces.KindRoom, strings.TrimPrefix(arg, "--room=")
		default:
			rest = append(rest, arg)
			continue
		}
		if value == "" {
			return nil, nil, errors.New("empty target")
		}
		if target != nil && (target.kind != kind || target.raw != value) {
			return nil, nil, errors.New("specify only one target (--space or --room)")
		}
		target = &explicitTarget{kind: kind, raw: value}
	}
	return rest, target, nil
}

func (r *Router) resolveTarget(ctx context.Context, explicit explicitTarget) (feature.Target, error) {
	roomID, err := r.resolveRoomID(ctx, explicit.raw)
	if err != nil {
		return feature.Target{}, err
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return feature.Target{}, fmt.Errorf("%s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return feature.Target{}, fmt.Errorf("butler is not joined to %s", roomID)
	}
	actual := spaces.KindFor(info)
	if explicit.kind == spaces.KindSpace && actual != spaces.KindSpace {
		return feature.Target{}, fmt.Errorf("%s is a room, not a Space", roomID)
	}
	if explicit.kind == spaces.KindRoom && actual != spaces.KindRoom {
		return feature.Target{}, fmt.Errorf("%s is a Space, not a room", roomID)
	}
	return r.expand(ctx, spaces.Target{Kind: actual, ID: roomID}), nil
}

func (r *Router) expand(ctx context.Context, target spaces.Target) feature.Target {
	nodes := r.spaces.Tree(ctx, target)
	nodes = append([]spaces.Node(nil), nodes...)
	return feature.Target{Kind: target.Kind, ID: target.ID, Nodes: nodes}
}

func (r *Router) resolveRoomID(ctx context.Context, raw string) (id.RoomID, error) {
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
			return "", fmt.Errorf("invalid room ID %q: use !id:server", raw)
		default:
			return "", fmt.Errorf("expected a room/Space ID or #alias:server, got %q", raw)
		}
	}
	switch identifier.Kind {
	case matrixid.KindRoomAlias:
		cli := r.bot.Client()
		if cli == nil {
			return "", errors.New("matrix client is not connected")
		}
		resp, err := cli.ResolveAlias(ctx, id.RoomAlias(identifier.Raw))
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

func (r *Router) targetPrompt(actor id.UserID, manifest feature.Manifest, allowed []spaces.Kind) string {
	candidates := r.candidates(actor, allowed, manifest.Role)
	var b strings.Builder
	fmt.Fprintf(&b, "%s needs a target. Which Space or room should it apply to?\n", manifest.Name)
	if len(candidates) == 0 {
		b.WriteString("Reply with a Space/room ID or #alias:server.")
		return b.String()
	}
	b.WriteString("Reply with a number, ID, or #alias:server:\n")
	for i, c := range candidates {
		fmt.Fprintf(&b, "%d. %s (%s, %s)\n", i+1, c.info.DisplayName(), c.kind, c.info.RoomID)
	}
	return strings.TrimSpace(b.String())
}

type candidate struct {
	info matrix.RoomInfo
	kind spaces.Kind
}

func (r *Router) candidates(actor id.UserID, allowed []spaces.Kind, required access.Role) []candidate {
	seen := map[id.RoomID]bool{}
	out := make([]candidate, 0)
	for _, roomID := range r.bot.RoomIDs() {
		info, ok := r.bot.RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || info.IsDM() {
			continue
		}
		kind := spaces.KindFor(info)
		if len(allowed) > 0 && !targetAllowed(allowed, kind) {
			continue
		}
		if !r.spaces.Role(spaces.Target{Kind: kind, ID: info.RoomID}, actor).AtLeast(required) {
			continue
		}
		if seen[info.RoomID] {
			continue
		}
		seen[info.RoomID] = true
		out = append(out, candidate{info: info, kind: kind})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].kind != out[j].kind {
			return out[i].kind == spaces.KindSpace
		}
		return out[i].info.RoomID < out[j].info.RoomID
	})
	if len(out) > 15 {
		out = out[:15]
	}
	return out
}

func (r *Router) targetFromDMReply(ctx context.Context, actor id.UserID, manifest feature.Manifest, spec feature.CommandSpec, text string) (feature.Target, error) {
	candidates := r.candidates(actor, spec.Targets, manifest.Role)
	if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= len(candidates) {
		c := candidates[n-1]
		return r.expand(ctx, spaces.Target{Kind: c.kind, ID: c.info.RoomID}), nil
	}
	roomID, err := r.resolveRoomID(ctx, text)
	if err != nil {
		return feature.Target{}, err
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return feature.Target{}, fmt.Errorf("%s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return feature.Target{}, fmt.Errorf("butler is not joined to %s", roomID)
	}
	return r.expand(ctx, spaces.Target{Kind: spaces.KindFor(info), ID: roomID}), nil
}

func targetAllowed(allowed []spaces.Kind, kind spaces.Kind) bool {
	for _, k := range allowed {
		if k == kind {
			return true
		}
	}
	return false
}

func commandUsage(featureKey string, spec feature.CommandSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "!butler %s %s", featureKey, spec.Name)
	for _, p := range spec.Parameters {
		value := p.Name
		if p.Type == feature.ParameterEnum {
			value = strings.Join(p.Values, "|")
		}
		if p.Required {
			if p.Type == feature.ParameterEnum && len(p.Values) == 1 {
				b.WriteString(" " + p.Values[0])
			} else {
				b.WriteString(" <" + value + ">")
			}
			continue
		}
		if p.Type == feature.ParameterEnum && len(p.Values) == 1 {
			b.WriteString(" [" + p.Values[0] + "]")
		} else {
			b.WriteString(" [" + value + "]")
		}
	}
	switch {
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindSpace:
		b.WriteString(" [--space <id|alias>]")
	case len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom:
		b.WriteString(" [--room <id|alias>]")
	default:
		b.WriteString(" [--space <id|alias> | --room <id|alias>]")
	}
	return b.String()
}

func concreteUsage(featureKey string, spec feature.CommandSpec, args feature.Arguments, kind spaces.Kind, roomID id.RoomID) string {
	var b strings.Builder
	fmt.Fprintf(&b, "!butler %s %s", featureKey, spec.Name)
	for _, p := range spec.Parameters {
		if value := args.String(p.Name); value != "" {
			b.WriteString(" " + value)
		}
	}
	if kind == spaces.KindSpace {
		b.WriteString(" --space " + string(roomID))
	} else {
		b.WriteString(" --room " + string(roomID))
	}
	return b.String()
}

func (r *Router) helpText() string {
	var b strings.Builder
	b.WriteString("Butler commands\nUsage: !butler <feature> <command> [--space <id|alias> | --room <id|alias>]\n\nFeatures:\n")
	for _, m := range r.registry.Features() {
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", m.Key, m.Description, m.Role.String())
	}
	b.WriteString("\nIn a Space chat the current Space and its whole subtree is the default target. In a channel chat only that channel is the default. In a direct chat Butler asks for the target.")
	b.WriteString("\nAliases must include their server (#alias:server). Matrix room and user mentions from rich-text clients are resolved through their link targets.")
	return b.String()
}

func (r *Router) featureHelp(key string) string {
	m, _ := r.registry.Manifest(key)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s (requires %s)\n", m.Name, m.Description, m.Role.String())
	for _, spec := range r.registry.Commands(key) {
		fmt.Fprintf(&b, "- %s: %s\n", commandUsage(key, spec), spec.Summary)
	}
	return strings.TrimSpace(b.String())
}

func (r *Router) setPending(key pendingKey, p pendingCommand) {
	r.mu.Lock()
	r.pending[key] = p
	r.mu.Unlock()
}

func (r *Router) takePending(key pendingKey) (pendingCommand, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pending[key]
	if !ok {
		return pendingCommand{}, false
	}
	delete(r.pending, key)
	if r.now().After(p.expires) {
		return pendingCommand{}, false
	}
	return p, true
}

func (r *Router) clearPending(key pendingKey) {
	r.mu.Lock()
	delete(r.pending, key)
	delete(r.pendingTarget, key)
	delete(r.pendingConfirm, key)
	r.mu.Unlock()
}

func (r *Router) setChatTarget(key pendingKey, p pendingChatTarget) {
	r.mu.Lock()
	delete(r.pendingConfirm, key)
	r.pendingTarget[key] = p
	r.mu.Unlock()
}

func (r *Router) takeChatTarget(key pendingKey) (pendingChatTarget, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pendingTarget[key]
	if !ok {
		return pendingChatTarget{}, false
	}
	delete(r.pendingTarget, key)
	if r.now().After(p.expires) {
		return pendingChatTarget{}, false
	}
	return p, true
}

func (r *Router) setChatConfirm(key pendingKey, p pendingChatConfirm) {
	r.mu.Lock()
	delete(r.pendingTarget, key)
	r.pendingConfirm[key] = p
	r.mu.Unlock()
}

func (r *Router) takeChatConfirm(key pendingKey) (pendingChatConfirm, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pendingConfirm[key]
	if !ok {
		return pendingChatConfirm{}, false
	}
	delete(r.pendingConfirm, key)
	if r.now().After(p.expires) {
		return pendingChatConfirm{}, false
	}
	return p, true
}
