// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/spaces"
)

// origin is the trusted location of an invocation. It is always derived from
// an authenticated Matrix event, never from model output or command arguments.
type origin struct {
	Actor  id.UserID
	RoomID id.RoomID
	IsDM   bool
}

func (o origin) valid() bool { return o.Actor != "" && o.RoomID != "" }

// targetChoice is a server-resolved invocation target. Labels are only used
// for framework-rendered prompts; authorization always uses Kind and ID.
type targetChoice struct {
	Kind  spaces.Kind
	ID    id.RoomID
	Label string
}

func (r *Router) originForEvent(evt *event.Event, isDM bool) (origin, bool) {
	if evt == nil || evt.Sender == "" || evt.RoomID == "" || r.bot.IsProtectedRoom(evt.RoomID) {
		return origin{}, false
	}
	info, ok := r.bot.RoomInfo(evt.RoomID)
	if !ok || info.Membership != event.MembershipJoin || info.IsDM() != isDM {
		return origin{}, false
	}
	return origin{Actor: evt.Sender, RoomID: evt.RoomID, IsDM: isDM}, true
}

// locationTargets is the complete, actor-independent target scope of a
// non-direct conversation. A Space is only its own scope. A room is its own
// scope plus its direct verified, joined parent Spaces. Other Spaces, sibling
// rooms, descendants and protected rooms are deliberately absent.
func (r *Router) locationTargets(roomID id.RoomID) []targetChoice {
	info, ok := r.selectableRoom(roomID)
	if !ok {
		return nil
	}
	out := []targetChoice{targetChoiceFromInfo(info)}
	if info.IsSpace() {
		return out
	}
	for _, parentID := range r.spaces.VerifiedParents(roomID) {
		parent, ok := r.selectableRoom(parentID)
		if !ok || !parent.IsSpace() {
			continue
		}
		out = append(out, targetChoiceFromInfo(parent))
	}
	sortTargetChoices(out)
	return out
}

func targetChoiceFromInfo(info framework.RoomInfo) targetChoice {
	return targetChoice{Kind: spaces.KindFor(info), ID: info.RoomID, Label: framework.RoomLabel(info)}
}

// sortTargetChoices orders Spaces before rooms and sorts each section by
// human-facing name. The room ID is only a deterministic tie-breaker and is
// never rendered in prompts.
func sortTargetChoices(items []targetChoice) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind == spaces.KindSpace
		}
		ai, aj := strings.ToLower(items[i].Label), strings.ToLower(items[j].Label)
		if ai != aj {
			return ai < aj
		}
		if items[i].Label != items[j].Label {
			return items[i].Label < items[j].Label
		}
		return items[i].ID < items[j].ID
	})
}

func containsTarget(items []targetChoice, kind spaces.Kind, roomID id.RoomID) bool {
	for _, item := range items {
		if item.Kind == kind && item.ID == roomID {
			return true
		}
	}
	return false
}

// selectableRoom is the one room-level eligibility check: Butler must be
// joined, it must not be a DM, and protected rooms are never
// manageable targets. Membership there can grant server-admin rights.
func (r *Router) selectableRoom(roomID id.RoomID) (framework.RoomInfo, bool) {
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin || info.IsDM() || r.bot.IsProtectedRoom(roomID) {
		return framework.RoomInfo{}, false
	}
	return info, true
}

func (r *Router) targetSelectable(kind spaces.Kind, roomID id.RoomID) bool {
	info, ok := r.selectableRoom(roomID)
	return ok && spaces.KindFor(info) == kind
}

// eligibleTarget applies command target-kind and Matrix-role checks to an
// already selected room. Every target source (generic scope or a feature
// resolver) passes through this one function.
func (r *Router) eligibleTarget(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, info framework.RoomInfo) (targetChoice, bool) {
	kind := spaces.KindFor(info)
	if !r.targetAllowed(spec, kind) || !r.roleAllowed(ctx, o.Actor, kind, info.RoomID, manifest, spec) {
		return targetChoice{}, false
	}
	return targetChoiceFromInfo(info), true
}

