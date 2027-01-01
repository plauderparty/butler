// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) requireSpace(spaceID id.RoomID) (framework.RoomInfo, error) {
	info, ok := f.host.Rooms().Info(spaceID)
	if !ok || !info.IsSpace() || info.Membership != event.MembershipJoin || info.OwnerKicked {
		return framework.RoomInfo{}, fmt.Errorf("%s is not a joined Space", f.spaceLabel(spaceID))
	}
	if f.host.Rooms().Protected(spaceID) {
		return framework.RoomInfo{}, fmt.Errorf("%s is reserved for server administration and cannot be used", framework.RoomLabel(info))
	}
	return info, nil
}

func (f *Feature) requireSpaceAdmin(ctx context.Context, actor id.UserID, spaceID id.RoomID) error {
	if !f.host.Authorize(ctx, actor, framework.KindSpace, spaceID, framework.Owner) {
		return errors.New("you are not an owner of this Space")
	}
	_, err := f.requireSpace(spaceID)
	return err
}

func (f *Feature) requireActorMember(ctx context.Context, spaceID id.RoomID, actor id.UserID) error {
	state, known, err := f.host.Rooms().RefreshMember(ctx, spaceID, actor)
	if err != nil {
		return fmt.Errorf("verify Space membership: %w", err)
	}
	if !known || state.Membership != event.MembershipJoin {
		return errors.New("you are not a member of this Space")
	}
	return nil
}

// parseRoomRef resolves a complete room ID or alias. It returns found=false
// for a display-name reference that still needs name matching.
func (f *Feature) parseRoomRef(ctx context.Context, raw string) (id.RoomID, bool, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "!") && !strings.HasPrefix(raw, "#") {
		return "", false, nil
	}
	roomID, err := f.host.Rooms().ResolveRoom(ctx, raw)
	if err != nil {
		return "", false, err
	}
	return roomID, true, nil
}

func nodeMatchesKind(node framework.Node, wantSpace bool) bool {
	if wantSpace {
		return node.Kind == framework.KindSpace
	}
	return node.Kind == framework.KindRoom
}

func (f *Feature) validateSpaceNode(node framework.Node, rootID id.RoomID, wantSpace bool) error {
	label := framework.RoomLabel(node.Info)
	rootLabel := f.spaceLabel(rootID)
	if wantSpace {
		if node.Kind != framework.KindSpace || !node.Joined {
			return fmt.Errorf("%s is not a joined Space in %s", label, rootLabel)
		}
		if f.host.Rooms().Protected(node.RoomID) {
			return fmt.Errorf("%s is reserved for server administration", label)
		}
		return nil
	}
	if node.Kind != framework.KindRoom || !node.Joined {
		return fmt.Errorf("%s is not a joined channel of %s", label, rootLabel)
	}
	if f.host.Rooms().Protected(node.RoomID) {
		return fmt.Errorf("%s is reserved for server administration", label)
	}
	if framework.RequiresReciprocal(node.Info) && !node.Verified {
		return fmt.Errorf("%s is a private channel without a reciprocal Space link", label)
	}
	return nil
}

func (f *Feature) validateDestinationNode(node framework.Node) error {
	label := framework.RoomLabel(node.Info)
	if node.Kind != framework.KindSpace || !node.Joined {
		return fmt.Errorf("%s is not a joined Space", label)
	}
	info, ok := f.host.Rooms().Info(node.RoomID)
	if !ok || !framework.CanSendEvent(info, f.host.UserID(), event.StateSpaceChild) {
		return fmt.Errorf("Butler lacks permission to manage children of %s", label)
	}
	return nil
}

func (f *Feature) findTreeNode(ctx context.Context, rootID, roomID id.RoomID, wantSpace bool) (framework.Node, error) {
	for _, node := range f.host.Spaces().Tree(ctx, framework.KindSpace, rootID) {
		if node.RoomID != roomID {
			continue
		}
		if err := f.validateSpaceNode(node, rootID, wantSpace); err != nil {
			return framework.Node{}, err
		}
		return node, nil
	}
	if wantSpace {
		return framework.Node{}, fmt.Errorf("%s is not a Space in %s", f.spaceLabel(roomID), f.spaceLabel(rootID))
	}
	return framework.Node{}, fmt.Errorf("%s is not a channel of %s", f.roomLabel(roomID), f.spaceLabel(rootID))
}

