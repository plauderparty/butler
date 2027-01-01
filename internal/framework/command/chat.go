// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/plaintext"
	"github.com/plauderparty/butler/internal/richtext"
	"github.com/plauderparty/butler/internal/spaces"
)

// Clarification bounds shared by the router (storage) and the assistant
// (model tool schema and prompt cleaning).
const (
	MaxClarificationQuestionChars = 512
	MaxClarificationRememberChars = 512
	MaxClarificationUserChars     = framework.MaxParameterValueRunes
	MaxClarificationUsersChars    = 1024

	MaxChatContextFacts      = 8
	MaxChatContextFactRunes  = 240
	MaxChatLocationRunes     = 160
	MaxChatContextRunes      = 1200
	maxPendingActionArgRunes = 1024
)

var matrixUserIDPattern = regexp.MustCompile(`@([A-Za-z0-9._=+\-/]+):[A-Za-z0-9.\-]+(?::[0-9]+)?`)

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

func (r *Router) ChatActorAllowed(ctx context.Context, roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if !r.chatActorBase(roomID, actor, isDM) || r.bot.IsProtectedRoom(roomID) || r.bot.IsProtectedUser(actor) {
		return false
	}
	if isDM {
		return true
	}
	for _, manifest := range r.registry.Features() {
		if r.featureChatAvailable(ctx, manifest, roomID, actor, isDM) {
			return true
		}
	}
	return false
}

// ChatView builds the exact capability view the model may propose actions in.
// A command is listed only when it is enabled for chat at this location and
// the actor has at least one concrete, authorized target for it.
func (r *Router) ChatView(ctx context.Context, msg ChatMessage) ChatView {
	if msg.RoomID == "" || msg.Actor == "" || r.bot.IsProtectedRoom(msg.RoomID) || r.bot.IsProtectedUser(msg.Actor) {
		return ChatView{}
	}
	var view ChatView
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	view.Context = r.chatContext(ctx, msg)
	for _, manifest := range r.registry.Features() {
		if msg.Feature != "" && manifest.Key != msg.Feature {
			continue
		}
		if !r.chatFeatureAllowed(ctx, manifest, msg.RoomID, msg.IsDM) {
			continue
		}
		for _, spec := range r.registry.Commands(manifest.Key) {
			if spec.HiddenFromChat {
				continue
			}
			resolved, ok := r.resolveModelSpec(ctx, o, manifest, spec)
			if !ok {
				continue
			}
			plan, ok := r.chatPlan(ctx, o, manifest, resolved, nil)
			if !ok {
				continue
			}
			if resolved.Applicable != nil && plan.hasTarget {
				role := r.roleFor(ctx, o.Actor, plan.target.Kind, plan.target.ID, resolved)
				cctx := r.commandContext(ctx, o, manifest, resolved, plan.target, nil, role)
				if !resolved.Applicable(ctx, cctx) {
					continue
				}
			}
			var model framework.ModelHint
			if resolved.Model != nil {
				model = *resolved.Model
			}
			view.Commands = append(view.Commands, ChatCommand{
				Feature:    manifest.Key,
				Command:    resolved.ID(),
				Summary:    resolved.Summary,
				Parameters: append([]framework.Parameter(nil), resolved.Parameters...),
				Model:      model,
			})
		}
	}
	return view
}

// chatContext builds the bounded, trusted context supplied to the assistant.
// Facts come only from features whose chat policy allows this conversation;
// protected rooms and users were already rejected by ChatView.
func (r *Router) chatContext(ctx context.Context, msg ChatMessage) ChatContext {
	context := ChatContext{Location: r.chatLocation(msg.RoomID, msg.IsDM)}
	seen := make(map[string]bool)
	used := 0
	for _, manifest := range r.registry.Features() {
		if msg.Feature != "" && manifest.Key != msg.Feature {
			continue
		}
		if !manifest.Chat || !r.chatFeatureAllowed(ctx, manifest, msg.RoomID, msg.IsDM) {
			continue
		}
		provider, ok := r.registry.ChatContext(manifest.Key)
		if !ok {
			continue
		}
		facts := provider(ctx, framework.TargetQuery{
			Actor: msg.Actor, SourceRoom: msg.RoomID, InDM: msg.IsDM,
		})
		for _, raw := range facts {
			if len(context.Facts) >= MaxChatContextFacts {
				return context
			}
			fact := plaintext.Normalize(raw, MaxChatContextFactRunes)
			if fact == "" || seen[fact] {
				continue
			}
			if used+utf8.RuneCountInString(fact) > MaxChatContextRunes {
				return context
			}
			seen[fact] = true
			used += utf8.RuneCountInString(fact)
			context.Facts = append(context.Facts, fact)
		}
	}
	return context
}