// commandTargets returns the targets an actor may use for one command from
// this origin. A feature may supply a resolver that enumerates only resources
// it owns; otherwise the generic conversation scope applies. Every candidate
// still passes selectableRoom and eligibleTarget before it becomes selectable
// or model-visible.
func (r *Router) commandTargets(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments) ([]targetChoice, error) {
	if !o.valid() || (spec.DirectOnly && !o.IsDM) {
		return nil, nil
	}
	if spec.ContextOnly {
		info, ok := r.selectableRoom(o.RoomID)
		if !ok || o.IsDM || !r.targetAllowed(spec, spaces.KindFor(info)) {
			return nil, nil
		}
		if spec.ContextAvailable != nil && !spec.ContextAvailable(ctx, framework.TargetQuery{
			Actor: o.Actor, SourceRoom: o.RoomID, InDM: o.IsDM, Arguments: args,
		}) {
			return nil, nil
		}
		choice, ok := r.eligibleTarget(ctx, o, manifest, spec, info)
		if !ok {
			return nil, nil
		}
		return []targetChoice{choice}, nil
	}
	var candidates []framework.TargetCandidate
	if spec.ResolveTargets != nil {
		resolved, err := spec.ResolveTargets(ctx, framework.TargetQuery{
			Actor: o.Actor, SourceRoom: o.RoomID, InDM: o.IsDM, Arguments: args,
		})
		if err != nil {
			return nil, err
		}
		candidates = resolved
	} else if !o.IsDM {
		for _, item := range r.locationTargets(o.RoomID) {
			candidates = append(candidates, framework.TargetCandidate{Kind: item.Kind, ID: item.ID})
		}
	} else {
		for _, roomID := range r.bot.RoomIDs() {
			info, ok := r.selectableRoom(roomID)
			if !ok {
				continue
			}
			candidates = append(candidates, framework.TargetCandidate{Kind: spaces.KindFor(info), ID: info.RoomID})
		}
	}
	seen := make(map[id.RoomID]bool, len(candidates))
	out := make([]targetChoice, 0, len(candidates))
	for _, candidate := range candidates {
		if seen[candidate.ID] {
			continue
		}
		info, ok := r.selectableRoom(candidate.ID)
		if !ok || spaces.KindFor(info) != candidate.Kind {
			continue
		}
		choice, ok := r.eligibleTarget(ctx, o, manifest, spec, info)
		if !ok {
			continue
		}
		seen[candidate.ID] = true
		out = append(out, choice)
	}
	sortTargetChoices(out)
	return out, nil
}

// planTargetChoices is the shared discovery pipeline for typed commands,
// choosers and assistant actions. Authorization remains in execute; this
// function only narrows useful choices and makes the implicit-target decision.
func (r *Router) planTargetChoices(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, surface commandSurface, args framework.Arguments) (targetPlan, error) {
	choices, err := r.commandTargets(ctx, o, manifest, spec, args)
	if err != nil {
		return targetPlan{}, err
	}
	choices = r.applicableChoices(ctx, o, manifest, spec, args, choices)
	return r.planTarget(ctx, o, manifest, spec, surface, args, choices), nil
}

// applicableChoices removes targets for which a command has no useful
// operation right now. It is used for user-facing target choosers and for
// model discovery. It deliberately does not narrow authorization: explicit
// commands reach the handler and can explain why nothing would change.
func (r *Router) applicableChoices(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, args framework.Arguments, choices []targetChoice) []targetChoice {
	if spec.Applicable == nil || len(choices) == 0 {
		return choices
	}
	out := make([]targetChoice, 0, len(choices))
	for _, choice := range choices {
		cctx := r.commandContext(ctx, o, manifest, spec, framework.Target{Kind: choice.Kind, ID: choice.ID}, args, r.roleFor(ctx, o.Actor, choice.Kind, choice.ID, spec))
		if spec.Applicable(ctx, cctx) {
			out = append(out, choice)
		}
	}
	return out
}

// currentKindAllowed reports whether a command can act on the current
// room/Space type. It deliberately ignores authorization so a denied local
// default is never replaced by a broader parent target.
func (r *Router) currentKindAllowed(o origin, spec framework.CommandSpec) bool {
	if o.IsDM {
		return false
	}
	info, ok := r.selectableRoom(o.RoomID)
	return ok && r.targetAllowed(spec, spaces.KindFor(info))
}

func (r *Router) targetInSourceScope(o origin, target framework.Target) bool {
	if !containsTarget(r.locationTargets(o.RoomID), target.Kind, target.ID) {
		return false
	}
	return r.targetSelectable(target.Kind, target.ID)
}

func (r *Router) targetAvailableInDM(kind spaces.Kind, roomID id.RoomID) bool {
	return r.targetSelectable(kind, roomID)
}

