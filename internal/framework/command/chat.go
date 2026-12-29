// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

// ChatActorAllowed applies the admission gate for natural-language chat.
// Direct chats require an operator or a verified owner of a known target.
// Group chats require the sender to be allowed to use at least one chat-enabled
// feature in the current room scope; individual command permissions and
// channel policies are still enforced per feature.
func (r *Router) chatActorBase(roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if actor == "" || actor == r.bot.UserID() {
		return false
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin || info.IsDM() != isDM {
		return false
	}
	return !isDM || r.actorInDM(actor)
}

func (r *Router) ChatActorAllowed(roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if !r.chatActorBase(roomID, actor, isDM) {
		return false
	}
	if isDM {
		return true
	}
	for _, manifest := range r.registry.Features() {
		if r.featureChatAvailable(manifest, roomID, actor, isDM) {
			return true
		}
	}
	return false
}

// ChatView builds the exact capability view the model may propose actions in.
// A command is listed only when it is enabled for chat at this location and
// the actor has at least one concrete, authorized target for it.
func (r *Router) ChatView(msg ChatMessage) ChatView {
	view := ChatView{InDM: msg.IsDM, Feature: msg.Feature, RoomID: msg.RoomID, Actor: msg.Actor}
	seenFeatures := make(map[string]bool)
	modes := make(map[framework.ChatMode]bool)
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	for _, manifest := range r.registry.Features() {
		if msg.Feature != "" && manifest.Key != msg.Feature {
			continue
		}
		if !r.chatFeatureAllowed(manifest, msg.RoomID, msg.IsDM) {
			continue
		}
		added := false
		for _, spec := range r.registry.Commands(manifest.Key) {
			if spec.HiddenFromChat {
				continue
			}
			choices, ok := r.chatChoices(manifest, spec, o)
			if !ok {
				continue
			}
			view.Commands = append(view.Commands, ChatCommand{
				Feature:    manifest.Key,
				Command:    spec.Name,
				Summary:    spec.Summary,
				Parameters: append([]framework.Parameter(nil), spec.Parameters...),
				Effect:     spec.Effect,
				Where:      r.commandAvailability(o, spec, choices),
			})
			added = true
		}
		if added {
			if !seenFeatures[manifest.Key] {
				seenFeatures[manifest.Key] = true
				view.Features = append(view.Features, manifest.Key)
			}
			modes[manifest.Chat.Mode] = true
		}
	}
	if len(view.Features) == 0 {
		return view
	}
	if msg.Feature != "" {
		if m, ok := r.registry.Manifest(msg.Feature); ok {
			view.Mode = m.Chat.Mode
		}
	} else if len(modes) == 1 && modes[framework.ChatShared] {
		view.Mode = framework.ChatShared
	} else {
		// Fail closed to private per-requester context whenever any eligible
		// feature did not explicitly opt into shared room history.
		view.Mode = framework.ChatOriginator
	}
	sort.Strings(view.Features)
	return view
}

func (r *Router) chatFeatureAllowed(manifest framework.Manifest, roomID id.RoomID, isDM bool) bool {
	if !manifest.Chat.Enabled() {
		return false
	}
	if isDM {
		return true
	}
	ok, _ := r.channelPolicy(manifest, roomID, "", true)
	return ok
}

func (r *Router) featureChatAvailable(manifest framework.Manifest, roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if !r.chatFeatureAllowed(manifest, roomID, isDM) {
		return false
	}
	o := origin{Actor: actor, RoomID: roomID, IsDM: isDM}
	for _, spec := range r.registry.Commands(manifest.Key) {
		if spec.HiddenFromChat {
			continue
		}
		if _, ok := r.chatChoices(manifest, spec, o); ok {
			return true
		}
	}
	return false
}

// chatChoices returns the authorized target choices for one chat-exposed
// command in this origin. It applies channel policy and the actor's Matrix
// role at each target, but not source-room feature chat policy (checked by the
// caller before building a view or handling an invocation).
func (r *Router) chatChoices(manifest framework.Manifest, spec framework.CommandSpec, o origin) ([]targetChoice, bool) {
	if !o.valid() {
		return nil, false
	}
	if o.IsDM {
		if !r.actorInDM(o.Actor) {
			return nil, false
		}
	} else {
		info, ok := r.bot.RoomInfo(o.RoomID)
		if !ok || info.Membership != event.MembershipJoin {
			return nil, false
		}
		if ok, _ := r.channelPolicy(manifest, o.RoomID, spec.Name, false); !ok {
			return nil, false
		}
	}
	choices := r.commandTargets(o, manifest, spec)
	return choices, len(choices) > 0
}

// chatCommandChoices includes the chat-only feature and visibility checks in
// addition to the shared target scope used by the filtered tool view.
func (r *Router) chatCommandChoices(manifest framework.Manifest, spec framework.CommandSpec, o origin) ([]targetChoice, bool) {
	if spec.HiddenFromChat || !r.chatFeatureAllowed(manifest, o.RoomID, o.IsDM) {
		return nil, false
	}
	return r.chatChoices(manifest, spec, o)
}

func (r *Router) chatMessage(evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.chatActorBase(evt.RoomID, evt.Sender, isDM) {
		return ChatMessage{}, false
	}
	text := expandedBody
	featureScope := ""
	if !isDM {
		if mentionsUser(evt.Content.Raw, r.bot.UserID()) {
			text = r.withoutMention(evt)
		} else if remaining, feature, matched := r.matchChatTrigger(expandedBody, evt.RoomID, evt.Sender); matched {
			text = remaining
			featureScope = feature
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
	msg := ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(), Feature: featureScope,
	}
	view := r.ChatView(msg)
	if len(view.Features) == 0 || view.Mode == framework.ChatDisabled {
		return ChatMessage{}, false
	}
	msg.Mode = view.Mode
	msg.Conversation = ConversationKey(msg, view.Mode)
	return msg, true
}

// followUpMessage builds the trusted message for a plain reply to a pending
// Butler prompt. Group replies do not need a mention because the actor is
// answering a prompt that Butler addressed to that actor in this room.
func (r *Router) followUpMessage(evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.chatActorBase(evt.RoomID, evt.Sender, isDM) {
		return ChatMessage{}, false
	}
	text := expandedBody
	if !isDM && mentionsUser(evt.Content.Raw, r.bot.UserID()) {
		text = r.withoutMention(evt)
	}
	length := utf8.RuneCountInString(strings.TrimSpace(text))
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ChatMessage{}, false
	}
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}
	flow, ok := r.peekPending(key)
	if !ok || flow.surface != surfaceAssistant {
		return ChatMessage{}, false
	}
	return ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(), FollowUp: true,
		Feature: flow.feature, Mode: flow.mode, Conversation: flow.conversation,
	}, true
}

