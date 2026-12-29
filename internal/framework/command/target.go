// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/matrixid"
	"github.com/plauderparty/butler/internal/spaces"
)

var (
	choiceNumberPattern    = regexp.MustCompile(`(?i)^(?:#|no\.?|nr\.?|number)?\s*([0-9]{1,3})\s*[.)]?$`)
	errAmbiguousTargetName = errors.New("ambiguous target name")
	errUnknownTarget       = errors.New("unknown target")
)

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

func (r *Router) resolveTargetReply(ctx context.Context, o origin, text string, candidates []targetChoice) (framework.Target, error) {
	text = strings.TrimSpace(text)
	if match := choiceNumberPattern.FindStringSubmatch(text); len(match) == 2 {
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 1 || n > len(candidates) {
			return framework.Target{}, errUnknownTarget
		}
		return targetForChoice(candidates[n-1]), nil
	}
	normalized := normalizeTargetReplyName(text)
	var matches []targetChoice
	for _, candidate := range candidates {
		if normalized != "" && normalizeTargetReplyName(candidate.Label) == normalized {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		return targetForChoice(matches[0]), nil
	}
	if len(matches) > 1 {
		return framework.Target{}, errAmbiguousTargetName
	}
	target, err := r.resolveScopedTarget(ctx, o, nil, text)
	if err != nil {
		return framework.Target{}, errUnknownTarget
	}
	return target, nil
}

func normalizeTargetReplyName(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, `"'`)
	value = strings.TrimRight(value, ".!?;")
	return strings.ToLower(strings.TrimSpace(value))
}

func targetFollowUpError(err error) string {
	if errors.Is(err, errAmbiguousTargetName) {
		return "More than one Space or room has that name. Please reply with its number, or say cancel."
	}
	return "I'm afraid I couldn't find that Space or room. Please reply with a listed number or name, or say cancel."
}

// resolveScopedTarget is the one raw-reference resolver for typed flags and
// follow-up replies. Kind and location scope are checked before any handler.
func (r *Router) resolveScopedTarget(ctx context.Context, o origin, expected *spaces.Kind, raw string) (framework.Target, error) {
	roomID, err := r.resolveRoomID(ctx, raw)
	if err != nil {
		return framework.Target{}, err
	}
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return framework.Target{}, errors.New("that Space or room is not known to Butler")
	}
	label := framework.RoomLabel(info)
	if info.Membership != event.MembershipJoin {
		return framework.Target{}, fmt.Errorf("Butler isn't in %s", label)
	}
	actual := spaces.KindFor(info)
	if expected != nil && *expected != actual {
		if *expected == spaces.KindSpace {
			return framework.Target{}, fmt.Errorf("%s is a room, not a Space", label)
		}
		return framework.Target{}, fmt.Errorf("%s is a Space, not a room", label)
	}
	target := framework.Target{Kind: actual, ID: roomID}
	if o.IsDM {
		if !r.targetAvailableInDM(actual, roomID) {
			return framework.Target{}, fmt.Errorf("%s isn't available here", label)
		}
	} else if !r.targetInSourceScope(o, target) {
		return framework.Target{}, fmt.Errorf("%s is outside this conversation; use a direct chat to manage another Space", label)
	}
	return target, nil
}

func targetPrompt(manifest framework.Manifest, candidates []targetChoice) string {
	var b strings.Builder
	if len(candidates) <= 1 {
		fmt.Fprintf(&b, "%s needs a Space or room. Which one should I use?\n", manifest.Name)
	} else {
		fmt.Fprintf(&b, "Which Space or room should I use for %s?\n", manifest.Name)
	}
	if len(candidates) == 0 {
		b.WriteString("No Space or room is available to you here. Say cancel to stop.")
		return strings.TrimSpace(b.String())
	}
	b.WriteString("Reply with a number or name, or say cancel:")
	next := 1
	for _, section := range []struct {
		title string
		kind  spaces.Kind
	}{
		{title: "Spaces", kind: spaces.KindSpace},
		{title: "Rooms", kind: spaces.KindRoom},
	} {
		var lines []string
		for _, candidate := range candidates {
			if candidate.Kind != section.kind {
				continue
			}
			lines = append(lines, fmt.Sprintf("%d. %s", next, candidate.Label))
			next++
		}
		if len(lines) == 0 {
			continue
		}
		b.WriteString("\n\n" + section.title + ":\n" + strings.Join(lines, "\n"))
	}
	return strings.TrimSpace(b.String())
}

func (r *Router) targetLabel(kind spaces.Kind, roomID id.RoomID) string {
	if info, ok := r.bot.RoomInfo(roomID); ok {
		return framework.RoomLabel(info)
	}
	return framework.KindLabel(kind)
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
