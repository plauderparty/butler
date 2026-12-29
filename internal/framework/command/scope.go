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
	if evt == nil || evt.Sender == "" || evt.RoomID == "" {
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
// rooms and descendants are deliberately absent.
func (r *Router) locationTargets(roomID id.RoomID) []targetChoice {
	info, ok := r.bot.RoomInfo(roomID)
	if !ok || info.Membership != event.MembershipJoin || info.IsDM() {
		return nil
	}
	out := []targetChoice{targetChoiceFromInfo(info)}
	if info.IsSpace() {
		return out
	}
	for _, parentID := range r.spaces.VerifiedParents(roomID) {
		parent, ok := r.bot.RoomInfo(parentID)
		if !ok || !parent.IsSpace() || parent.Membership != event.MembershipJoin {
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

// commandTargets returns the targets an actor may use for one command from
// this origin. It is both the catalog filter and the invocation candidate set;
// the actual permission is checked again immediately before execution.
func (r *Router) commandTargets(o origin, manifest framework.Manifest, spec framework.CommandSpec) []targetChoice {
	if !o.valid() {
		return nil
	}
	if !o.IsDM {
		var out []targetChoice
		for _, item := range r.locationTargets(o.RoomID) {
			if !r.targetAllowed(spec, item.Kind) {
				continue
			}
			if !r.roleAllowed(o.Actor, item.Kind, item.ID, manifest, spec) {
				continue
			}
			out = append(out, item)
		}
		sortTargetChoices(out)
		return out
	}
	return r.allAuthorizedTargets(o.Actor, manifest, spec)
}

// currentKindAllowed reports whether a command can act on the current
// room/Space type. It deliberately ignores authorization so a denied local
// default is never replaced by a broader parent target.
func (r *Router) currentKindAllowed(o origin, spec framework.CommandSpec) bool {
	if o.IsDM {
		return false
	}
	info, ok := r.bot.RoomInfo(o.RoomID)
	if !ok || info.Membership != event.MembershipJoin {
		return false
	}
	return r.targetAllowed(spec, spaces.KindFor(info))
}

func (r *Router) allAuthorizedTargets(actor id.UserID, manifest framework.Manifest, spec framework.CommandSpec) []targetChoice {
	seen := make(map[id.RoomID]bool)
	var out []targetChoice
	for _, roomID := range r.bot.RoomIDs() {
		if seen[roomID] {
			continue
		}
		seen[roomID] = true
		info, ok := r.bot.RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || info.IsDM() {
			continue
		}
		kind := spaces.KindFor(info)
		if !r.targetAllowed(spec, kind) {
			continue
		}
		if !r.roleAllowed(actor, kind, info.RoomID, manifest, spec) {
			continue
		}
		out = append(out, targetChoiceFromInfo(info))
	}
	sortTargetChoices(out)
	return out
}

func (r *Router) targetInSourceScope(o origin, target framework.Target) bool {
	if !containsTarget(r.locationTargets(o.RoomID), target.Kind, target.ID) {
		return false
	}
	info, ok := r.bot.RoomInfo(target.ID)
	return ok && info.Membership == event.MembershipJoin && spaces.KindFor(info) == target.Kind
}

func (r *Router) targetAvailableInDM(kind spaces.Kind, roomID id.RoomID) bool {
	info, ok := r.bot.RoomInfo(roomID)
	return ok && info.Membership == event.MembershipJoin && !info.IsDM() && spaces.KindFor(info) == kind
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

// planTargetWithHint applies an untrusted, user-stated name fragment only to
// the command's already-authorized target choices. A named target never falls
// through to the default target: no match fails closed and multiple matches
// become a bounded framework choice prompt over matching authorized targets.
func (r *Router) planTargetWithHint(
	o origin,
	manifest framework.Manifest,
	spec framework.CommandSpec,
	surface commandSurface,
	choices []targetChoice,
	hint string,
) targetPlan {
	if strings.TrimSpace(hint) == "" {
		return r.planTarget(o, manifest, spec, surface, choices)
	}
	if !o.valid() {
		return targetPlan{problem: "That command is not available."}
	}
	hint = normalizeTargetFragment(hint)
	if hint == "" || len(choices) == 0 {
		return targetPlan{problem: "I couldn't find a matching Space or room that you can use here."}
	}
	matches := make([]targetChoice, 0, len(choices))
	for _, choice := range choices {
		if strings.Contains(normalizeTargetFragment(choice.Label), hint) {
			matches = append(matches, choice)
		}
	}
	switch len(matches) {
	case 0:
		return targetPlan{problem: "I couldn't find a matching Space or room that you can use here."}
	case 1:
		return targetPlan{target: targetForChoice(matches[0]), hasTarget: true}
	default:
		return targetPlan{choices: matches, needsChoice: true}
	}
}

func normalizeTargetFragment(value string) string {
	value = strings.TrimSpace(strings.Trim(value, `"'`))
	value = strings.TrimRight(value, ".!?;:,")
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func (r *Router) planTarget(o origin, manifest framework.Manifest, spec framework.CommandSpec, surface commandSurface, choices []targetChoice) targetPlan {
	if !o.valid() {
		return targetPlan{problem: "That command is not available."}
	}
	if len(choices) == 0 {
		return targetPlan{problem: r.missingTargetProblem(o, manifest, spec, surface)}
	}
	if o.IsDM {
		return targetPlan{choices: choices, needsChoice: true}
	}
	if selected, ok := currentChoice(o, choices); ok {
		return targetPlan{target: targetForChoice(selected), hasTarget: true}
	}
	if r.currentKindAllowed(o, spec) {
		// The current room/Space type is the default. Never fall through to
		// a broader parent merely because the actor lacks local authority.
		// For an AI tool call, an authorized enclosing target may still be
		// offered explicitly rather than silently selected.
		if surface.chat() && len(choices) > 0 {
			return targetPlan{choices: choices, needsChoice: true}
		}
		info, _ := r.bot.RoomInfo(o.RoomID)
		_, problem := r.authorizationError(o, manifest, spec, framework.Target{Kind: spaces.KindFor(info), ID: o.RoomID}, surface)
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

func (r *Router) missingTargetProblem(o origin, manifest framework.Manifest, spec framework.CommandSpec, surface commandSurface) string {
	if o.IsDM {
		return fmt.Sprintf("Permission denied: no authorized target is available for %s.", manifest.Name)
	}
	for _, loc := range r.locationTargets(o.RoomID) {
		if !r.targetAllowed(spec, loc.Kind) {
			continue
		}
		_, problem := r.authorizationError(o, manifest, spec, framework.Target{Kind: loc.Kind, ID: loc.ID}, surface)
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