func roomMatchesRef(info framework.RoomInfo, raw string) bool {
	if strings.EqualFold(strings.TrimSpace(info.DisplayName()), raw) {
		return true
	}
	alias := string(info.CanonicalAlias())
	return alias != "" && strings.EqualFold(alias, raw)
}

func (f *Feature) resolveSpaceNode(ctx context.Context, spaceID id.RoomID, raw string, wantSpace bool) (framework.Node, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return framework.Node{}, errors.New("room or Space is required")
	}
	if roomID, ok, err := f.parseRoomRef(ctx, raw); err != nil {
		return framework.Node{}, err
	} else if ok {
		return f.findTreeNode(ctx, spaceID, roomID, wantSpace)
	}
	var matches []framework.Node
	for _, node := range f.host.Spaces().Tree(ctx, framework.KindSpace, spaceID) {
		if (!wantSpace && node.RoomID == spaceID) || !nodeMatchesKind(node, wantSpace) || !roomMatchesRef(node.Info, raw) {
			continue
		}
		if err := f.validateSpaceNode(node, spaceID, wantSpace); err != nil {
			return framework.Node{}, err
		}
		matches = append(matches, node)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		kind := "channel"
		if wantSpace {
			kind = "Space"
		}
		return framework.Node{}, fmt.Errorf("no %s named %q found inside Space %s", kind, raw, f.spaceLabel(spaceID))
	}
	return framework.Node{}, fmt.Errorf("ambiguous name %q; please use a more specific name or alias", raw)
}

var (
	errUnknownDestination    = errors.New("unknown destination Space")
	errUnknownRequestChannel = errors.New("unknown request channel")
)