func ConversationKey(msg ChatMessage, mode framework.ChatMode) string {
	prefix := "actor:" + string(msg.RoomID) + ":" + string(msg.Actor)
	if mode == framework.ChatShared {
		prefix = "room:" + string(msg.RoomID)
	}
	if msg.Feature != "" {
		prefix = "feature:" + msg.Feature + ":" + prefix
	}
	return prefix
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

func (r *Router) matchChatTrigger(text string, roomID id.RoomID, actor id.UserID) (string, string, bool) {
	for _, trigger := range r.registry.ChatTriggers() {
		manifest, ok := r.registry.Manifest(trigger.Feature)
		if !ok || !r.featureChatAvailable(manifest, roomID, actor, false) {
			continue
		}
		if remaining, matched := trigger.Match(text); matched {
			return remaining, trigger.Feature, true
		}
	}
	return "", "", false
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

// SubmitToolCall accepts one untrusted assistant tool call and runs it through
// the same target scope, authorization, confirmation and command gate as a
// typed command. Any target is chosen by Butler, never by the model.
func (r *Router) SubmitToolCall(ctx context.Context, msg ChatMessage, call ToolCall) (string, bool) {
	o, ok := r.originForMessage(msg)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", surfaceAssistant.origin())
	}
	if msg.Feature != "" && call.Feature != msg.Feature {
		return r.send(ctx, msg.Event, "That feature is not available in this conversation.", surfaceAssistant.origin())
	}
	spec, manifest, ok := r.registry.Command(call.Feature, call.Command)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", surfaceAssistant.origin())
	}
	args, err := spec.ValidateArguments(call.Arguments)
	if err != nil {
		return r.send(ctx, msg.Event, "Invalid arguments: "+err.Error(), surfaceAssistant.origin())
	}
	choices, ok := r.chatCommandChoices(manifest, spec, o)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available to you here.", surfaceAssistant.origin())
	}
	plan := r.planTarget(ctx, o, manifest, spec, surfaceAssistant, choices)
	if plan.problem != "" {
		return r.send(ctx, msg.Event, plan.problem, surfaceAssistant.origin())
	}
	if plan.needsChoice {
		return r.promptChatTarget(ctx, msg, manifest, spec, args, plan.choices)
	}
	return r.submitChatTarget(ctx, msg, manifest, spec, args, plan.target)
}

func (r *Router) originForMessage(msg ChatMessage) (origin, bool) {
	if msg.Event == nil || msg.RoomID == "" || msg.Actor == "" || msg.Event.RoomID != msg.RoomID || msg.Event.Sender != msg.Actor {
		return origin{}, false
	}
	if !r.chatActorBase(msg.RoomID, msg.Actor, msg.IsDM) {
		return origin{}, false
	}
	return origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}, true
}

func capChoices(choices []targetChoice) []targetChoice {
	const maxDisplayedTargets = 15
	if len(choices) > maxDisplayedTargets {
		return choices[:maxDisplayedTargets]
	}
	return choices
}

