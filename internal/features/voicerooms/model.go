// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func visibilityParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "visibility",
		Summary:      "public (all Space members can join) or private (invite only); defaults to public unless invitees are named",
		ModelSummary: "Visibility of the room: public lets all Space members join; private is invite-only. Use the user's choice; after asking, fill in their answer.",
		Type:         framework.ParameterWord,
	}
}

func createDestinationParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "destination",
		Summary:      "Optional configured destination Space",
		ModelSummary: "Destination Space for the room. Choose one of the listed configured destination names.",
		Type:         framework.ParameterWord,
	}
}

func usersParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "users",
		Summary:      "Optional users to invite or add automatically; must already be in this Space",
		ModelSummary: "Optional Space members to invite or add automatically, as a comma-separated list of usernames. Naming invitees implies a private room unless visibility is also given.",
		Type:         framework.ParameterList,
	}
}

func setupSubspaceParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "subspace",
		Summary:      "Optional destination Space name, #alias:server or room ID; defaults to the Space itself",
		ModelSummary: "Optional destination Space name inside the target Space; omit to use the Space itself.",
		Type:         framework.ParameterWord,
	}
}

func setupRoomParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "room",
		Summary:      "Optional request channel name, #alias:server or room ID; required in direct chats",
		ModelSummary: "Text channel that should accept temporary room requests; required in a direct chat.",
		Type:         framework.ParameterWord,
	}
}

func moveSubspaceParameter() framework.Parameter {
	return framework.Parameter{
		Name:         "subspace",
		Summary:      "Configured destination Space name, #alias:server or room ID",
		ModelSummary: "Configured destination Space to move the room to.",
		Type:         framework.ParameterWord,
		Required:     true,
	}
}

// createContext resolves the enabled request-channel configuration required to
// create a temporary room. Discovery, model parameters and assistant context
// facts all share this single readiness rule.
func (f *Feature) createContext(sourceRoom id.RoomID) (spaceSetting, RequestChannelConfig, bool, error) {
	entry, channel, ok, err := f.findRequestConfig(sourceRoom)
	if err != nil || !ok || len(entry.Config.Destinations) == 0 {
		return spaceSetting{}, RequestChannelConfig{}, false, err
	}
	return entry, channel, true, nil
}

// modelCreateParameters exposes only real configured destinations to the
// model. Bound channels and single-destination Spaces omit the choice entirely;
// the handler resolves their unique default. Multiple destinations become a
// required enum of current labels, so the model can neither invent a room name
// nor choose an unconfigured Space. Visibility is required for the model so an
// action cannot silently fall back to a default instead of asking the user.
func (f *Feature) modelCreateParameters(ctx context.Context, q framework.TargetQuery) ([]framework.Parameter, error) {
	entry, channel, ok, err := f.createContext(q.SourceRoom)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("voice-rooms: source is not an enabled request channel with a configured destination")
	}
	visibility := visibilityParameter()
	visibility.Type = framework.ParameterEnum
	visibility.Values = []string{framework.TemporaryRoomVisibilityPrivate, framework.TemporaryRoomVisibilityPublic}
	visibility.Required = true
	params := []framework.Parameter{visibility}
	if channel.SubspaceID == "" && len(entry.Config.Destinations) > 1 {
		choices, err := f.modelDestinationChoices(ctx, entry.SpaceID, entry.Config)
		if err != nil {
			return nil, err
		}
		destination := createDestinationParameter()
		destination.Type = framework.ParameterEnum
		destination.Required = true
		destination.Values = choices
		destination.Phrases = true
		params = append(params, destination)
	}
	params = append(params, usersParameter())
	return params, nil
}

// modelMoveParameters constrains the move destination to configured Spaces.
func (f *Feature) modelMoveParameters(ctx context.Context, q framework.TargetQuery) ([]framework.Parameter, error) {
	spaceID, cfg, ok, err := f.modelMoveConfig(ctx, q)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("voice-rooms: no enabled configuration for move")
	}
	choices, err := f.modelDestinationChoices(ctx, spaceID, cfg)
	if err != nil {
		return nil, err
	}
	move := moveSubspaceParameter()
	move.Type = framework.ParameterEnum
	move.Values = choices
	move.Phrases = true
	return []framework.Parameter{move}, nil
}

// modelMoveConfig resolves the configuration that governs a move from the
// source request channel or from the actor's active room.
func (f *Feature) modelMoveConfig(ctx context.Context, q framework.TargetQuery) (id.RoomID, SpaceConfig, bool, error) {
	if entry, _, ok, err := f.findRequestConfig(q.SourceRoom); err != nil || ok {
		return entry.SpaceID, entry.Config, ok, err
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return "", SpaceConfig{}, false, err
	}
	rec, ok := recordByRoom(records, q.SourceRoom)
	if !ok || rec.Owner != string(q.Actor) {
		return "", SpaceConfig{}, false, nil
	}
	setting, _, err := f.loadSpaceConfig(ctx, id.RoomID(rec.SpaceID))
	if err != nil {
		return "", SpaceConfig{}, false, err
	}
	if !setting.Enabled {
		return "", SpaceConfig{}, false, nil
	}
	return setting.SpaceID, setting.Config, true, nil
}

// modelDestinationChoices resolves configured destinations to unique
// human-facing labels. Duplicate labels fail closed rather than offering an
// ambiguous model choice.
func (f *Feature) modelDestinationChoices(ctx context.Context, spaceID id.RoomID, cfg SpaceConfig) ([]string, error) {
	if len(cfg.Destinations) == 0 {
		return nil, errors.New("no destination Space is configured")
	}
	choices := make([]string, 0, len(cfg.Destinations))
	seen := make(map[string]bool, len(cfg.Destinations))
	for _, raw := range cfg.Destinations {
		destID, label, err := f.resolveConfiguredDestination(ctx, spaceID, cfg, raw)
		if err != nil {
			return nil, err
		}
		label = strings.TrimSpace(label)
		if label == "" {
			return nil, fmt.Errorf("destination Space %s has no name", f.spaceLabel(destID))
		}
		key := strings.ToLower(label)
		if seen[key] {
			return nil, fmt.Errorf("configured destination Spaces share the name %q; make them distinguishable before using chat", label)
		}
		seen[key] = true
		choices = append(choices, label)
	}
	return choices, nil
}

// modelSetupParameters makes the request channel explicitly required in a
// direct chat, where there is no source channel to infer. The destination is
// optional everywhere because the selected Space itself is a valid default.
func (f *Feature) modelSetupParameters(_ context.Context, q framework.TargetQuery) ([]framework.Parameter, error) {
	room := setupRoomParameter()
	room.Required = q.InDM
	return []framework.Parameter{setupSubspaceParameter(), room}, nil
}
