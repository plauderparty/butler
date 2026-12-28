// SPDX-License-Identifier: GPL-3.0-or-later

// Package commands implements the framework-owned !butler command surface.
// It parses commands, resolves and expands targets, enforces the feature's
// hardcoded role, prompts in direct chats, invokes feature handlers and sends
// responses through the Matrix outbox.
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

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/spaces"
)

const pendingTTL = 5 * time.Minute

type pendingCommand struct {
	feature string
	command string
	args    []string
	expires time.Time
}

type Router struct {
	bot      *matrix.Bot
	spaces   *spaces.Service
	registry *feature.Registry
	store    *feature.Store
	log      zerolog.Logger

	mu      sync.Mutex
	pending map[id.UserID]pendingCommand
}

func New(bot *matrix.Bot, sp *spaces.Service, registry *feature.Registry, store *feature.Store, log zerolog.Logger) *Router {
	return &Router{
		bot: bot, spaces: sp, registry: registry, store: store,
		log:     log.With().Str("component", "commands").Logger(),
		pending: make(map[id.UserID]pendingCommand),
	}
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
	isDM := info.IsDirect || info.Kind() == pb.RoomTypeDM
	body = strings.TrimSpace(body)

	if strings.HasPrefix(body, "!butler") && (len(body) == len("!butler") || body[len("!butler")] == ' ' || body[len("!butler")] == '\n' || body[len("!butler")] == '\t') {
		r.clearPending(evt.Sender)
		r.handleCommand(ctx, evt, isDM, strings.TrimSpace(strings.TrimPrefix(body, "!butler")))
		return
	}
	if isDM {
		if pending, ok := r.takePending(evt.Sender, time.Now()); ok {
			r.resolveDMReply(ctx, evt, pending, body)
		}
	}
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
	body, _ := raw["body"].(string)
	return body
}