func (r *Router) promptChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, choices []targetChoice) (string, bool) {
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	choices = capChoices(choices)
	if !r.setPending(key, pendingFlow{
		kind: pendingTarget, surface: surfaceAssistant,
		feature: manifest.Key, command: spec.Name, arguments: args, candidates: choices,
		mode: msg.Mode, conversation: msg.Conversation, expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", surfaceAssistant.origin())
	}
	return r.send(ctx, msg.Event, targetPrompt(manifest, choices), surfaceAssistant.origin())
}

func (r *Router) submitChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, target framework.Target) (string, bool) {
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	if spec.Effect == framework.EffectReadOnly {
		return r.execute(ctx, msg.Event, o, manifest, spec, target, args, surfaceAssistant)
	}
	// Preview state changes immediately so denied or stale proposals never
	// become confirmations. The confirmed execution repeats every check.
	if _, problem := r.authorizationError(o, manifest, spec, target, surfaceAssistant); problem != "" {
		return r.send(ctx, msg.Event, problem, surfaceAssistant.origin())
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if !r.setPending(key, pendingFlow{
		kind: pendingConfirm, surface: surfaceAssistant,
		feature: manifest.Key, command: spec.Name, arguments: args,
		targetKind: target.Kind, targetID: target.ID,
		mode: msg.Mode, conversation: msg.Conversation,
		expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", surfaceAssistant.origin())
	}
	preview := fmt.Sprintf("This changes state. Run: %s\nReply yes to confirm or no to cancel.", concreteUsage(manifest.Key, spec, args, target.Kind, target.ID))
	return r.send(ctx, msg.Event, preview, surfaceAssistant.origin())
}

// HandleChatFollowUp consumes a pending target selection or confirmation.
func (r *Router) HandleChatFollowUp(ctx context.Context, msg ChatMessage) bool {
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	flow, ok := r.takePending(key)
	if !ok {
		return false
	}
	if flow.surface != surfaceAssistant {
		r.setPending(key, flow)
		return false
	}
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	answer := strings.ToLower(strings.TrimSpace(msg.Body))
	switch flow.kind {
	case pendingConfirm:
		switch answer {
		case "yes":
			spec, manifest, exists := r.registry.Command(flow.feature, flow.command)
			if !exists {
				return r.recordSend(ctx, msg, "That command is no longer available.")
			}
			target, problem := r.chatTargetByID(o, flow.targetKind, flow.targetID)
			if problem != "" {
				return r.recordSend(ctx, msg, problem)
			}
			args, err := spec.ValidateArguments(flow.arguments)
			if err != nil {
				return r.recordSend(ctx, msg, "Invalid arguments: "+err.Error())
			}
			reply, sent := r.execute(ctx, msg.Event, o, manifest, spec, r.expand(ctx, spaces.Target{Kind: target.Kind, ID: target.ID}), args, surfaceAssistant)
			if sent {
				r.record(msg, reply)
			}
			return true
		case "no", "cancel":
			return r.recordSend(ctx, msg, "Cancelled.")
		default:
			// A pending confirmation owns the actor's next reply in this room.
			// Consume it here so an unrelated message can never bypass the AI
			// request gate by masquerading as a framework follow-up.
			r.setPending(key, flow)
			return r.recordSend(ctx, msg, "Please reply yes to confirm or no to cancel.")
		}
	case pendingTarget:
		if answer == "no" || answer == "cancel" {
			return r.recordSend(ctx, msg, "Cancelled.")
		}
		spec, manifest, exists := r.registry.Command(flow.feature, flow.command)
		if !exists {
			return r.recordSend(ctx, msg, "That command is no longer available.")
		}
		target, err := r.resolveTargetReply(ctx, o, strings.TrimSpace(msg.Body), flow.candidates)
		if err != nil {
			flow.expires = r.now().Add(pendingTTL)
			r.setPending(key, flow)
			return r.recordSend(ctx, msg, "I could not resolve that target: "+err.Error()+". Please reply with a listed number, Space/room ID, #alias:server, or cancel.")
		}
		args, err := spec.ValidateArguments(flow.arguments)
		if err != nil {
			return r.recordSend(ctx, msg, "Invalid arguments: "+err.Error())
		}
		reply, sent := r.submitChatTarget(ctx, msg, manifest, spec, args, target)
		if sent {
			r.record(msg, reply)
		}
		return true
	default:
		r.setPending(key, flow)
		return false
	}
}

func (r *Router) recordSend(ctx context.Context, msg ChatMessage, text string) bool {
	reply, sent := r.send(ctx, msg.Event, text, surfaceAssistant.origin())
	if sent {
		r.record(msg, reply)
	}
	return true
}

func (r *Router) record(msg ChatMessage, botText string) {
	if chat := r.chatHandler(); chat != nil {
		key := msg.Conversation
		if key == "" {
			key = string(msg.RoomID)
		}
		chat.RecordExchange(key, msg.Body, botText)
	}
}