func (r *Router) chatLocation(roomID id.RoomID, isDM bool) string {
	if isDM {
		return "Direct chat with Butler"
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || r.bot.IsProtectedRoom(roomID) {
		return ""
	}
	kind := "Room"
	if info.IsSpace() {
		kind = "Space"
	}
	label := plaintext.Normalize(framework.RoomLabel(info), MaxChatLocationRunes)
	if label == "" {
		label = framework.KindLabel(spaces.KindFor(info))
	}
	location := kind + " \"" + label + "\""
	if info.IsSpace() {
		return location
	}
	for _, parentID := range r.spaces.VerifiedParents(roomID) {
		parent, ok := r.selectableRoom(parentID)
		if !ok || !parent.IsSpace() {
			continue
		}
		parentLabel := plaintext.Normalize(framework.RoomLabel(parent), MaxChatLocationRunes)
		if parentLabel != "" {
			location += " in Space \"" + parentLabel + "\""
		}
		break
	}
	return location
}

// resolveModelSpec applies a command's trusted, context-specific model
// parameter resolver. Typed commands never use this view, so model-facing
// dynamic choices cannot widen CLI validation or authority.
func (r *Router) resolveModelSpec(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec) (framework.CommandSpec, bool) {
	if spec.ModelParameters == nil {
		return spec, true
	}
	params, err := spec.ModelParameters(ctx, framework.TargetQuery{
		Actor: o.Actor, SourceRoom: o.RoomID, InDM: o.IsDM,
	})
	if err != nil {
		r.log.Debug().Err(err).Str("feature", manifest.Key).Str("command", spec.ID()).Msg("model parameter resolver failed; hiding command")
		return framework.CommandSpec{}, false
	}
	if err := framework.ValidateParameters(params); err != nil {
		r.log.Warn().Err(err).Str("feature", manifest.Key).Str("command", spec.ID()).Msg("model parameter resolver returned invalid parameters; hiding command")
		return framework.CommandSpec{}, false
	}
	spec.Parameters = params
	return spec, true
}

func (r *Router) chatFeatureAllowed(ctx context.Context, manifest framework.Manifest, roomID id.RoomID, isDM bool) bool {
	if !manifest.Chat {
		return false
	}
	if isDM {
		return true
	}
	if !r.featureEnabledForRoom(ctx, manifest, roomID) {
		return false
	}
	ok, _ := r.channelPolicy(manifest, roomID, nil, true)
	return ok
}

// featureEnabledForRoom is the single group-surface activation check for
// opt-in features. Direct chats remain available for owner configuration.
func (r *Router) featureEnabledForRoom(ctx context.Context, manifest framework.Manifest, roomID id.RoomID) bool {
	if !manifest.RequiresEnable {
		return true
	}
	if r.registry == nil || r.registry.Store() == nil {
		return false
	}
	enabled, err := framework.FeatureEnabledForRoom(ctx, r.bot, r.spaces, r.registry.Store(), manifest.Key, roomID)
	return err == nil && enabled
}

func (r *Router) featureChatAvailable(ctx context.Context, manifest framework.Manifest, roomID id.RoomID, actor id.UserID, isDM bool) bool {
	if !manifest.Chat || !r.chatFeatureAllowed(ctx, manifest, roomID, isDM) {
		return false
	}
	o := origin{Actor: actor, RoomID: roomID, IsDM: isDM}
	for _, spec := range r.registry.Commands(manifest.Key) {
		if spec.HiddenFromChat {
			continue
		}
		if _, ok := r.chatPlan(ctx, o, manifest, spec, nil); ok {
			return true
		}
	}
	// A feature can still provide useful, trusted context (for example why an
	// action is unavailable or how an owner can enable it) even when the actor
	// has no currently runnable command in this conversation.
	if provider, ok := r.registry.ChatContext(manifest.Key); ok {
		return len(provider(ctx, framework.TargetQuery{Actor: actor, SourceRoom: roomID, InDM: isDM})) > 0
	}
	return false
}

// chatPlan is the single assistant-side command planner. It combines chat
// policy, the direct/group surface, source-room policy and the same target
// planning pipeline used by typed commands. A plan is returned only when the
// assistant can actually submit it; target choice remains framework-owned.
func (r *Router) chatPlan(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments) (targetPlan, bool) {
	if !o.valid() || spec.HiddenFromChat || (spec.DirectOnly && !o.IsDM) ||
		!r.chatFeatureAllowed(ctx, manifest, o.RoomID, o.IsDM) {
		return targetPlan{}, false
	}
	if o.IsDM {
		if !r.actorInDM(o.Actor) {
			return targetPlan{}, false
		}
	} else {
		info, ok := r.bot.RoomInfo(o.RoomID)
		if !ok || info.Membership != event.MembershipJoin || r.bot.IsProtectedRoom(o.RoomID) {
			return targetPlan{}, false
		}
		if ok, _ := r.channelPolicy(manifest, o.RoomID, &spec, false); !ok {
			return targetPlan{}, false
		}
	}
	plan, err := r.planTargetChoices(ctx, o, manifest, spec, surfaceAssistant, args)
	if err != nil || plan.problem != "" {
		return targetPlan{}, false
	}
	if !plan.hasTarget && !plan.needsChoice {
		return targetPlan{}, false
	}
	return plan, true
}

// normalizeChatText strips outer whitespace, records the visible rune count
// before collapsing internal whitespace, and rejects empty messages.
func normalizeChatText(text string) (string, int, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", 0, false
	}
	length := utf8.RuneCountInString(trimmed)
	text = plaintext.Collapse(trimmed)
	if text == "" {
		return "", 0, false
	}
	return text, length, true
}