func (r *Router) handleCommand(ctx context.Context, evt *event.Event, isDM bool, text string) {
	args := strings.Fields(text)
	if len(args) == 0 || strings.EqualFold(args[0], "help") {
		r.reply(ctx, evt, r.helpText(args))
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

func (r *Router) dispatchParsed(ctx context.Context, evt *event.Event, isDM bool, featureKey, command string, spec feature.CommandSpec, manifest feature.Manifest, rest []string, explicit *explicitTarget) {
	if explicit != nil {
		target, err := r.resolveTarget(ctx, *explicit)
		if err != nil {
			r.reply(ctx, evt, "Target error: "+err.Error())
			return
		}
		r.execute(ctx, evt, manifest, spec, target, rest)
		return
	}
	if !isDM {
		info, ok := r.bot.RoomInfo(evt.RoomID)
		if !ok || info.Membership != event.MembershipJoin {
			r.reply(ctx, evt, "I am not joined to this room, so I cannot determine a target. Use --space or --room explicitly.")
			return
		}
		target := spaces.Target{Kind: spaces.KindRoom, ID: info.RoomID}
		if info.Kind() == pb.RoomTypeSpace {
			target.Kind = spaces.KindSpace
		}
		r.execute(ctx, evt, manifest, spec, r.expand(ctx, target), rest)
		return
	}
	r.setPending(evt.Sender, pendingCommand{feature: featureKey, command: command, args: rest, expires: time.Now().Add(pendingTTL)})
	r.reply(ctx, evt, r.targetPrompt(evt.Sender, manifest.Name, spec.Targets))
}

func (r *Router) resolveDMReply(ctx context.Context, evt *event.Event, pending pendingCommand, text string) {
	target, err := r.targetFromDMReply(ctx, evt.Sender, pending, strings.TrimSpace(text))
	if err != nil {
		r.setPending(evt.Sender, pending)
		r.reply(ctx, evt, "I could not resolve that target: "+err.Error()+". Please reply with a Space/room ID, alias, or listed number.")
		return
	}
	spec, manifest, ok := r.registry.Command(pending.feature, pending.command)
	if !ok {
		r.reply(ctx, evt, "That command is no longer available.")
		return
	}
	r.execute(ctx, evt, manifest, spec, target, pending.args)
}

func (r *Router) execute(ctx context.Context, evt *event.Event, manifest feature.Manifest, spec feature.CommandSpec, target feature.Target, args []string) {
	if len(spec.Targets) > 0 && !targetAllowed(spec.Targets, target.Kind) {
		need := "a Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "a room"
		}
		r.reply(ctx, evt, fmt.Sprintf("This command requires %s target. Use --space <id-or-alias> or --room <id-or-alias>.", need))
		return
	}
	role := r.spaces.Role(spaces.Target{Kind: target.Kind, ID: target.ID}, evt.Sender)
	if !role.AtLeast(manifest.Role) {
		r.reply(ctx, evt, fmt.Sprintf("Permission denied: %s requires the %s role for this target; you are %s.", manifest.Name, manifest.Role.String(), role.String()))
		return
	}
	info, _ := r.bot.RoomInfo(evt.RoomID)
	cctx := &feature.CommandContext{
		Bot: r.bot, Feature: manifest.Key, Actor: evt.Sender, Role: role,
		SourceRoom: evt.RoomID, InDM: info.IsDirect || info.Kind() == pb.RoomTypeDM,
		Target: target, Args: args,
	}
	resp, err := spec.Handler(ctx, cctx)
	if err != nil {
		r.reply(ctx, evt, "Error: "+err.Error())
		return
	}
	if strings.TrimSpace(resp.Text) != "" {
		r.reply(ctx, evt, resp.Text)
	}
}

func (r *Router) reply(ctx context.Context, evt *event.Event, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if _, err := r.bot.Reply(ctx, evt, text, matrix.SendOptions{Origin: "command"}); err != nil {
		r.log.Warn().Err(err).Str("room_id", string(evt.RoomID)).Msg("failed to reply to command")
	}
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
		return feature.Target{}, fmt.Errorf("Butler is not joined to %s", roomID)
	}
	actual := spaces.KindRoom
	if info.Kind() == pb.RoomTypeSpace {
		actual = spaces.KindSpace
	}
	if explicit.kind == spaces.KindSpace && actual != spaces.KindSpace {
		return feature.Target{}, fmt.Errorf("%s is a room, not a Space", roomID)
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
	if strings.HasPrefix(raw, "#") {
		cli := r.bot.Client()
		if cli == nil {
			return "", errors.New("matrix client is not connected")
		}
		resp, err := cli.ResolveAlias(ctx, id.RoomAlias(raw))
		if err != nil {
			return "", fmt.Errorf("resolve alias %s: %w", raw, err)
		}
		if resp == nil || resp.RoomID == "" {
			return "", fmt.Errorf("alias %s did not resolve", raw)
		}
		return resp.RoomID, nil
	}
	if !strings.HasPrefix(raw, "!") {
		return "", fmt.Errorf("expected a room/Space ID or #alias, got %q", raw)
	}
	return id.RoomID(raw), nil
}

func (r *Router) targetPrompt(actor id.UserID, name string, allowed []spaces.Kind) string {
	candidates := r.candidates(actor, allowed)
	var b strings.Builder
	fmt.Fprintf(&b, "%s needs a target. Which Space or room should it apply to?\n", name)
	if len(candidates) == 0 {
		b.WriteString("Reply with a Space/room ID or #alias.")
		return b.String()
	}
	b.WriteString("Reply with a number, ID, or #alias:\n")
	for i, c := range candidates {
		label := c.info.Name
		if label == "" {
			label = c.info.Alias.String()
		}
		if label == "" {
			label = string(c.info.RoomID)
		}
		fmt.Fprintf(&b, "%d. %s (%s, %s)\n", i+1, label, c.kind, c.info.RoomID)
	}
	return strings.TrimSpace(b.String())
}

type candidate struct {
	info matrix.RoomInfo
	kind spaces.Kind
}

func (r *Router) candidates(actor id.UserID, allowed []spaces.Kind) []candidate {
	seen := map[id.RoomID]bool{}
	out := make([]candidate, 0)
	for _, roomID := range r.bot.RoomIDs() {
		info, ok := r.bot.RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || info.IsDirect || info.Kind() == pb.RoomTypeDM {
			continue
		}
		kind := spaces.KindRoom
		if info.Kind() == pb.RoomTypeSpace {
			kind = spaces.KindSpace
		}
		if len(allowed) > 0 && !targetAllowed(allowed, kind) {
			continue
		}
		if r.spaces.Role(spaces.Target{Kind: kind, ID: info.RoomID}, actor) != access.Owner {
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

func (r *Router) targetFromDMReply(ctx context.Context, actor id.UserID, pending pendingCommand, text string) (feature.Target, error) {
	var allowed []spaces.Kind
	if spec, _, ok := r.registry.Command(pending.feature, pending.command); ok {
		allowed = spec.Targets
	}
	candidates := r.candidates(actor, allowed)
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
		return feature.Target{}, fmt.Errorf("Butler is not joined to %s", roomID)
	}
	kind := spaces.KindRoom
	if info.Kind() == pb.RoomTypeSpace {
		kind = spaces.KindSpace
	}
	return r.expand(ctx, spaces.Target{Kind: kind, ID: roomID}), nil
}

func targetAllowed(allowed []spaces.Kind, kind spaces.Kind) bool {
	for _, k := range allowed {
		if k == kind {
			return true
		}
	}
	return false
}

func (r *Router) helpText(args []string) string {
	var b strings.Builder
	b.WriteString("Butler commands\nUsage: !butler <feature> <command> [--space <id|alias> | --room <id|alias>]\n\nFeatures:\n")
	for _, m := range r.registry.Features() {
		fmt.Fprintf(&b, "- %s: %s (requires %s)\n", m.Key, m.Description, m.Role.String())
	}
	b.WriteString("\nIn a Space chat the current Space and its whole subtree is the default target. In a channel chat only that channel is the default. In a direct chat Butler asks for the target.")
	return b.String()
}

func (r *Router) featureHelp(key string) string {
	m, _ := r.registry.Manifest(key)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s (requires %s)\n", m.Name, m.Description, m.Role.String())
	for _, spec := range r.registry.Commands(key) {
		usage := spec.Usage
		if usage == "" {
			usage = "!butler " + key + " " + spec.Name
		}
		fmt.Fprintf(&b, "- %s: %s\n", usage, spec.Summary)
	}
	return strings.TrimSpace(b.String())
}

func (r *Router) setPending(actor id.UserID, p pendingCommand) {
	r.mu.Lock()
	r.pending[actor] = p
	r.mu.Unlock()
}

func (r *Router) takePending(actor id.UserID, now time.Time) (pendingCommand, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pending[actor]
	if !ok {
		return pendingCommand{}, false
	}
	delete(r.pending, actor)
	if now.After(p.expires) {
		return pendingCommand{}, false
	}
	return p, true
}

func (r *Router) clearPending(actor id.UserID) {
	r.mu.Lock()
	delete(r.pending, actor)
	r.mu.Unlock()
}