func (r *Router) expand(ctx context.Context, target spaces.Target) framework.Target {
	nodes := append([]spaces.Node(nil), r.spaces.Tree(ctx, target)...)
	return framework.Target{Kind: target.Kind, ID: target.ID, Nodes: nodes}
}

func targetForChoice(choice targetChoice) framework.Target {
	return framework.Target{Kind: choice.Kind, ID: choice.ID}
}

// currentChoice returns the target matching the current room when it is one of
// the authorized choices. In group conversations commands that can act on the
// current room/Space use it as their default; an enclosing Space remains
// selectable explicitly by typed commands when a command targets Spaces only.
func currentChoice(o origin, choices []targetChoice) (targetChoice, bool) {
	if o.IsDM {
		return targetChoice{}, false
	}
	for _, choice := range choices {
		if choice.ID == o.RoomID && choice.Kind != "" {
			return choice, true
		}
	}
	return targetChoice{}, false
}

// targetPlan is the single target-selection decision for typed commands and
// AI tools. A plan either has a resolved target, needs an explicit framework
// prompt, or carries a user-facing problem.
type targetPlan struct {
	target      framework.Target
	hasTarget   bool
	choices     []targetChoice
	needsChoice bool
	problem     string
}

func normalizeTargetFragment(value string) string {
	value = strings.TrimSpace(strings.Trim(value, `"'`))
	value = strings.TrimRight(value, ".!?;:,")
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func (r *Router) contextOnlyProblem(o origin, spec framework.CommandSpec) string {
	if o.IsDM {
		return "This command only works inside a room or Space."
	}
	return "This command is not available here."
}

func (r *Router) planTarget(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, surface commandSurface, args framework.Arguments, choices []targetChoice) targetPlan {
	if !o.valid() {
		return targetPlan{problem: "That command is not available."}
	}
	if spec.ContextOnly {
		info, ok := r.selectableRoom(o.RoomID)
		if !ok || o.IsDM || !r.targetAllowed(spec, spaces.KindFor(info)) || len(choices) == 0 {
			return targetPlan{problem: r.contextOnlyProblem(o, spec)}
		}
		if !r.roleAllowed(ctx, o.Actor, spaces.KindFor(info), info.RoomID, manifest, spec) {
			return targetPlan{problem: "That command is not available to you here."}
		}
		return targetPlan{target: framework.Target{Kind: spaces.KindFor(info), ID: info.RoomID}, hasTarget: true}
	}
	if len(choices) == 0 {
		return targetPlan{problem: r.missingTargetProblem(ctx, o, manifest, spec, surface, args)}
	}
	if o.IsDM {
		if len(choices) == 1 {
			return targetPlan{target: targetForChoice(choices[0]), hasTarget: true}
		}
		return targetPlan{choices: choices, needsChoice: true}
	}
	if selected, ok := currentChoice(o, choices); ok {
		return targetPlan{target: targetForChoice(selected), hasTarget: true}
	}
	if spec.ResolveTargets == nil && r.currentKindAllowed(o, spec) {
		// The current room/Space type is the default. Never fall through to
		// a broader parent merely because the actor lacks local authority.
		// For an AI tool call, an authorized enclosing target may still be
		// offered explicitly rather than silently selected.
		if surface.chat() && len(choices) > 0 {
			return targetPlan{choices: choices, needsChoice: true}
		}
		info, _ := r.bot.RoomInfo(o.RoomID)
		_, problem := r.authorizationError(ctx, o, manifest, spec, framework.Target{Kind: spaces.KindFor(info), ID: o.RoomID}, args, surface)
		if problem == "" {
			problem = "That command is not available here."
		}
		return targetPlan{problem: problem}
	}
	if len(choices) == 1 {
		return targetPlan{target: targetForChoice(choices[0]), hasTarget: true}
	}
	return targetPlan{choices: choices, needsChoice: true}
}

func (r *Router) missingTargetProblem(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, surface commandSurface, args framework.Arguments) string {
	if spec.Applicable != nil {
		return "No eligible Space or room currently has a use for this action."
	}
	if spec.ResolveTargets != nil {
		return fmt.Sprintf("%s has no eligible target available here.", manifest.Name)
	}
	if o.IsDM {
		return fmt.Sprintf("Permission denied: no authorized target is available for %s.", manifest.Name)
	}
	for _, loc := range r.locationTargets(o.RoomID) {
		if !r.targetAllowed(spec, loc.Kind) {
			continue
		}
		_, problem := r.authorizationError(ctx, o, manifest, spec, framework.Target{Kind: loc.Kind, ID: loc.ID}, args, surface)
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