func (r *Router) chatMessage(ctx context.Context, evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.chatActorBase(evt.RoomID, evt.Sender, isDM) {
		return ChatMessage{}, false
	}
	text := expandedBody
	featureScope := ""
	if !isDM {
		if mentionsUser(evt.Content.Raw, r.bot.UserID()) {
			text = r.withoutMention(evt)
		} else if remaining, feature, matched := r.matchChatTrigger(ctx, expandedBody, evt.RoomID, evt.Sender); matched {
			text = remaining
			featureScope = feature
		} else {
			return ChatMessage{}, false
		}
	}
	text, length, ok := normalizeChatText(text)
	if !ok {
		return ChatMessage{}, false
	}
	msg := ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(), Feature: featureScope,
	}
	view := r.ChatView(ctx, msg)
	if len(view.Commands) == 0 && len(view.Context.Facts) == 0 {
		return ChatMessage{}, false
	}
	return msg, true
}

// followUpMessage builds the trusted message for a plain reply to a pending
// Butler prompt. Group replies do not need a mention because the actor is
// answering a prompt that Butler addressed to that actor in this room. A
// clarification reply carries a one-shot note and still runs through the model
// gate; target/confirmation replies stay framework-settled without inference.
func (r *Router) followUpMessage(evt *event.Event, expandedBody string, isDM bool) (ChatMessage, bool) {
	if !r.chatActorBase(evt.RoomID, evt.Sender, isDM) {
		return ChatMessage{}, false
	}
	text := expandedBody
	if !isDM && mentionsUser(evt.Content.Raw, r.bot.UserID()) {
		text = r.withoutMention(evt)
	}
	text, length, ok := normalizeChatText(text)
	if !ok {
		return ChatMessage{}, false
	}
	key := pendingKey{room: evt.RoomID, actor: evt.Sender}
	flow, ok := r.peekPending(key)
	if !ok || flow.surface != surfaceAssistant {
		return ChatMessage{}, false
	}
	feature := flow.feature
	if flow.kind == pendingClarify && flow.clarification.Action != nil && flow.clarification.Action.Feature != "" {
		feature = flow.clarification.Action.Feature
	}
	msg := ChatMessage{
		Event: evt, RoomID: evt.RoomID, Actor: evt.Sender, Body: text, Length: length,
		IsDM: isDM, Received: r.now(), Feature: feature,
	}
	if flow.kind == pendingClarify {
		clarification := flow.clarification
		msg.Clarification = &clarification
		msg.ClarificationExpires = flow.expires
		return msg, true
	}
	msg.FollowUp = true
	return msg, true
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

func (r *Router) matchChatTrigger(ctx context.Context, text string, roomID id.RoomID, actor id.UserID) (string, string, bool) {
	for _, trigger := range r.registry.ChatTriggers() {
		manifest, ok := r.registry.Manifest(trigger.Feature)
		if !ok || !r.featureChatAvailable(ctx, manifest, roomID, actor, false) {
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
	prep := r.prepareToolCall(ctx, msg, call)
	if prep.problem != "" {
		return r.send(ctx, msg.Event, prep.problem, surfaceAssistant.origin())
	}
	if prep.plan.needsChoice {
		return r.promptChatTarget(ctx, msg, prep.manifest, prep.spec, prep.args, prep.plan.choices)
	}
	return r.submitChatTarget(ctx, msg, prep.manifest, prep.spec, prep.args, prep.plan.target)
}

// ToolProposalRejection is a safe, non-sensitive reason category returned by
// ValidateToolProposal for one bounded correction turn. It never contains
// permission internals, target names or handler details.
type ToolProposalRejection string

const (
	ProposalRejectedInvalidAction    ToolProposalRejection = "invalid_action"
	ProposalRejectedUnavailable      ToolProposalRejection = "unavailable_here"
	ProposalRejectedInvalidArguments ToolProposalRejection = "invalid_arguments"
	ProposalRejectedNotAllowed       ToolProposalRejection = "not_allowed"
	ProposalRejectedPrecondition     ToolProposalRejection = "precondition_failed"
)

// ValidateToolProposal performs the non-mutating structural checks used by the
// assistant before a proposed action is submitted. It shares preparation with
// SubmitToolCall and never sends a reply or runs a handler. The caller may use
// a non-empty rejection for one bounded corrective model turn; submission
// repeats preparation and execution still revalidates authorization.
func (r *Router) ValidateToolProposal(ctx context.Context, msg ChatMessage, call ToolCall) ToolProposalRejection {
	prep := r.prepareToolCall(ctx, msg, call)
	if prep.problem != "" {
		if prep.rejection != "" {
			return prep.rejection
		}
		return ProposalRejectedInvalidAction
	}
	if prep.plan.needsChoice {
		return ""
	}
	role, problem := r.authorizationError(ctx, prep.o, prep.manifest, prep.spec, prep.plan.target, prep.args, surfaceAssistant)
	if problem != "" {
		return ProposalRejectedNotAllowed
	}
	if err := r.runPreflight(ctx, prep.o, prep.manifest, prep.spec, prep.plan.target, prep.args, role); err != nil {
		return ProposalRejectedPrecondition
	}
	return ""
}

type preparedToolCall struct {
	o         origin
	manifest  framework.Manifest
	spec      framework.CommandSpec
	args      framework.Arguments
	plan      targetPlan
	problem   string
	rejection ToolProposalRejection
}

// prepareToolCall is the single structural preparation shared by validation
// and submission: authenticated origin, feature/command lookup, argument
// validation, available-target discovery and framework target planning.
func (r *Router) prepareToolCall(ctx context.Context, msg ChatMessage, call ToolCall) preparedToolCall {
	o, ok := r.originForMessage(msg)
	if !ok {
		return preparedToolCall{problem: "That command is not available.", rejection: ProposalRejectedInvalidAction}
	}
	if msg.Feature != "" && call.Feature != msg.Feature {
		return preparedToolCall{problem: "That feature is not available in this conversation.", rejection: ProposalRejectedUnavailable}
	}
	spec, manifest, ok := r.registry.Command(call.Command)
	if !ok || manifest.Key != call.Feature {
		return preparedToolCall{problem: "That command is not available.", rejection: ProposalRejectedInvalidAction}
	}
	spec, ok = r.resolveModelSpec(ctx, o, manifest, spec)
	if !ok {
		return preparedToolCall{problem: "That command is not available to you here.", rejection: ProposalRejectedUnavailable}
	}
	args, err := spec.ValidateArguments(call.Arguments)
	if err != nil {
		return preparedToolCall{problem: "Invalid arguments: " + err.Error(), rejection: ProposalRejectedInvalidArguments}
	}
	plan, ok := r.chatPlan(ctx, o, manifest, spec, args)
	if !ok {
		return preparedToolCall{problem: "That command is not available to you here.", rejection: ProposalRejectedUnavailable}
	}
	return preparedToolCall{o: o, manifest: manifest, spec: spec, args: args, plan: plan}
}

func (r *Router) originForMessage(msg ChatMessage) (origin, bool) {
	if msg.Event == nil || msg.RoomID == "" || msg.Actor == "" || msg.Event.RoomID != msg.RoomID || msg.Event.Sender != msg.Actor {
		return origin{}, false
	}
	if !r.chatActorBase(msg.RoomID, msg.Actor, msg.IsDM) || r.bot.IsProtectedRoom(msg.RoomID) {
		return origin{}, false
	}
	return origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}, true
}

func capChoices(choices []targetChoice) []targetChoice {
	const maxDisplayedTargets = 15
	sorted := append([]targetChoice(nil), choices...)
	sortTargetChoices(sorted)
	if len(sorted) > maxDisplayedTargets {
		return sorted[:maxDisplayedTargets]
	}
	return sorted
}

func (r *Router) promptChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, choices []targetChoice) (string, bool) {
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	choices = capChoices(choices)
	if !r.setPending(key, pendingFlow{
		kind: pendingTarget, surface: surfaceAssistant,
		feature: manifest.Key, command: spec.ID(), arguments: args, candidates: choices,
		expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", surfaceAssistant.origin())
	}
	return r.send(ctx, msg.Event, targetPrompt(manifest, choices), surfaceAssistant.origin())
}

func (r *Router) submitChatTarget(ctx context.Context, msg ChatMessage, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, target framework.Target) (string, bool) {
	o := origin{Actor: msg.Actor, RoomID: msg.RoomID, IsDM: msg.IsDM}
	if spec.Effect == framework.EffectReadOnly || spec.SkipConfirmation {
		return r.execute(ctx, msg.Event, o, manifest, spec, target, args, surfaceAssistant)
	}
	// Preview state changes only after authorization and a read-only preflight
	// succeed, so denied or stale proposals never become confirmations. The
	// confirmed execution repeats every check.
	role, problem := r.authorizationError(ctx, o, manifest, spec, target, args, surfaceAssistant)
	if problem != "" {
		return r.send(ctx, msg.Event, problem, surfaceAssistant.origin())
	}
	if err := r.runPreflight(ctx, o, manifest, spec, target, args, role); err != nil {
		return r.send(ctx, msg.Event, "Error: "+err.Error(), surfaceAssistant.origin())
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if !r.setPending(key, pendingFlow{
		kind: pendingConfirm, surface: surfaceAssistant,
		feature: manifest.Key, command: spec.ID(), arguments: args,
		targetKind: target.Kind, targetID: target.ID,
		expires: r.now().Add(pendingTTL),
	}) {
		return r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", surfaceAssistant.origin())
	}
	preview := confirmationPreview(manifest, spec, args, r.targetLabel(target.Kind, target.ID))
	return r.send(ctx, msg.Event, preview, surfaceAssistant.origin())
}

// AskChatQuestion sends a short assistant question and stores one bounded,
// actor+room-scoped clarification note for the next turn. It replaces any
// earlier pending prompt for the same actor and room. The note is untrusted
// model output; it is never executed and never grants authority.
func (r *Router) AskChatQuestion(ctx context.Context, msg ChatMessage, question, remember, users string) bool {
	return r.AskChatQuestionWithAction(ctx, msg, question, remember, users, nil)
}

// AskChatQuestionWithAction stores an optional structured pending action next
// to the question so the next turn can complete the same intent without
// relying on free-text recall. The action is prompt context only and is
// revalidated when any proposal reaches the command boundary.
func (r *Router) AskChatQuestionWithAction(ctx context.Context, msg ChatMessage, question, remember, users string, action *PendingAction) bool {
	if _, ok := r.originForMessage(msg); !ok {
		return false
	}
	question = plaintext.Normalize(question, MaxClarificationQuestionChars)
	if question == "" {
		return false
	}
	clarification := Clarification{
		Question: question,
		Remember: cleanClarificationRemember(remember),
		Users:    normalizeClarificationUsers(users),
		Action:   cleanPendingAction(action),
	}
	feature := msg.Feature
	if clarification.Action != nil && clarification.Action.Feature != "" {
		feature = clarification.Action.Feature
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	if !r.setPending(key, pendingFlow{
		kind: pendingClarify, surface: surfaceAssistant,
		feature: feature, clarification: clarification,
		expires: r.now().Add(pendingTTL),
	}) {
		_, sent := r.send(ctx, msg.Event, "Too many pending requests. Finish or cancel an earlier request first.", surfaceAssistant.origin())
		return sent
	}
	_, sent := r.send(ctx, msg.Event, question, surfaceAssistant.origin())
	if !sent {
		r.clearClarification(key, clarification)
	}
	return sent
}

// cleanPendingAction detaches and bounds the optional pending action. Values
// are model-proposed and remain untrusted; only names, keys and bounded
// strings are kept here and execution still runs full validation.
func cleanPendingAction(action *PendingAction) *PendingAction {
	if action == nil || action.Name == "" || action.Feature == "" || action.Command == "" {
		return nil
	}
	clean := &PendingAction{
		Name:    plaintext.Normalize(action.Name, framework.MaxModelActionNameLength),
		Feature: plaintext.Normalize(action.Feature, framework.MaxParameterValueRunes),
		Command: plaintext.Normalize(action.Command, framework.MaxParameterValueRunes),
	}
	if clean.Name == "" || clean.Feature == "" || clean.Command == "" {
		return nil
	}
	if len(action.Arguments) > 0 {
		clean.Arguments = make(map[string]string, len(action.Arguments))
		for key, value := range action.Arguments {
			key = plaintext.Normalize(key, framework.MaxParameterValueRunes)
			value = plaintext.Normalize(value, maxPendingActionArgRunes)
			if key == "" || value == "" {
				continue
			}
			clean.Arguments[key] = value
		}
	}
	return clean
}

func cleanClarificationRemember(text string) string {
	text = plaintext.Collapse(text)
	// Keep saved notes compact: Matrix MXIDs become localpart usernames
	// before the length bound is applied so domains do not crowd out list
	// entries.
	text = matrixUserIDPattern.ReplaceAllString(text, "$1")
	return plaintext.Truncate(text, MaxClarificationRememberChars)
}

// normalizeClarificationUsers keeps only compact localpart usernames. Full
// MXIDs (@name:server), display names and duplicates never enlarge the saved
// pending context; order is preserved and the list is bounded by the same
// item limit as command list parameters.
func normalizeClarificationUsers(raw string) string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r) || r == ';'
	})
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	used := 0
	for _, part := range parts {
		part = strings.TrimSpace(part)
		part = strings.TrimPrefix(part, "@")
		if before, _, found := strings.Cut(part, ":"); found {
			part = before
		}
		part = strings.TrimSpace(part)
		if part == "" || utf8.RuneCountInString(part) > MaxClarificationUserChars {
			continue
		}
		if strings.IndexFunc(part, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || r == '@' || r == ':' || r == ','
		}) >= 0 {
			continue
		}
		key := strings.ToLower(part)
		if seen[key] {
			continue
		}
		next := len(part)
		if len(out) > 0 {
			next++
		}
		if used+next > MaxClarificationUsersChars {
			break
		}
		seen[key] = true
		out = append(out, part)
		used += next
		if len(out) == framework.MaxListParameterItems {
			break
		}
	}
	return strings.Join(out, ",")
}

