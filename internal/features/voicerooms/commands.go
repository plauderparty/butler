// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

func (f *Feature) commands() []framework.CommandSpec {
	memberAccess := &framework.AccessRule{Role: framework.Member}
	return []framework.CommandSpec{
		{
			Name: "enable", Summary: "Enable temporary voice rooms for this Space",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:   &framework.ModelHint{Name: "voice_enable", Description: "Enable temporary voice rooms for this Space"},
			Handler: f.cmdEnable,
		},
		{
			Name: "disable", Summary: "Disable new temporary voice rooms (existing rooms still expire)",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:   &framework.ModelHint{Name: "voice_disable", Description: "Disable new temporary voice rooms"},
			Handler: f.cmdDisable,
		},
		{
			Name: "status", Summary: "Show temporary voice-room configuration for this Space",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectReadOnly,
			Model:   &framework.ModelHint{Name: "voice_status", Description: "Show temporary voice-room settings"},
			Handler: f.cmdStatus,
		},
		{
			Name: "destination-add", Summary: "Add a sub-Space that may contain temporary voice rooms",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:      &framework.ModelHint{Name: "voice_destination_add", Description: "Add a sub-Space for temporary voice rooms"},
			Parameters: []framework.Parameter{{Name: "subspace", Summary: "Sub-Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "sub-Space name or alias"}},
			Handler:    f.cmdDestinationAdd,
		},
		{
			Name: "destination-remove", Summary: "Remove a destination sub-Space from temporary voice-room configuration",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:      &framework.ModelHint{Name: "voice_destination_remove", Description: "Remove a voice-room destination sub-Space"},
			Parameters: []framework.Parameter{{Name: "subspace", Summary: "Configured sub-Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "configured sub-Space"}},
			Handler:    f.cmdDestinationRemove,
		},
		{
			Name: "request-channel-set", Summary: "Configure a request channel for this Space; omit subspace for the global channel",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model: &framework.ModelHint{Name: "voice_channel_set", Description: "Set a Space request channel for voice rooms"},
			Parameters: []framework.Parameter{
				{Name: "room", Summary: "Request channel name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "request channel"},
				{Name: "subspace", Summary: "Optional destination sub-Space for this request channel", Type: framework.ParameterWord, Model: "optional sub-Space"},
			},
			Handler: f.cmdRequestChannelSet,
		},
		{
			Name: "request-channel-remove", Summary: "Remove a configured request channel",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:      &framework.ModelHint{Name: "voice_channel_remove", Description: "Remove a voice-room request channel"},
			Parameters: []framework.Parameter{{Name: "room", Summary: "Request channel name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "request channel"}},
			Handler:    f.cmdRequestChannelRemove,
		},
		{
			Name: "prefix-set", Summary: "Set the room-name prefix for temporary voice rooms (default voice-)",
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model:      &framework.ModelHint{Name: "voice_prefix_set", Description: "Set the temporary room name prefix"},
			Parameters: []framework.Parameter{{Name: "prefix", Summary: "Room name prefix, one token", Type: framework.ParameterWord, Required: true, Model: "name prefix"}},
			Handler:    f.cmdPrefixSet,
		},
		{
			Name: "create", Summary: "Create your temporary voice room in the request channel's default sub-Space",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange, Default: true, Access: memberAccess,
			Model: &framework.ModelHint{Name: "voice_create", Description: "Create your temporary voice room"},
			Parameters: []framework.Parameter{
				{Name: "visibility", Summary: "public (all Space members can join) or private (invite only)", Type: framework.ParameterEnum, Required: true, Values: []string{"private", "public"}},
				{Name: "users", Summary: "Optional users to invite or add automatically; must already be in this Space", Type: framework.ParameterList, Model: "optional comma-separated usernames"},
			},
			Handler: f.cmdCreate,
		},
		{
			Name: "create-in", Summary: "Create your temporary voice room in a chosen configured sub-Space",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange, Access: memberAccess,
			Model: &framework.ModelHint{Name: "voice_create_in", Description: "Create your voice room in a chosen sub-Space"},
			Parameters: []framework.Parameter{
				{Name: "visibility", Summary: "public (all Space members can join) or private (invite only)", Type: framework.ParameterEnum, Required: true, Values: []string{"private", "public"}},
				{Name: "subspace", Summary: "Configured destination sub-Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "sub-Space name or alias"},
				{Name: "users", Summary: "Optional users to invite or add automatically; must already be in this Space", Type: framework.ParameterList, Model: "optional comma-separated usernames"},
			},
			Handler: f.cmdCreateIn,
		},
		{
			Name: "invite", Summary: "Invite or add more Space members to your active temporary voice room",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange, Access: memberAccess,
			Model:      &framework.ModelHint{Name: "voice_invite", Description: "Invite Space members to your voice room"},
			Parameters: []framework.Parameter{{Name: "users", Summary: "Space members to invite or add automatically", Type: framework.ParameterList, Required: true, Model: "comma-separated usernames"}},
			Handler:    f.cmdInvite,
		},
		{
			Name: "move", Summary: "Move your active temporary voice room to another configured sub-Space",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectChange, Access: memberAccess,
			Model:      &framework.ModelHint{Name: "voice_move", Description: "Move your voice room to another sub-Space"},
			Parameters: []framework.Parameter{{Name: "subspace", Summary: "Configured destination sub-Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true, Model: "sub-Space name or alias"}},
			Handler:    f.cmdMove,
		},
		{
			Name: "close", Summary: "Delete your temporary voice room now (Space owners may close a managed room by name or alias)",
			Confirm: "delete the temporary voice room {target}",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectDestructive, Access: memberAccess,
			Model:      &framework.ModelHint{Name: "voice_close", Description: "Delete your temporary voice room"},
			Parameters: []framework.Parameter{{Name: "room", Summary: "Optional managed room name or alias; omit for your own room", Type: framework.ParameterWord, Model: "optional room name for owners"}},
			Handler:    f.cmdClose,
		},
		{
			Name: "mine", Summary: "Show your active temporary voice room",
			Targets: []framework.Kind{framework.KindRoom}, Effect: framework.EffectReadOnly, Access: memberAccess,
			Model:   &framework.ModelHint{Name: "voice_mine", Description: "Show your active temporary voice room"},
			Handler: f.cmdMine,
		},
	}
}

func (f *Feature) requireSpaceMembership(ctx context.Context, spaceID id.RoomID, actor id.UserID) error {
	if _, err := f.requireSpace(spaceID); err != nil {
		return err
	}
	return f.requireActorMember(ctx, spaceID, actor)
}

type requestContext struct {
	SpaceID id.RoomID
	Config  SpaceConfig
	Channel RequestChannelConfig
}

func (f *Feature) requestContext(ctx context.Context, c *framework.CommandContext) (requestContext, error) {
	entry, channel, ok, err := f.findRequestConfig(c.SourceRoom)
	if err != nil {
		return requestContext{}, err
	}
	if !ok {
		return requestContext{}, errors.New("voice-rooms only works in a configured request channel inside a Space")
	}
	if err := f.requireSpaceMembership(ctx, entry.SpaceID, c.Actor); err != nil {
		return requestContext{}, err
	}
	return requestContext{SpaceID: entry.SpaceID, Config: entry.Config, Channel: channel}, nil
}

func (f *Feature) cmdCreate(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	return f.handleCreate(ctx, c, "")
}

func (f *Feature) cmdCreateIn(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	return f.handleCreate(ctx, c, c.Arguments.String("subspace"))
}

func (f *Feature) handleCreate(ctx context.Context, c *framework.CommandContext, subspaceArg string) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	reqCtx, err := f.requestContext(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if reqCtx.Channel.SubspaceID != "" {
		fixed, _, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, reqCtx.Channel.SubspaceID)
		if err != nil {
			return framework.Response{}, err
		}
		if strings.TrimSpace(subspaceArg) != "" {
			chosen, _, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, subspaceArg)
			if err != nil {
				return framework.Response{}, err
			}
			if chosen != fixed {
				return framework.Response{}, fmt.Errorf("this request channel is bound to sub-Space %s; use the global request channel to choose another sub-Space", f.spaceLabel(fixed))
			}
		}
		subspaceArg = string(fixed)
	}
	destID, destName, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, subspaceArg)
	if err != nil {
		return framework.Response{}, err
	}
	visibility := strings.ToLower(c.Arguments.String("visibility"))
	if visibility != "public" && visibility != "private" {
		return framework.Response{}, errors.New("visibility must be public or private")
	}
	public := visibility == "public"
	users, err := f.parseUsers(c.Arguments.String("users"), c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	if len(users) > f.maxInvites {
		return framework.Response{}, fmt.Errorf("at most %d explicit invitations are allowed per temporary voice room", f.maxInvites)
	}
	f.mu.Lock()
	if f.creating[c.Actor] {
		f.mu.Unlock()
		return framework.Response{}, errors.New("a temporary voice room is already being created")
	}
	f.creating[c.Actor] = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.creating, c.Actor)
		f.mu.Unlock()
	}()
	if existing, ok, err := f.getRecord(ctx, c.Actor); err != nil {
		return framework.Response{}, err
	} else if ok {
		return framework.Response{}, f.alreadyOwnsError(existing)
	}
	if !f.createUserLimit.Allow(string(c.Actor)) {
		return framework.Response{}, errors.New("you are creating temporary voice rooms too quickly; please wait")
	}
	if !f.createSpaceLimit.Allow(string(reqCtx.SpaceID)) || !f.createGlobalLimit.Allow("global") {
		return framework.Response{}, errors.New("temporary voice-room creation is busy; please try again shortly")
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return framework.Response{}, err
	}
	if len(records) >= maxActiveRoomsTotal {
		return framework.Response{}, errors.New("temporary voice-room capacity is currently exhausted; please try again later")
	}
	inSpace := 0
	for _, rec := range records {
		if rec.SpaceID == string(reqCtx.SpaceID) {
			inSpace++
		}
	}
	if inSpace >= maxActiveRoomsPerSpace {
		return framework.Response{}, errors.New("this Space has reached the temporary voice-room capacity; please try again later")
	}
	if err := f.validateSpaceMemberUsers(ctx, reqCtx.SpaceID, users); err != nil {
		return framework.Response{}, err
	}
	roomName := f.buildRoomName(reqCtx.Config.Prefix, c.Actor, c.SourceRoom, reqCtx.SpaceID)
	marker := roomMarker{
		Version: markerVersion, Owner: string(c.Actor), SpaceID: string(reqCtx.SpaceID),
		DestinationID: string(destID), Visibility: visibility,
	}
	joinRule := framework.JoinRuleInvite
	var allowed []id.RoomID
	if public {
		joinRule = framework.JoinRuleRestricted
		allowed = []id.RoomID{reqCtx.SpaceID}
	}
	roomID, err := f.host.Actions().CreateRoom(ctx, framework.RoomCreateRequest{
		Name:           roomName,
		Topic:          "Temporary voice room for " + f.roomDisplayName(c.Actor, c.SourceRoom, reqCtx.SpaceID),
		RoomType:       framework.CallRoomType,
		JoinRule:       joinRule,
		AllowedRoomIDs: allowed,
		Owner:          c.Actor,
		InitialState:   []framework.RoomStateEvent{{Type: markerType, StateKey: "", Content: marker.content()}},
	})
	if err != nil {
		return framework.Response{}, fmt.Errorf("create temporary voice room: %w", err)
	}
	if err := f.host.Actions().AddSpaceChild(ctx, destID, roomID); err != nil {
		f.abortCreatedRoom(ctx, roomID, "failed to add voice room to Space")
		return framework.Response{}, fmt.Errorf("link temporary voice room into Space: %w", err)
	}
	now := f.now().UTC()
	managed := make([]string, 0, len(users))
	for _, userID := range users {
		managed = append(managed, string(userID))
	}
	rec := RoomRecord{
		RoomID:         string(roomID),
		Owner:          string(c.Actor),
		SpaceID:        string(reqCtx.SpaceID),
		DestinationID:  string(destID),
		Public:         public,
		EmptySince:     &now,
		ManagedInvites: managed,
	}
	if err := f.putRecord(ctx, rec); err != nil {
		f.abortCreatedRoom(ctx, roomID, "failed to persist voice room record")
		_ = f.host.Actions().RemoveSpaceLink(ctx, destID, roomID)
		return framework.Response{}, fmt.Errorf("save temporary voice room: %w", err)
	}
	f.mu.Lock()
	f.refreshed[roomID] = true
	f.mu.Unlock()
	queued, queueErr := f.enqueueInvites(ctx, rec, users)
	f.Wake()
	text := fmt.Sprintf("Created temporary voice room %q in %s.\nVisibility: %s\nInvitations queued: %d\nOnly one active temporary voice room is allowed per user. The room expires one minute after nobody is in the call.",
		roomName, destName, visibility, queued)
	if queueErr != nil {
		text += "\nSome invitations could not be queued: " + queueErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) alreadyOwnsError(rec RoomRecord) error {
	return fmt.Errorf("you already own active temporary voice room %s; move or close it before creating another", f.recordLabel(rec))
}

func (f *Feature) abortCreatedRoom(ctx context.Context, roomID id.RoomID, reason string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := f.host.Actions().Leave(cleanupCtx, roomID, reason); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to clean up newly created voice room")
	}
}

func (f *Feature) recordForActorCommand(ctx context.Context, c *framework.CommandContext) (RoomRecord, requestContext, error) {
	if entry, ch, ok, err := f.findRequestConfig(c.SourceRoom); err != nil {
		return RoomRecord{}, requestContext{}, err
	} else if ok {
		if err := f.requireSpaceMembership(ctx, entry.SpaceID, c.Actor); err != nil {
			return RoomRecord{}, requestContext{}, err
		}
		rec, found, err := f.getRecord(ctx, c.Actor)
		if err != nil {
			return RoomRecord{}, requestContext{}, err
		}
		if !found {
			return RoomRecord{}, requestContext{}, errors.New("you do not own an active temporary voice room")
		}
		if rec.SpaceID != string(entry.SpaceID) {
			return RoomRecord{}, requestContext{}, fmt.Errorf("your active temporary voice room %s belongs to another Space", f.recordLabel(rec))
		}
		return rec, requestContext{SpaceID: entry.SpaceID, Config: entry.Config, Channel: ch}, nil
	}
	recs, err := f.listRecords(ctx)
	if err != nil {
		return RoomRecord{}, requestContext{}, err
	}
	rec, ok := recordByRoom(recs, c.SourceRoom)
	if !ok {
		return RoomRecord{}, requestContext{}, errors.New("voice-rooms only works in a configured request channel or your own temporary voice room")
	}
	if rec.Owner != string(c.Actor) {
		return RoomRecord{}, requestContext{}, errors.New("only the temporary voice room owner can do this")
	}
	spaceID := id.RoomID(rec.SpaceID)
	if err := f.requireSpaceMembership(ctx, spaceID, c.Actor); err != nil {
		return RoomRecord{}, requestContext{}, err
	}
	setting, _, err := f.loadSpaceConfig(ctx, spaceID)
	if err != nil {
		return RoomRecord{}, requestContext{}, err
	}
	if !setting.Enabled {
		return RoomRecord{}, requestContext{}, errors.New("temporary voice rooms are disabled for this Space")
	}
	return rec, requestContext{SpaceID: spaceID, Config: setting.Config}, nil
}

func (f *Feature) cmdInvite(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	rec, reqCtx, err := f.recordForActorCommand(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if rec.Closing {
		return framework.Response{}, errors.New("your temporary voice room is being closed")
	}
	users, err := f.parseUsers(c.Arguments.String("users"), c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	newUsers := make([]id.UserID, 0, len(users))
	for _, userID := range users {
		if rec.hasManagedInvite(userID) {
			continue
		}
		newUsers = append(newUsers, userID)
	}
	if len(newUsers) == 0 {
		return framework.Response{Text: fmt.Sprintf("No new invitations queued for %s: all named users are already managed by Butler or are yourself.", f.recordLabel(rec))}, nil
	}
	if len(rec.ManagedInvites)+len(newUsers) > f.maxInvites {
		return framework.Response{}, fmt.Errorf("this temporary voice room already has %d bot-managed invitations; at most %d are allowed per room", len(rec.ManagedInvites), f.maxInvites)
	}
	if err := f.validateSpaceMemberUsers(ctx, reqCtx.SpaceID, newUsers); err != nil {
		return framework.Response{}, err
	}
	for _, userID := range newUsers {
		rec.ManagedInvites = append(rec.ManagedInvites, string(userID))
	}
	if err := f.putRecord(ctx, rec); err != nil {
		return framework.Response{}, err
	}
	queued, queueErr := f.enqueueInvites(ctx, rec, newUsers)
	f.Wake()
	text := fmt.Sprintf("Queued %d invitation(s) for %s. Bot-managed invitations for this room: %d/%d.", queued, f.recordLabel(rec), len(rec.ManagedInvites), f.maxInvites)
	if queueErr != nil {
		text += "\nSome invitations could not be queued: " + queueErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) cmdMove(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	rec, reqCtx, err := f.recordForActorCommand(ctx, c)
	if err != nil {
		return framework.Response{}, err
	}
	if rec.Closing {
		return framework.Response{}, errors.New("your temporary voice room is being closed")
	}
	if !f.moveLimit.Allow(string(c.Actor)) {
		return framework.Response{}, errors.New("you are moving voice rooms too quickly; please wait")
	}
	destID, destName, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, c.Arguments.String("subspace"))
	if err != nil {
		return framework.Response{}, err
	}
	if string(destID) == rec.DestinationID {
		return framework.Response{Text: fmt.Sprintf("Temporary voice room %s is already in %s.", f.recordLabel(rec), destName)}, nil
	}
	roomID := id.RoomID(rec.RoomID)
	oldDest := id.RoomID(rec.DestinationID)
	if err := f.host.Actions().AddSpaceChild(ctx, destID, roomID); err != nil {
		return framework.Response{}, fmt.Errorf("move room into %s: %w", destName, err)
	}
	if err := f.host.Actions().RemoveSpaceLink(ctx, oldDest, roomID); err != nil {
		_ = f.host.Actions().RemoveSpaceLink(ctx, destID, roomID)
		return framework.Response{}, fmt.Errorf("remove room from %s: %w", f.spaceLabel(oldDest), err)
	}
	previousDest := rec.DestinationID
	rec.DestinationID = string(destID)
	if err := f.putRecord(ctx, rec); err != nil {
		_ = f.host.Actions().AddSpaceChild(ctx, oldDest, roomID)
		_ = f.host.Actions().RemoveSpaceLink(ctx, destID, roomID)
		rec.DestinationID = previousDest
		return framework.Response{}, err
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Moved temporary voice room %s to %s.", f.recordLabel(rec), destName)}, nil
}

func (f *Feature) cmdClose(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	var rec RoomRecord
	roomArg := strings.TrimSpace(c.Arguments.String("room"))
	if roomArg != "" {
		found, err := f.findRecordByRoomRef(ctx, roomArg)
		if err != nil {
			return framework.Response{}, err
		}
		rec = found
	} else {
		recs, err := f.listRecords(ctx)
		if err != nil {
			return framework.Response{}, err
		}
		if found, ok := recordByRoom(recs, c.SourceRoom); ok {
			rec = found
		} else if found, ok, err := f.getRecord(ctx, c.Actor); err != nil {
			return framework.Response{}, err
		} else if ok {
			rec = found
		} else {
			return framework.Response{}, errors.New("you do not own an active temporary voice room")
		}
	}
	isOwner := rec.Owner == string(c.Actor)
	isSpaceOwner := f.host.Authorize(c.Actor, framework.KindSpace, id.RoomID(rec.SpaceID), framework.Owner)
	if !isOwner && !isSpaceOwner {
		return framework.Response{}, errors.New("only the room owner or a Space owner can close this temporary voice room")
	}
	if !isOwner && roomArg == "" {
		return framework.Response{}, errors.New("Space owners must specify the managed room name or alias to close somebody else's room")
	}
	if err := f.requireCloseContext(ctx, c.SourceRoom, rec); err != nil {
		return framework.Response{}, err
	}
	if rec.Closing {
		return framework.Response{Text: fmt.Sprintf("Temporary voice room %s is already closing; Butler will finish cleanup shortly.", f.recordLabel(rec))}, nil
	}
	if err := f.requestClose(ctx, rec, "closed by "+string(c.Actor)); err != nil {
		return framework.Response{}, err
	}
	text := fmt.Sprintf("Temporary voice room %s was deleted.", f.recordLabel(rec))
	if current, ok, err := f.getRecord(ctx, id.UserID(rec.Owner)); err == nil && ok && current.Closing {
		text = fmt.Sprintf("Closing temporary voice room %s; Butler will finish removing access and the Space link shortly.", f.recordLabel(rec))
	}
	f.Wake()
	return framework.Response{Text: text}, nil
}

func (f *Feature) requireCloseContext(ctx context.Context, source id.RoomID, rec RoomRecord) error {
	if source == id.RoomID(rec.RoomID) {
		return nil
	}
	setting, _, err := f.loadSpaceConfig(ctx, id.RoomID(rec.SpaceID))
	if err != nil {
		return err
	}
	if _, mapped := setting.Config.channelForRoom(string(source)); mapped {
		return nil
	}
	return errors.New("closing a temporary voice room is only allowed from its request channel or the room itself")
}

func (f *Feature) findRecordByRoomRef(ctx context.Context, raw string) (RoomRecord, error) {
	recs, err := f.listRecords(ctx)
	if err != nil {
		return RoomRecord{}, err
	}
	roomID, ok, err := f.parseRoomRef(ctx, raw)
	if err != nil {
		return RoomRecord{}, err
	}
	if ok {
		if rec, found := recordByRoom(recs, roomID); found {
			return rec, nil
		}
		return RoomRecord{}, fmt.Errorf("%s is not an active managed temporary voice room", f.roomLabel(roomID))
	}
	var matches []RoomRecord
	for _, rec := range recs {
		info, exists := f.host.Rooms().Info(id.RoomID(rec.RoomID))
		if exists && roomMatchesRef(info, raw) {
			matches = append(matches, rec)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return RoomRecord{}, fmt.Errorf("ambiguous room name %q; please use its alias", strings.TrimSpace(raw))
	}
	return RoomRecord{}, fmt.Errorf("no managed temporary voice room named %q", strings.TrimSpace(raw))
}

func (f *Feature) cmdMine(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	rec, ok, err := f.getRecord(ctx, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	if !ok {
		return framework.Response{Text: "You do not own an active temporary voice room."}, nil
	}
	state := "active"
	if rec.Closing {
		state = "closing"
	}
	return framework.Response{Text: fmt.Sprintf("Your temporary voice room: %s\nSub-Space: %s\nVisibility: %s\nState: %s\nBot-managed invitations: %d",
		f.recordLabel(rec), f.spaceLabel(id.RoomID(rec.DestinationID)), rec.visibility(), state, len(rec.ManagedInvites))}, nil
}
