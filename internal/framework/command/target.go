// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/spaces"
)

func (r *Router) chatTargetByID(ctx context.Context, kind spaces.Kind, roomID id.RoomID) (framework.Target, string) {
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return framework.Target{}, fmt.Sprintf("Target error: %s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return framework.Target{}, fmt.Sprintf("Target error: butler is not joined to %s", roomID)
	}
	actual := spaces.KindFor(info)
	if kind == spaces.KindSpace && actual != spaces.KindSpace {
		return framework.Target{}, fmt.Sprintf("Target error: %s is a room, not a Space", roomID)
	}
	if kind == spaces.KindRoom && actual != spaces.KindRoom {
		return framework.Target{}, fmt.Sprintf("Target error: %s is a Space, not a room", roomID)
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

func (r *Router) resolveTarget(ctx context.Context, explicit explicitTarget) (framework.Target, error) {
	roomID, err := r.resolveRoomID(ctx, explicit.raw)
	if err != nil {
		return framework.Target{}, err
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return framework.Target{}, fmt.Errorf("%s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return framework.Target{}, fmt.Errorf("butler is not joined to %s", roomID)
	}
	actual := spaces.KindFor(info)
	if explicit.kind == spaces.KindSpace && actual != spaces.KindSpace {
		return framework.Target{}, fmt.Errorf("%s is a room, not a Space", roomID)
	}
	if explicit.kind == spaces.KindRoom && actual != spaces.KindRoom {
		return framework.Target{}, fmt.Errorf("%s is a Space, not a room", roomID)
	}
	return r.expand(ctx, spaces.Target{Kind: actual, ID: roomID}), nil
}

func (r *Router) expand(ctx context.Context, target spaces.Target) framework.Target {
	nodes := r.spaces.Tree(ctx, target)
	nodes = append([]spaces.Node(nil), nodes...)
	return framework.Target{Kind: target.Kind, ID: target.ID, Nodes: nodes}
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

func (r *Router) targetPrompt(actor id.UserID, manifest framework.Manifest, spec framework.CommandSpec) string {
	candidates := r.candidates(actor, spec.Targets, spec.MinimumRole(manifest), spec)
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
	info framework.RoomInfo
	kind spaces.Kind
}

func (r *Router) candidates(actor id.UserID, allowed []spaces.Kind, required access.Role, spec framework.CommandSpec) []candidate {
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
		if !r.roleFor(actor, kind, info.RoomID, spec).AtLeast(required) {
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

func (r *Router) targetFromDMReply(ctx context.Context, actor id.UserID, manifest framework.Manifest, spec framework.CommandSpec, text string) (framework.Target, error) {
	candidates := r.candidates(actor, spec.Targets, spec.MinimumRole(manifest), spec)
	if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= len(candidates) {
		c := candidates[n-1]
		return r.expand(ctx, spaces.Target{Kind: c.kind, ID: c.info.RoomID}), nil
	}
	roomID, err := r.resolveRoomID(ctx, text)
	if err != nil {
		return framework.Target{}, err
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return framework.Target{}, fmt.Errorf("%s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return framework.Target{}, fmt.Errorf("butler is not joined to %s", roomID)
	}
	return r.expand(ctx, spaces.Target{Kind: spaces.KindFor(info), ID: roomID}), nil
}

func targetAllowed(allowed []spaces.Kind, kind spaces.Kind) bool {
	for _, k := range allowed {
		if k == kind {
			return true
		}
	}
	return len(allowed) == 0
}