func (f *Feature) matchConfiguredRooms(ctx context.Context, raw string, ids []string, label string, notFound error) (id.RoomID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if roomID, ok, err := f.parseRoomRef(ctx, raw); err != nil {
		return "", err
	} else if ok {
		for _, configured := range ids {
			if configured == string(roomID) {
				return roomID, nil
			}
		}
		return "", fmt.Errorf("%s is not a configured %s", f.roomLabel(roomID), label)
	}
	var matches []id.RoomID
	for _, configured := range ids {
		info, ok := f.host.Rooms().Info(id.RoomID(configured))
		if ok && roomMatchesRef(info, raw) {
			matches = append(matches, id.RoomID(configured))
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous %s name %q", label, raw)
	}
	return "", fmt.Errorf("%w %q", notFound, raw)
}

func (f *Feature) matchConfiguredDestination(ctx context.Context, cfg SpaceConfig, raw string) (id.RoomID, error) {
	return f.matchConfiguredRooms(ctx, raw, cfg.Destinations, "destination Space", errUnknownDestination)
}

func (f *Feature) matchConfiguredChannel(ctx context.Context, cfg SpaceConfig, raw string) (id.RoomID, error) {
	ids := make([]string, 0, len(cfg.RequestChannels))
	for _, ch := range cfg.RequestChannels {
		ids = append(ids, ch.RoomID)
	}
	return f.matchConfiguredRooms(ctx, raw, ids, "request channel", errUnknownRequestChannel)
}

func (f *Feature) resolveConfiguredDestination(ctx context.Context, spaceID id.RoomID, cfg SpaceConfig, raw string) (id.RoomID, string, error) {
	if len(cfg.Destinations) == 0 {
		return "", "", errors.New("no destination Space is configured")
	}
	if strings.TrimSpace(raw) == "" {
		if len(cfg.Destinations) != 1 {
			return "", "", fmt.Errorf("choose a destination Space: %s", f.destinationList(cfg))
		}
		raw = cfg.Destinations[0]
	}
	destID, err := f.matchConfiguredDestination(ctx, cfg, raw)
	if err != nil {
		return "", "", fmt.Errorf("%w; configured: %s", err, f.destinationList(cfg))
	}
	node, err := f.findTreeNode(ctx, spaceID, destID, true)
	if err != nil {
		return "", "", err
	}
	if err := f.validateDestinationNode(node); err != nil {
		return "", "", err
	}
	return destID, framework.RoomLabel(node.Info), nil
}

func (f *Feature) destinationList(cfg SpaceConfig) string {
	names := make([]string, 0, len(cfg.Destinations))
	for _, dest := range cfg.Destinations {
		label := "Unnamed Space"
		if info, ok := f.host.Rooms().Info(id.RoomID(dest)); ok {
			label = framework.RoomLabel(info)
		}
		names = append(names, label)
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func (f *Feature) roomLabel(roomID id.RoomID) string {
	return f.host.Label(framework.KindRoom, roomID)
}

func (f *Feature) spaceLabel(spaceID id.RoomID) string {
	return f.host.Label(framework.KindSpace, spaceID)
}

func (f *Feature) recordLabel(rec RoomRecord) string {
	return f.host.Label(framework.KindRoom, id.RoomID(rec.RoomID))
}

func (f *Feature) parseUsers(raw string, actor id.UserID) ([]id.UserID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	defaultServer := string(f.host.UserID())
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	seen := make(map[id.UserID]bool, len(parts))
	out := make([]id.UserID, 0, len(parts))
	botID := f.host.UserID()
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		userID, ok := framework.NormalizeUserID(part, defaultServer)
		if !ok {
			return nil, fmt.Errorf("%q is not a valid user ID or localpart", part)
		}
		if f.host.IsProtectedUser(userID) {
			return nil, fmt.Errorf("%s is a protected server account and cannot be invited", userID)
		}
		if userID == actor || (botID != "" && userID == botID) || seen[userID] {
			continue
		}
		seen[userID] = true
		out = append(out, userID)
	}
	return out, nil
}

func (f *Feature) validateSpaceMemberUsers(ctx context.Context, spaceID id.RoomID, users []id.UserID) error {
	for _, userID := range users {
		if f.host.IsProtectedUser(userID) {
			return fmt.Errorf("%s is a protected server account and cannot be invited", userID)
		}
		state, known, err := f.host.Rooms().RefreshMember(ctx, spaceID, userID)
		if err != nil {
			return fmt.Errorf("verify membership of %s: %w", userID, err)
		}
		if !known || state.Membership != event.MembershipJoin {
			return fmt.Errorf("%s is not a member of this Space", userID)
		}
	}
	return nil
}

func (f *Feature) isLocalUser(userID id.UserID) bool {
	ourServer := framework.ServerName(string(f.host.UserID()))
	server := framework.ServerName(string(userID))
	return server != "" && ourServer != "" && server == ourServer
}

func userLocalpart(userID id.UserID) string {
	raw := strings.TrimPrefix(string(userID), "@")
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		raw = raw[:idx]
	}
	return raw
}

func (f *Feature) roomDisplayName(actor id.UserID, requestRoom id.RoomID, spaceID id.RoomID) string {
	for _, roomID := range []id.RoomID{requestRoom, spaceID} {
		if state, ok := f.host.Rooms().Member(roomID, actor); ok && strings.TrimSpace(state.DisplayName) != "" {
			return state.DisplayName
		}
	}
	return userLocalpart(actor)
}

func (f *Feature) buildRoomName(prefix string, actor id.UserID, requestRoom id.RoomID, spaceID id.RoomID) string {
	prefix = sanitizeRoomNamePart(prefix)
	if prefix == "" {
		prefix = defaultPrefix
	}
	prefix = truncateRunes(prefix, maxPrefixRunes)
	name := sanitizeRoomNamePart(f.roomDisplayName(actor, requestRoom, spaceID))
	if name == "" {
		name = sanitizeRoomNamePart(userLocalpart(actor))
	}
	if name == "" {
		name = "user"
	}
	remaining := maxNameRunes - len([]rune(prefix))
	if remaining < 1 {
		prefix = truncateRunes(prefix, maxNameRunes-1)
		remaining = 1
	}
	return prefix + truncateRunes(name, remaining)
}

func sanitizeRoomNamePart(raw string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if b.Len() > 0 && !lastSpace {
				b.WriteByte(' ')
			}
			lastSpace = true
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return strings.TrimSpace(string(runes[:max]))
}
