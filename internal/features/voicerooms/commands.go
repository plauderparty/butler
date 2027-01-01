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
			Group: []string{"space", "voice"}, Order: 10,
			Name: "setup", Summary: "Set up voice rooms in this Space, optionally naming a destination Space and request channel, then enable",
			DirectOnly: true, Applicable: f.spaceInLifecycle(spaceUnconfigured),
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight: f.preflightSetup, ModelParameters: f.modelSetupParameters,
			Model: &framework.ModelHint{
				Name: "voice_setup", Description: "Set up temporary voice rooms for a Space: choose a destination Space and the text channel that accepts room requests. Not for creating a member's own room.",
				Examples: []string{"set up temporary voice rooms in this Space", "configure voice rooms"},
			},
			Parameters: []framework.Parameter{setupSubspaceParameter(), setupRoomParameter()},
			Handler:    f.cmdSetup,
		},
		{
			Group: []string{"space", "voice"}, Order: 20,
			Name: "enable", Summary: "Enable voice rooms in this Space",
			DirectOnly: true, Applicable: f.spaceInLifecycle(spaceDisabled), ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight: f.preflightEnable,
			Model: &framework.ModelHint{
				Name: "voice_enable", Description: "Enable already configured temporary voice rooms in a Space.",
				Examples: []string{"enable voice rooms"},
			},
			Handler: f.cmdEnable,
		},
		{
			Group: []string{"space", "voice"}, Order: 30,
			Name: "disable", Summary: "Disable new temporary voice rooms (existing rooms still expire)",
			DirectOnly: true, Applicable: f.spaceInLifecycle(spaceEnabled), ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Model: &framework.ModelHint{
				Name: "voice_disable", Description: "Disable new temporary voice rooms in a Space; existing rooms still expire normally.",
				Examples: []string{"disable voice rooms"},
			},
			Handler: f.cmdDisable,
		},
		{
			Group: []string{"space", "voice"}, Order: 40,
			Name: "destination-add", Summary: "Add a Space that may contain temporary voice rooms",
			DirectOnly: true, HiddenFromChat: true, ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight:  f.preflightDestinationAdd,
			Parameters: []framework.Parameter{{Name: "subspace", Summary: "Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdDestinationAdd,
		},
		{
			Group: []string{"space", "voice"}, Order: 50,
			Name: "destination-remove", Summary: "Remove a destination Space from temporary voice-room configuration",
			DirectOnly: true, HiddenFromChat: true, ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight:  f.preflightDestinationRemove,
			Parameters: []framework.Parameter{{Name: "subspace", Summary: "Configured Space name, #alias:server or room ID", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdDestinationRemove,
		},
		{
			Group: []string{"space", "voice"}, Order: 60,
			Name: "request-channel-set", Summary: "Configure a request channel for this Space; omit subspace for the global channel",
			DirectOnly: true, HiddenFromChat: true, ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight: f.preflightRequestChannelSet,
			Parameters: []framework.Parameter{
				{Name: "room", Summary: "Request channel name, #alias:server or room ID", Type: framework.ParameterWord, Required: true},
				{Name: "subspace", Summary: "Optional destination Space for this request channel", Type: framework.ParameterWord},
			},
			Handler: f.cmdRequestChannelSet,
		},
		{
			Group: []string{"space", "voice"}, Order: 70,
			Name: "request-channel-remove", Summary: "Remove a configured request channel",
			DirectOnly: true, HiddenFromChat: true, ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight:  f.preflightRequestChannelRemove,
			Parameters: []framework.Parameter{{Name: "room", Summary: "Request channel name, #alias:server or room ID", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdRequestChannelRemove,
		},
		{
			Group: []string{"space", "voice"}, Order: 80,
			Name: "prefix-set", Summary: "Set the room-name prefix for temporary voice rooms (default voice-)",
			DirectOnly: true, HiddenFromChat: true, ResolveTargets: f.resolveConfiguredTargets,
			Targets: []framework.Kind{framework.KindSpace}, Effect: framework.EffectChange,
			Preflight:  f.preflightPrefixSet,
			Parameters: []framework.Parameter{{Name: "prefix", Summary: "Room name prefix, one token", Type: framework.ParameterWord, Required: true}},
			Handler:    f.cmdPrefixSet,
		},
		{
			Group: []string{"voice", "room"}, Order: 10,
			Name: "create", Summary: "Create your temporary voice room (public by default; private when inviting specific users)",
			ContextOnly: true, ContextAvailable: f.contextAvailable, Applicable: f.createApplicable,
			Effect: framework.EffectChange, Default: true, Access: memberAccess,
			SkipConfirmation: true, Preflight: f.preflightCreate, ModelParameters: f.modelCreateParameters,
			Model: &framework.ModelHint{
				Name: "voice_create", Description: "Create a temporary room (voice room) only when the user has no active one. If invitees are named without visibility, use private. If the user gave neither visibility nor invitees, use " + framework.ModelToolAskUser + " to ask public or private with this action pending.",
				Examples: []string{"create a temporary room", "make a private voice room for alice"},
				Priority: framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{visibilityParameter(), createDestinationParameter(), usersParameter()},
			Handler:    f.cmdCreate,
		},
		{
			Group: []string{"voice", "room"}, Order: 20,
			Name: "invite", Summary: "Invite or add more Space members to your active temporary voice room",
			Confirm:     "invite {users} to {target}",
			ContextOnly: true, ContextAvailable: f.contextAvailable, Applicable: f.inviteApplicable,
			Effect: framework.EffectChange, Access: memberAccess,
			Model: &framework.ModelHint{
				Name: "voice_invite", Description: "Invite or add Space members to the user's existing temporary voice room. Also use when the user asks to create a room and invite people but already has an active temporary voice room: invite them to that existing room instead.",
				Examples: []string{"invite alice to my voice room", "create a room and invite alice"},
				Priority: framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{{Name: "users", Summary: "Space members to invite or add automatically", ModelSummary: "Space members to invite or add automatically, as a comma-separated list of usernames or user IDs.", Type: framework.ParameterList, Required: true}},
			Handler:    f.cmdInvite,
		},
		{
			Group: []string{"voice", "room"}, Order: 30,
			Name: "move", Summary: "Move your active temporary voice room to another configured destination Space",
			Confirm:     "move {target} to {subspace}",
			ContextOnly: true, ContextAvailable: f.contextAvailable, Applicable: f.moveApplicable,
			Effect: framework.EffectChange, Access: memberAccess,
			ModelParameters: f.modelMoveParameters,
			Model: &framework.ModelHint{
				Name: "voice_move", Description: "Move the user's existing temporary voice room to another configured destination Space.",
				Examples: []string{"move my voice room to Music"},
				Priority: framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{moveSubspaceParameter()},
			Handler:    f.cmdMove,
		},
		{
			Group: []string{"voice", "room"}, Order: 40,
			Name: "close", Summary: "Delete your temporary voice room now (Space owners may name a managed room)",
			Confirm:     "delete temporary voice room {target}",
			ContextOnly: true, ContextAvailable: f.closeAvailable, Applicable: f.closeApplicable,
			Effect: framework.EffectDestructive, Access: memberAccess,
			Preflight: f.preflightClose,
			Model: &framework.ModelHint{
				Name: "voice_close", Description: "Delete the user's existing temporary voice room; Space owners may name a managed room. Only use when explicitly asked to close or delete a room.",
				Examples: []string{"close my voice room", "delete my temporary room"},
				Priority: framework.ModelPriorityCommon,
			},
			Parameters: []framework.Parameter{{Name: "room", Summary: "Optional managed room name or alias; omit for your own room", ModelSummary: "Optional managed room name or alias for a Space owner; omit to close the user's own room.", Type: framework.ParameterWord}},
			Handler:    f.cmdClose,
		},
		{
			Group: []string{"voice", "room"}, Order: 50,
			Name: "mine", Summary: "Show your voice room",
			HiddenFromChat: true,
			ContextOnly:    true, ContextAvailable: f.contextAvailable, Effect: framework.EffectReadOnly, Access: memberAccess,
			Handler: f.cmdMine,
		},
	}
}

func (f *Feature) closeAvailable(ctx context.Context, q framework.TargetQuery) bool {
	if q.InDM || q.SourceRoom == "" {
		return false
	}
	// Closing remains available in disabled Spaces so existing rooms can be
	// removed. An own active room also remains closeable from inside it.
	if _, _, ok, err := f.findMappedRequestConfig(q.SourceRoom, false); err == nil && ok {
		return true
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return false
	}
	rec, ok := recordByRoom(records, q.SourceRoom)
	return ok && rec.Owner == string(q.Actor)
}

func (f *Feature) contextAvailable(ctx context.Context, q framework.TargetQuery) bool {
	if q.InDM || q.SourceRoom == "" {
		return false
	}
	if _, _, ok, err := f.findRequestConfig(q.SourceRoom); err == nil && ok {
		return true
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return false
	}
	rec, ok := recordByRoom(records, q.SourceRoom)
	return ok && rec.Owner == string(q.Actor)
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

func createArgs(c *framework.CommandContext) (subspaceArg, usersRaw, visibility string) {
	destination := strings.TrimSpace(c.Arguments.String("destination"))
	users := strings.TrimSpace(c.Arguments.String("users"))
	visibility = strings.ToLower(strings.TrimSpace(c.Arguments.String("visibility")))
	if visibility != "" && visibility != framework.TemporaryRoomVisibilityPublic && visibility != framework.TemporaryRoomVisibilityPrivate {
		// CLI shorthand omitted visibility and the first positional token was
		// parsed into the visibility slot. Recover it as a destination or user.
		if destination == "" {
			destination = visibility
		} else {
			users = strings.TrimSpace(visibility + " " + users)
		}
		visibility = ""
	}
	// A single user mentioned without an explicit destination is parsed into
	// the optional word slot. Concatenate additional trailing users as well.
	if strings.HasPrefix(destination, "@") {
		if users == "" {
			users = destination
		} else {
			users = destination + " " + users
		}
		destination = ""
	}
	return destination, users, visibility
}

func (f *Feature) cmdCreate(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	destination, users, visibility := createArgs(c)
	return f.handleCreate(ctx, c, destination, users, visibility)
}

type createPlan struct {
	request         requestContext
	destination     id.RoomID
	destinationName string
	visibility      string
	public          bool
	users           []id.UserID
}

// planCreate performs the read-only checks shared by preflight and the create
// handler. It never reserves per-user creation state or consumes rate limits.
func (f *Feature) planCreate(ctx context.Context, c *framework.CommandContext, subspaceArg, usersRaw, visibilityArg string) (createPlan, error) {
	reqCtx, err := f.requestContext(ctx, c)
	if err != nil {
		return createPlan{}, err
	}
	if subspaceArg != "" && usersRaw == "" &&
		!strings.HasPrefix(subspaceArg, "#") && !strings.HasPrefix(subspaceArg, "!") &&
		!strings.HasPrefix(subspaceArg, "@") {
		// Allow an unconfigured word to fall through as a username. A valid
		// destination is still resolved below and reported when ambiguous.
		if _, _, resolveErr := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, subspaceArg); errors.Is(resolveErr, errUnknownDestination) {
			usersRaw, subspaceArg = subspaceArg, ""
		}
	}
	if reqCtx.Channel.SubspaceID != "" {
		fixed, _, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, reqCtx.Channel.SubspaceID)
		if err != nil {
			return createPlan{}, err
		}
		if strings.TrimSpace(subspaceArg) != "" {
			chosen, _, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, subspaceArg)
			if err != nil {
				return createPlan{}, err
			}
			if chosen != fixed {
				return createPlan{}, fmt.Errorf("this request channel is bound to Space %s; use the global request channel to choose another destination Space", f.spaceLabel(fixed))
			}
		}
		subspaceArg = string(fixed)
	}
	destID, destName, err := f.resolveConfiguredDestination(ctx, reqCtx.SpaceID, reqCtx.Config, subspaceArg)
	if err != nil {
		return createPlan{}, err
	}
	visibility := strings.ToLower(strings.TrimSpace(visibilityArg))
	if visibility != "" && visibility != framework.TemporaryRoomVisibilityPublic && visibility != framework.TemporaryRoomVisibilityPrivate {
		return createPlan{}, errors.New("visibility must be public or private")
	}
	users, err := f.parseUsers(usersRaw, c.Actor)
	if err != nil {
		return createPlan{}, err
	}
	if visibility == "" {
		// Naming invitees implies a private room; otherwise public is the
		// default, including when the assistant asks and the user does not
		// choose a visibility explicitly.
		if len(users) > 0 {
			visibility = framework.TemporaryRoomVisibilityPrivate
		} else {
			visibility = framework.TemporaryRoomVisibilityPublic
		}
	}
	if len(users) > f.maxInvites {
		return createPlan{}, fmt.Errorf("at most %d explicit invitations are allowed per temporary voice room", f.maxInvites)
	}
	f.mu.Lock()
	creating := f.creating[c.Actor]
	f.mu.Unlock()
	if creating {
		return createPlan{}, errors.New("a temporary voice room is already being created")
	}
	if existing, ok, err := f.getRecord(ctx, c.Actor); err != nil {
		return createPlan{}, err
	} else if ok {
		return createPlan{}, f.alreadyOwnsError(existing)
	}
	records, err := f.listRecords(ctx)
	if err != nil {
		return createPlan{}, err
	}
	if len(records) >= maxActiveRoomsTotal {
		return createPlan{}, errors.New("temporary voice-room capacity is currently exhausted; please try again later")
	}
	inSpace := 0
	for _, rec := range records {
		if rec.SpaceID == string(reqCtx.SpaceID) {
			inSpace++
		}
	}
	if inSpace >= maxActiveRoomsPerSpace {
		return createPlan{}, errors.New("this Space has reached the temporary voice-room capacity; please try again later")
	}
	if err := f.validateSpaceMemberUsers(ctx, reqCtx.SpaceID, users); err != nil {
		return createPlan{}, err
	}
	return createPlan{
		request: reqCtx, destination: destID, destinationName: destName,
		visibility: visibility, public: visibility == framework.TemporaryRoomVisibilityPublic, users: users,
	}, nil
}

func (f *Feature) preflightCreate(ctx context.Context, c *framework.CommandContext) error {
	subspaceArg, usersRaw, visibility := createArgs(c)
	_, err := f.planCreate(ctx, c, subspaceArg, usersRaw, visibility)
	return err
}

func (f *Feature) handleCreate(ctx context.Context, c *framework.CommandContext, subspaceArg, usersRaw, visibilityArg string) (framework.Response, error) {
	if !f.allowReply(c.Actor) {
		return framework.Response{}, nil
	}
	plan, err := f.planCreate(ctx, c, subspaceArg, usersRaw, visibilityArg)
	if err != nil {
		return framework.Response{}, err
	}
	reqCtx := plan.request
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
	if !f.createUserLimit.Allow(string(c.Actor)) {
		return framework.Response{}, errors.New("you are creating temporary voice rooms too quickly; please wait")
	}
	if !f.createSpaceLimit.Allow(string(reqCtx.SpaceID)) || !f.createGlobalLimit.Allow("global") {
		return framework.Response{}, errors.New("temporary voice-room creation is busy; please try again shortly")
	}
	roomName := f.buildRoomName(reqCtx.Config.Prefix, c.Actor, c.SourceRoom, reqCtx.SpaceID)
	marker := framework.TemporaryRoomMarker{
		Version: framework.TemporaryRoomMarkerVersion, Owner: string(c.Actor), SpaceID: string(reqCtx.SpaceID),
		DestinationID: string(plan.destination), Visibility: plan.visibility,
	}
	joinRule := framework.JoinRuleInvite
	var allowed []id.RoomID
	if plan.public {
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
		InitialState: append([]framework.RoomStateEvent{
			{Type: framework.TemporaryRoomMarkerType, StateKey: "", Content: marker.Content()},
		}, framework.RTCOpenCallSlotStateEvents()...),
	})
	if err != nil {
		return framework.Response{}, fmt.Errorf("create temporary voice room: %w", err)
	}
	access, err := f.grantCreatorAccess(ctx, roomID, c.Actor)
	if err != nil {
		f.abortCreatedRoom(ctx, roomID, c.Actor, reqCtx.SpaceID, "", plan.public, "failed to grant voice room owner access")
		return framework.Response{}, fmt.Errorf("grant temporary voice room access: %w", err)
	}
	if err := f.host.Actions().AddSpaceChild(ctx, plan.destination, roomID); err != nil {
		f.abortCreatedRoom(ctx, roomID, c.Actor, reqCtx.SpaceID, plan.destination, plan.public, "failed to add voice room to Space")
		return framework.Response{}, fmt.Errorf("link temporary voice room into Space: %w", err)
	}
	now := f.now().UTC()
	rec := RoomRecord{
		RoomID:        string(roomID),
		Owner:         string(c.Actor),
		SpaceID:       string(reqCtx.SpaceID),
		DestinationID: string(plan.destination),
		Public:        plan.public,
		EmptySince:    &now,
	}
	if err := f.putRecord(ctx, rec); err != nil {
		f.abortCreatedRoom(ctx, roomID, c.Actor, reqCtx.SpaceID, plan.destination, plan.public, "failed to track voice room")
		return framework.Response{}, fmt.Errorf("save temporary voice room: %w", err)
	}
	f.mu.Lock()
	f.refreshed[roomID] = true
	f.mu.Unlock()
	_, created, queueErr := f.enqueueInvites(ctx, rec, plan.users)
	if len(created) > 0 {
		rec.ManagedInvites = make([]string, 0, len(created))
		for _, userID := range created {
			rec.ManagedInvites = append(rec.ManagedInvites, string(userID))
		}
		_ = f.putRecord(ctx, rec)
	}
	f.Wake()
	f.log.Info().Str("room_id", string(roomID)).Str("owner", string(c.Actor)).Str("access", string(access)).Msg("temporary voice room created")
	text := fmt.Sprintf("Created the %s temporary voice room %q in %s.", plan.visibility, roomName, plan.destinationName)
	if !access.joined() {
		text += " An invitation has been sent to you."
	}
	if len(created) > 0 {
		text += " " + f.queuedInvitationText(created, rec, len(rec.ManagedInvites))
	}
	text += " The room expires one minute after nobody is in the call."
	if queueErr != nil {
		text += "\nSome invitations could not be queued: " + queueErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) alreadyOwnsError(rec RoomRecord) error {
	return fmt.Errorf("you already own active temporary voice room %s; move or close it before creating another", f.recordLabel(rec))
}

// abortCreatedRoom removes every trace of a room whose creation could not be
// completed. The requester may already have been joined or invited, so the
// same eviction path as normal expiry is used. If cleanup is deferred or
// fails, Butler stays so startup orphan recovery can retry instead of
// abandoning an accessible, unmanaged room.
func (f *Feature) abortCreatedRoom(ctx context.Context, roomID id.RoomID, owner id.UserID, spaceID id.RoomID, destination id.RoomID, public bool, reason string) {
	cleanupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_ = f.unlinkSpace(cleanupCtx, roomID, string(destination))
	if err := f.host.Actions().SetRoomJoinRule(cleanupCtx, roomID, framework.JoinRuleInvite); err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to restrict aborted voice room")
	}
	done, err := f.evictAndLeaveRoom(cleanupCtx, roomID, reason)
	if err == nil && done {
		return
	}
	now := f.now().UTC()
	_ = f.putRecord(cleanupCtx, RoomRecord{
		RoomID: string(roomID), Owner: string(owner), SpaceID: string(spaceID),
		DestinationID: string(destination), Public: public, Closing: true,
		CloseReason: "aborted voice room cleanup", EmptySince: &now,
	})
	if err != nil {
		f.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to clean up aborted voice room; queued for retry")
	} else {
		f.log.Warn().Str("room_id", string(roomID)).Msg("deferred aborted voice room cleanup; queued for retry")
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
	newUsers := pendingManagedInvites(&rec, users)
	if len(newUsers) == 0 {
		return framework.Response{Text: fmt.Sprintf("No new invitations queued for %s: all named users are already managed by Butler or are yourself.", f.recordLabel(rec))}, nil
	}
	if err := f.checkInviteCapacity(len(rec.ManagedInvites), len(newUsers)); err != nil {
		return framework.Response{}, err
	}
	if err := f.validateSpaceMemberUsers(ctx, reqCtx.SpaceID, newUsers); err != nil {
		return framework.Response{}, err
	}
	var added []id.UserID
	updated, err := f.updateRecord(ctx, c.Actor, func(current *RoomRecord) (bool, error) {
		if current.RoomID != rec.RoomID {
			return false, errors.New("your temporary voice room changed; please try again")
		}
		if current.Closing {
			return false, errors.New("your temporary voice room is being closed")
		}
		pending := pendingManagedInvites(current, newUsers)
		if len(pending) == 0 {
			return false, nil
		}
		if err := f.checkInviteCapacity(len(current.ManagedInvites), len(pending)); err != nil {
			return false, err
		}
		for _, userID := range pending {
			current.ManagedInvites = append(current.ManagedInvites, string(userID))
		}
		added = pending
		return true, nil
	})
	if err != nil {
		return framework.Response{}, err
	}
	if len(added) == 0 {
		return framework.Response{Text: fmt.Sprintf("No new invitations queued for %s: all named users are already managed by Butler or are yourself.", f.recordLabel(updated))}, nil
	}
	_, created, queueErr := f.enqueueInvites(ctx, updated, added)
	managedCount := len(updated.ManagedInvites)
	if len(created) != len(added) {
		createdSet := make(map[string]bool, len(created))
		for _, userID := range created {
			createdSet[string(userID)] = true
		}
		trimmed, trimErr := f.updateRecord(ctx, c.Actor, func(current *RoomRecord) (bool, error) {
			if current.RoomID != updated.RoomID {
				return false, nil
			}
			kept := current.ManagedInvites[:0]
			for _, value := range current.ManagedInvites {
				if !containsUser(added, id.UserID(value)) || createdSet[value] {
					kept = append(kept, value)
				}
			}
			current.ManagedInvites = kept
			return true, nil
		})
		if trimErr == nil {
			managedCount = len(trimmed.ManagedInvites)
		}
	}
	f.Wake()
	text := f.queuedInvitationText(created, updated, managedCount)
	if queueErr != nil {
		text += "\nSome invitations could not be queued: " + queueErr.Error()
	}
	return framework.Response{Text: text}, nil
}

func (f *Feature) roomSummary(rec RoomRecord) string {
	state := "active"
	if rec.Closing {
		state = "closing"
	}
	return fmt.Sprintf("%s (%s, %s, in %s, invites %d/%d)",
		f.recordLabel(rec), rec.visibility(), state, f.spaceLabel(id.RoomID(rec.DestinationID)), len(rec.ManagedInvites), f.maxInvites)
}

func (f *Feature) queuedInvitationText(users []id.UserID, rec RoomRecord, managedCount int) string {
	label := f.recordLabel(rec)
	if len(users) == 0 {
		return fmt.Sprintf("No invitations queued for %s (%d/%d).", label, managedCount, f.maxInvites)
	}
	names := make([]string, 0, len(users))
	for _, userID := range users {
		names = append(names, userLocalpart(userID))
	}
	noun := "invitation"
	if len(users) != 1 {
		noun = "invitations"
	}
	return fmt.Sprintf("Queued %s for %s to %s (%d/%d).", noun, strings.Join(names, ", "), label, managedCount, f.maxInvites)
}

func containsUser(users []id.UserID, want id.UserID) bool {
	for _, userID := range users {
		if userID == want {
			return true
		}
	}
	return false
}

func pendingManagedInvites(rec *RoomRecord, users []id.UserID) []id.UserID {
	pending := make([]id.UserID, 0, len(users))
	for _, userID := range users {
		if !rec.hasManagedInvite(userID) {
			pending = append(pending, userID)
		}
	}
	return pending
}

func (f *Feature) checkInviteCapacity(existing, added int) error {
	if existing+added > f.maxInvites {
		return fmt.Errorf("this temporary voice room already has %d bot-managed invitations; at most %d are allowed per room", existing, f.maxInvites)
	}
	return nil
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
	marker := framework.TemporaryRoomMarker{
		Version: framework.TemporaryRoomMarkerVersion, Owner: rec.Owner, SpaceID: rec.SpaceID,
		DestinationID: string(destID), Visibility: rec.visibility(),
	}
	if err := f.host.Actions().SetRoomState(ctx, roomID, framework.TemporaryRoomMarkerType, "", marker.Content()); err != nil {
		_ = f.host.Actions().AddSpaceChild(ctx, oldDest, roomID)
		_ = f.host.Actions().RemoveSpaceLink(ctx, destID, roomID)
		return framework.Response{}, fmt.Errorf("update voice room marker: %w", err)
	}
	moved, err := f.updateRecord(ctx, c.Actor, func(current *RoomRecord) (bool, error) {
		if current.RoomID != rec.RoomID || current.DestinationID != rec.DestinationID {
			return false, errors.New("your temporary voice room changed while moving; please try again")
		}
		if current.Closing {
			return false, errors.New("your temporary voice room is being closed")
		}
		current.DestinationID = string(destID)
		return true, nil
	})
	if err != nil {
		oldMarker := framework.TemporaryRoomMarker{
			Version: framework.TemporaryRoomMarkerVersion, Owner: rec.Owner, SpaceID: rec.SpaceID,
			DestinationID: rec.DestinationID, Visibility: rec.visibility(),
		}
		_ = f.host.Actions().SetRoomState(ctx, roomID, framework.TemporaryRoomMarkerType, "", oldMarker.Content())
		_ = f.host.Actions().AddSpaceChild(ctx, oldDest, roomID)
		_ = f.host.Actions().RemoveSpaceLink(ctx, destID, roomID)
		return framework.Response{}, err
	}
	f.Wake()
	return framework.Response{Text: fmt.Sprintf("Moved temporary voice room %s to %s.", f.recordLabel(moved), destName)}, nil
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
	return framework.Response{Text: f.roomSummary(rec) + "."}, nil
}
