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
				ID:         manifest.Key + "." + spec.Name,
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
	targetPending, confirmPending, ok := r.hasChatFollowUp(key)
	if !ok {
		return ChatMessage{}, false
	}
	msg := ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(), FollowUp: true,
	}
	if targetPending.feature != "" {
		msg.Feature = targetPending.feature
	}
	if confirmPending.prepared.feature != "" {
		msg.Feature = confirmPending.prepared.feature
	}
	if mode, conversation := pendingChatContext(targetPending, confirmPending); mode != "" {
		msg.Mode = mode
		msg.Conversation = conversation
	}
	return msg, true
}

func pendingChatContext(target pendingChatTarget, confirm pendingChatConfirm) (framework.ChatMode, string) {
	if target.mode != "" {
		return target.mode, target.conversation
	}
	return confirm.prepared.mode, confirm.prepared.conversation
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

func (r *Router) chatInvocationError(manifest framework.Manifest, spec framework.CommandSpec, o origin) string {
	if spec.HiddenFromChat || !r.chatFeatureAllowed(manifest, o.RoomID, o.IsDM) {
		return "That command is not available to chat."
	}
	return ""
}

// SubmitToolCall accepts one untrusted assistant tool call and runs it through
// the same target scope, authorization, confirmation and command gate as a
// typed command. Any target is chosen by Butler, never by the model.
func (r *Router) SubmitToolCall(ctx context.Context, msg ChatMessage, call ToolCall) (string, bool) {
	o, ok := r.originForMessage(msg)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", "assistant")
	}
	if msg.Feature != "" && call.Feature != msg.Feature {
		return r.send(ctx, msg.Event, "That feature is not available in this conversation.", "assistant")
	}
	spec, manifest, ok := r.registry.Command(call.Feature, call.Command)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", "assistant")
	}
	if problem := r.chatInvocationError(manifest, spec, o); problem != "" {
		return r.send(ctx, msg.Event, problem, "assistant")
	}
	args, err := spec.ValidateArguments(call.Arguments)
	if err != nil {
		return r.send(ctx, msg.Event, "Invalid arguments: "+err.Error(), "assistant")
	}
	choices, ok := r.chatChoices(manifest, spec, o)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available to you here.", "assistant")
	}
	// In a direct chat the actor always chooses a target, even when exactly
	// one is currently authorized. In a group, the current room/Space is the
	// default when authorized; otherwise a unique or user-chosen in-scope
	// target is used. The model never selects a target.
	if o.IsDM {
		return r.promptChatTarget(ctx, msg, manifest, spec, args, choices)
	}
	if selected, ok := currentChoice(o, choices); ok {
		return r.submitChatTarget(ctx, msg, manifest, spec, args, r.targetByChoice(ctx, selected))
	}
	// When the command can act on the current room/Space type but the actor
	// lacks authority there, do not silently retarget an enclosing Space. The
	// actor chooses an authorized in-scope target explicitly.
	if r.currentKindAllowed(o, spec) {
		return r.promptChatTarget(ctx, msg, manifest, spec, args, choices)
	}
	if len(choices) == 1 {
		return r.submitChatTarget(ctx, msg, manifest, spec, args, r.targetByChoice(ctx, choices[0]))
	}
	return r.promptChatTarget(ctx, msg, manifest, spec, args, choices)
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
	if !r.setChatTarget(key, pendingChatTarget{
		feature: manifest.Key, command: spec.Name, arguments: args, candidates: choices,
		mode: msg.Mode, conversation: msg.Conversation, expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", "assistant")
	}
	return r.send(ctx, msg.Event, r.targetPrompt(manifest, spec, choices), "assistant")
}

func (r *Router) submitChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, target framework.Target) (string, bool) {
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	if problem := r.chatInvocationError(manifest, spec, o); problem != "" {
		return r.send(ctx, msg.Event, problem, "assistant")
	}
	if _, problem := r.invocationError(o, manifest, spec, target); problem != "" {
		return r.send(ctx, msg.Event, problem, "assistant")
	}
	if spec.Effect == framework.EffectReadOnly {
		return r.execute(ctx, msg.Event, o, manifest, spec, target, args, "assistant")
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if !r.setChatConfirm(key, pendingChatConfirm{
		prepared: preparedCommand{
			feature: manifest.Key, command: spec.Name, arguments: args,
			targetKind: target.Kind, targetID: target.ID,
			mode: msg.Mode, conversation: msg.Conversation,
		},
		expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", "assistant")
	}
	preview := fmt.Sprintf("This changes state. Run: %s\nReply yes to confirm or no to cancel.", concreteUsage(manifest.Key, spec, args, target.Kind, target.ID))
	return r.send(ctx, msg.Event, preview, "assistant")
}

// HandleChatFollowUp consumes a pending target selection or confirmation.
func (r *Router) HandleChatFollowUp(ctx context.Context, msg ChatMessage) bool {
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	if p, ok := r.takeChatConfirm(key); ok {
		answer := strings.ToLower(strings.TrimSpace(msg.Body))
		switch answer {
		case "yes":
			spec, manifest, exists := r.registry.Command(p.prepared.feature, p.prepared.command)
			if !exists {
				return r.recordSend(ctx, msg, "That command is no longer available.")
			}
			if problem := r.chatInvocationError(manifest, spec, o); problem != "" {
				return r.recordSend(ctx, msg, problem)
			}
			target, problem := r.chatTargetByID(o, p.prepared.targetKind, p.prepared.targetID)
			if problem != "" {
				return r.recordSend(ctx, msg, problem)
			}
			args, err := spec.ValidateArguments(p.prepared.arguments)
			if err != nil {
				return r.recordSend(ctx, msg, "Invalid arguments: "+err.Error())
			}
			reply, sent := r.execute(ctx, msg.Event, o, manifest, spec, r.expand(ctx, spaces.Target{Kind: target.Kind, ID: target.ID}), args, "assistant")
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
			r.setChatConfirm(key, p)
			return r.recordSend(ctx, msg, "Please reply yes to confirm or no to cancel.")
		}
	}
	if p, ok := r.takeChatTarget(key); ok {
		answer := strings.ToLower(strings.TrimSpace(msg.Body))
		if answer == "no" || answer == "cancel" {
			return r.recordSend(ctx, msg, "Cancelled.")
		}
		spec, manifest, exists := r.registry.Command(p.feature, p.command)
		if !exists {
			return r.recordSend(ctx, msg, "That command is no longer available.")
		}
		if problem := r.chatInvocationError(manifest, spec, o); problem != "" {
			return r.recordSend(ctx, msg, problem)
		}
		target, err := r.resolveTargetReply(ctx, o, strings.TrimSpace(msg.Body), p.candidates)
		if err != nil {
			p.expires = r.now().Add(pendingTTL)
			r.setChatTarget(key, p)
			return r.recordSend(ctx, msg, "I could not resolve that target: "+err.Error()+". Please reply with a listed number, Space/room ID, #alias:server, or cancel.")
		}
		args, err := spec.ValidateArguments(p.arguments)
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
		key := msg.Conversation
		if key == "" {
			key = string(msg.RoomID)
		}
		chat.RecordExchange(key, msg.Body, botText)
	}
}
