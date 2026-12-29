// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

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
	for _, manifest := range r.registry.Features() {
		if r.featureChatAvailable(manifest, roomID, actor, isDM) {
			return true
		}
	}
	return false
}

// ChatView builds the exact capability view the model may propose actions in.
func (r *Router) ChatView(msg ChatMessage) ChatView {
	view := ChatView{InDM: msg.IsDM, Feature: msg.Feature, RoomID: msg.RoomID, Actor: msg.Actor}
	seenFeatures := make(map[string]bool)
	modes := make(map[framework.ChatMode]bool)
	for _, manifest := range r.registry.Features() {
		if msg.Feature != "" && manifest.Key != msg.Feature {
			continue
		}
		if !r.featureChatAvailable(manifest, msg.RoomID, msg.Actor, msg.IsDM) {
			continue
		}
		added := false
		for _, spec := range r.registry.Commands(manifest.Key) {
			if spec.HiddenFromChat {
				continue
			}
			if !r.commandUsableInChat(manifest, spec, msg) {
				continue
			}
			view.Commands = append(view.Commands, ChatCommand{
				ID: manifest.Key + "." + spec.Name, Manifest: manifest, Spec: spec,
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

func (r *Router) featureChatAvailable(manifest framework.Manifest, roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if !manifest.Chat.Enabled() {
		return false
	}
	if !isDM {
		ok, _ := r.channelPolicy(manifest, roomID, "", true)
		if !ok {
			return false
		}
	}
	// A feature with no chat-visible commands cannot offer anything yet.
	for _, spec := range r.registry.Commands(manifest.Key) {
		if !spec.HiddenFromChat && r.actorEligibleForCommand(manifest, spec, actor, roomID, isDM) {
			return true
		}
	}
	return false
}

func (r *Router) actorEligibleForCommand(manifest framework.Manifest, spec framework.CommandSpec, actor id.UserID, roomID id.RoomID, isDM bool) bool {
	required := spec.MinimumRole(manifest)
	if isDM {
		return r.actorInDM(actor)
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin {
		return false
	}
	kind := spaces.KindFor(info)
	if !targetAllowed(spec.Targets, kind) {
		return false
	}
	return r.roleFor(actor, kind, roomID, spec).AtLeast(required)
}

func (r *Router) actorInDM(actor id.UserID) bool {
	for _, owner := range r.bot.Config().Bot.OwnerMXIDs {
		if id.UserID(owner) == actor {
			return true
		}
	}
	return r.spaces.OwnsAnyKnownTarget(actor)
}

func (r *Router) commandUsableInChat(manifest framework.Manifest, spec framework.CommandSpec, msg ChatMessage) bool {
	required := spec.MinimumRole(manifest)
	if msg.IsDM {
		return r.actorInDM(msg.Actor)
	}
	info, ok := r.bot.RoomInfo(msg.RoomID)
	if !ok || info.Membership != event.MembershipJoin {
		return false
	}
	kind := spaces.KindFor(info)
	if !targetAllowed(spec.Targets, kind) {
		return false
	}
	if !r.roleFor(msg.Actor, kind, msg.RoomID, spec).AtLeast(required) {
		return false
	}
	ok, _ = r.channelPolicy(manifest, msg.RoomID, spec.Name, false)
	return ok
}

// channelPolicy evaluates an owner-configured channel policy. It only narrows
// permissions: Matrix role checks remain mandatory.
func (r *Router) channelPolicy(manifest framework.Manifest, roomID id.RoomID, command string, chat bool) (bool, string) {
	st := r.registry.Store()
	if st == nil {
		return manifest.ChannelAccess != framework.ChannelAllowlist, "channel policies unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	policy, exists, err := st.GetPolicy(ctx, manifest.Key, roomID)
	if err != nil {
		return false, "policy lookup failed"
	}
	if !exists {
		if manifest.ChannelAccess == framework.ChannelAllowlist {
			return false, "feature is not enabled in this channel"
		}
		return true, ""
	}
	if !policy.Allowed {
		return false, "feature is disabled in this channel"
	}
	if command != "" && len(policy.Commands) > 0 {
		allowed := false
		for _, name := range policy.Commands {
			if name == command {
				allowed = true
				break
			}
		}
		if !allowed {
			return false, "command is not enabled in this channel"
		}
	}
	if chat && policy.Chat == "deny" {
		return false, "chat is disabled for this feature in this channel"
	}
	return true, ""
}

func (r *Router) chatMessage(evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.ChatActorAllowed(evt.RoomID, evt.Sender, isDM) {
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

func (r *Router) SubmitChatAction(ctx context.Context, msg ChatMessage, action ChatAction) (string, bool) {
	spec, manifest, ok := r.registry.Command(action.Feature, action.Command)
	if !ok {
		return r.send(ctx, msg.Event, "That command is not available.", "assistant")
	}
	if msg.Feature != "" && action.Feature != msg.Feature {
		return r.send(ctx, msg.Event, "That feature is not available in this conversation.", "assistant")
	}
	if !manifest.Chat.Enabled() || spec.HiddenFromChat {
		return r.send(ctx, msg.Event, "That command is not available to chat.", "assistant")
	}
	if !msg.IsDM {
		if allowed, reason := r.channelPolicy(manifest, msg.RoomID, "", true); !allowed {
			return r.send(ctx, msg.Event, "Permission denied: "+reason+".", "assistant")
		}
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
	if !r.setChatTarget(key, pendingChatTarget{action: action, expires: r.now().Add(pendingTTL)}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", "assistant")
	}
	return r.send(ctx, msg.Event, r.targetPrompt(msg.Actor, manifest, spec), "assistant")
}

func (r *Router) submitChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, target framework.Target) (string, bool) {
	if problem := r.invocationError(spec, manifest, target, msg.Actor, msg.RoomID, msg.IsDM); problem != "" {
		return r.send(ctx, msg.Event, problem, "assistant")
	}
	if spec.Effect == framework.EffectReadOnly {
		return r.execute(ctx, msg.Event, manifest, spec, target, args, "assistant")
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if !r.setChatConfirm(key, pendingChatConfirm{
		prepared: preparedCommand{
			feature: manifest.Key, command: spec.Name, arguments: args,
			targetKind: target.Kind, targetID: target.ID,
		},
		expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", "assistant")
	}
	preview := fmt.Sprintf("This changes state. Run: %s\nReply yes to confirm or no to cancel.", concreteUsage(manifest.Key, spec, args, target.Kind, target.ID))
	return r.send(ctx, msg.Event, preview, "assistant")
}

// HandleChatFollowUp consumes a pending DM target selection or confirmation.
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
			if !manifest.Chat.Enabled() || spec.HiddenFromChat {
				return r.recordSend(ctx, msg, "That command is not available to chat.")
			}
			if !msg.IsDM {
				if allowed, reason := r.channelPolicy(manifest, msg.RoomID, "", true); !allowed {
					return r.recordSend(ctx, msg, "Permission denied: "+reason+".")
				}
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
		key := msg.Conversation
		if key == "" {
			key = string(msg.RoomID)
		}
		chat.RecordExchange(key, msg.Body, botText)
	}
}
