// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"sort"
	"strings"
	"unicode"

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
	label := promptLabel(info.DisplayName())
	if label == "" {
		label = string(info.RoomID)
	}
	return targetChoice{Kind: spaces.KindFor(info), ID: info.RoomID, Label: label}
}

func promptLabel(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	const maxLabelRunes = 80
	if runes := []rune(value); len(runes) > maxLabelRunes {
		value = string(runes[:maxLabelRunes]) + "…"
	}
	return value
}

func sortTargetChoices(items []targetChoice) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind == spaces.KindSpace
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

func (r *Router) targetByChoice(ctx context.Context, choice targetChoice) framework.Target {
	return r.expand(ctx, spaces.Target{Kind: choice.Kind, ID: choice.ID})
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

// commandAvailability tells the model where a listed command may act without
// exposing identifiers or transferring target selection to the model.
func (r *Router) commandAvailability(o origin, spec framework.CommandSpec, choice []targetChoice) string {
	if o.IsDM {
		return "Available in direct chat. Butler asks the user to choose from their authorized Spaces or rooms; do not provide a target."
	}
	if selected, ok := currentChoice(o, choice); ok {
		if selected.Kind == spaces.KindRoom {
			return "Acts on this room. No target argument exists."
		}
		return "Acts on this Space. No target argument exists."
	}
	if r.currentKindAllowed(o, spec) {
		return "The current room or Space is not authorized for this command. Butler may ask the user to choose an authorized enclosing target; do not provide a target."
	}
	if len(choice) == 1 {
		switch choice[0].Kind {
		case spaces.KindSpace:
			if info, ok := r.bot.RoomInfo(o.RoomID); ok && info.IsSpace() && info.RoomID == choice[0].ID {
				return "Acts only on this Space. No target argument exists."
			}
			return "Acts only on the Space enclosing this room. No target argument exists."
		default:
			return "Acts only on this room. No target argument exists."
		}
	}
	hasRoom, hasSpace := false, false
	for _, item := range choice {
		if item.Kind == spaces.KindRoom {
			hasRoom = true
		} else {
			hasSpace = true
		}
	}
	switch {
	case hasRoom && hasSpace:
		return "Butler asks whether to act on this room or its enclosing Space; do not provide a target."
	case hasSpace:
		return "This conversation belongs to several eligible Spaces. Butler asks which Space to act on; do not provide a target."
	default:
		return "Butler asks the user to choose an authorized target; do not provide a target."
	}
}