// RestoreChatClarification puts an unconsumed assistant question back after its
// queued reply expired before inference. It never replaces a newer prompt.
func (r *Router) RestoreChatClarification(msg ChatMessage) bool {
	if msg.Clarification == nil {
		return false
	}
	key := pendingKey{room: msg.RoomID, actor: msg.Actor}
	expires := msg.ClarificationExpires
	if expires.IsZero() {
		expires = r.now().Add(pendingTTL)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prunePendingLocked(r.now())
	if r.now().After(expires) {
		return false
	}
	if _, exists := r.pending[key]; exists {
		return false
	}
	if len(r.pending) >= maxPendingItems {
		return false
	}
	r.pending[key] = pendingFlow{
		kind: pendingClarify, surface: surfaceAssistant,
		feature: msg.Feature, clarification: *msg.Clarification,
		expires: expires,
	}
	return true
}

// HandleChatFollowUp consumes a pending target selection or confirmation.
func (r *Router) HandleChatFollowUp(ctx context.Context, msg ChatMessage) bool {
	if _, ok := r.originForMessage(msg); !ok {
		return false
	}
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
			spec, manifest, exists := r.registry.Command(flow.command)
			if !exists || manifest.Key != flow.feature {
				return r.replyFollowUp(ctx, msg, "That command is no longer available.")
			}
			spec, exists = r.resolveModelSpec(ctx, o, manifest, spec)
			if !exists {
				return r.replyFollowUp(ctx, msg, "That command is no longer available.")
			}
			args, err := spec.ValidateArguments(flow.arguments)
			if err != nil {
				return r.replyFollowUp(ctx, msg, "Invalid arguments: "+err.Error())
			}
			target := framework.Target{Kind: flow.targetKind, ID: flow.targetID}
			r.execute(ctx, msg.Event, o, manifest, spec, target, args, surfaceAssistant)
			return true
		case "no", "cancel":
			return r.replyFollowUp(ctx, msg, "Cancelled.")
		default:
			// A pending confirmation owns the actor's next reply in this room.
			// Consume it here so an unrelated message can never bypass the AI
			// request gate by masquerading as a framework follow-up.
			r.setPending(key, flow)
			return r.replyFollowUp(ctx, msg, "Please reply yes to confirm or no to cancel.")
		}
	case pendingTarget:
		if answer == "no" || answer == "cancel" {
			return r.replyFollowUp(ctx, msg, "Cancelled.")
		}
		spec, manifest, exists := r.registry.Command(flow.command)
		if !exists || manifest.Key != flow.feature {
			return r.replyFollowUp(ctx, msg, "That command is no longer available.")
		}
		spec, exists = r.resolveModelSpec(ctx, o, manifest, spec)
		if !exists {
			return r.replyFollowUp(ctx, msg, "That command is no longer available.")
		}
		target, err := r.resolveTargetReply(ctx, o, strings.TrimSpace(msg.Body), flow.candidates)
		if err != nil {
			flow.expires = r.now().Add(pendingTTL)
			r.setPending(key, flow)
			return r.replyFollowUp(ctx, msg, targetFollowUpError(err))
		}
		args, err := spec.ValidateArguments(flow.arguments)
		if err != nil {
			return r.replyFollowUp(ctx, msg, "Invalid arguments: "+err.Error())
		}
		r.submitChatTarget(ctx, msg, manifest, spec, args, target)
		return true
	default:
		r.setPending(key, flow)
		return false
	}
}

func (r *Router) replyFollowUp(ctx context.Context, msg ChatMessage, text string) bool {
	r.send(ctx, msg.Event, text, surfaceAssistant.origin())
	return true
}
