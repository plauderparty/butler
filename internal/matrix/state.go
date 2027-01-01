// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// applyStateGuarded folds one state event into the disposable in-memory room
// projection. Matrix remains the source of truth; a restart rebuilds this map
// from current homeserver state.
func (b *Bot) applyStateGuarded(evt *event.Event) {
	if evt.StateKey == nil {
		return
	}
	stateKey := *evt.StateKey
	var tombstoneTarget id.RoomID
	b.mutateRoom(evt.RoomID, func(info *RoomInfo) {
		tombstoneTarget = b.foldStateEvent(info, evt, stateKey)
	})
	b.bumpRoomGeneration(evt.RoomID)
	if tombstoneTarget != "" {
		b.migrateRoomReferences(evt.RoomID, tombstoneTarget)
	}
}

func (b *Bot) bumpRoomGeneration(roomID id.RoomID) {
	if roomID == "" {
		return
	}
	b.roomsMu.Lock()
	if b.roomGen == nil {
		b.roomGen = make(map[id.RoomID]uint64)
	}
	b.roomGen[roomID]++
	b.roomsMu.Unlock()
}

func (b *Bot) roomGeneration(roomID id.RoomID) uint64 {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	return b.roomGen[roomID]
}

// foldStateEvent applies one state event to an already locked room snapshot.
// It is shared by live events and authoritative metadata snapshots.
func (b *Bot) foldStateEvent(info *RoomInfo, evt *event.Event, stateKey string) id.RoomID {
	var tombstoneTarget id.RoomID
	if isRTCSlotStateEventType(evt.Type.Type) {
		_ = applyRTCSlotStateEvent(info, evt, stateKey)
		return ""
	}
	if isLegacyCallMemberStateEventType(evt.Type.Type) {
		_ = applyLegacyCallMemberStateEvent(info, evt, stateKey, time.Now())
		return ""
	}
	switch evt.Type {
	case event.StateCreate:
		content := evt.Content.AsCreate()
		switch string(content.Type) {
		case string(event.RoomTypeSpace):
			info.Type = pb.RoomTypeSpace
		case "org.matrix.msc3417.call": // MSC3417 call room type (unstable)
			info.Type = pb.RoomTypeCall
		default:
			if info.Type == "" {
				info.Type = pb.RoomTypeRoom
			}
		}
		info.Creator = evt.Sender
		info.AdditionalCreators = append([]id.UserID(nil), content.AdditionalCreators...)
		if IsHydrationBlocked(*info) {
			info.BlockedReason = ""
		}
	case event.StateRoomName:
		info.Name = evt.Content.AsRoomName().Name
	case event.StateTopic:
		info.Topic = evt.Content.AsTopic().Topic
	case event.StateRoomAvatar:
		info.AvatarURL = evt.Content.AsRoomAvatar().URL
	case event.StateCanonicalAlias:
		content := evt.Content.AsCanonicalAlias()
		info.Aliases = advertisedAliases(content.Alias, content.AltAliases)
	case event.StateEncryption:
		content := evt.Content.AsEncryption()
		info.Encrypted = true
		if content.Algorithm != id.AlgorithmMegolmV1 {
			info.BlockedReason = fmt.Sprintf("%s %q", unsupportedEncryptionPrefix, content.Algorithm)
		} else if strings.HasPrefix(info.BlockedReason, unsupportedEncryptionPrefix) {
			info.BlockedReason = ""
		}
	case event.StateJoinRules:
		info.JoinRules = joinRulesFromContent(evt.Content.AsJoinRules())
	case event.StatePowerLevels:
		info.PowerLevels = evt.Content.AsPowerLevels()
	case event.StateTombstone:
		info.UpgradedTo = evt.Content.AsTombstone().ReplacementRoom
		tombstoneTarget = info.UpgradedTo
	case event.StateSpaceChild:
		if info.SpaceChildren == nil {
			info.SpaceChildren = make(map[id.RoomID]SpaceChild)
		}
		childID := id.RoomID(stateKey)
		content := evt.Content.AsSpaceChild()
		if childID == "" || (len(content.Via) == 0 && content.Order == "") {
			delete(info.SpaceChildren, childID)
		} else {
			info.SpaceChildren[childID] = SpaceChild{
				Via:       append([]string(nil), content.Via...),
				Order:     content.Order,
				Suggested: content.Suggested,
			}
		}
	case event.StateSpaceParent:
		if info.SpaceParents == nil {
			info.SpaceParents = make(map[id.RoomID]SpaceParent)
		}
		parentID := id.RoomID(stateKey)
		content := evt.Content.AsSpaceParent()
		if parentID == "" || (len(content.Via) == 0 && !content.Canonical) {
			delete(info.SpaceParents, parentID)
		} else {
			info.SpaceParents[parentID] = SpaceParent{
				Via:       append([]string(nil), content.Via...),
				Canonical: content.Canonical,
			}
		}
	case event.StateMember:
		content := evt.Content.AsMember()
		userID := id.UserID(stateKey)
		b.setMemberLocked(info, evt.RoomID, userID, MemberState{
			Membership:  content.Membership,
			DisplayName: content.Displayname,
		})
		if userID == b.UserID() {
			info.Membership = content.Membership
			switch content.Membership {
			case event.MembershipJoin:
				if info.JoinSource == "" {
					info.JoinSource = "other"
				}
				if info.BlockedReason == BlockedReasonBanned || info.BlockedReason == BlockedReasonNotJoinedStartup {
					info.BlockedReason = ""
				}
				if content.IsDirect {
					info.IsDirect = true
					info.Type = pb.RoomTypeDM
				}
			case event.MembershipInvite:
				if content.IsDirect && (info.Type == "" || info.Type == pb.RoomTypeRoom) {
					info.IsDirect = true
					info.Type = pb.RoomTypeDM
				}
			case event.MembershipBan:
				info.BlockedReason = BlockedReasonBanned
			}
		}
	}
	return tombstoneTarget
}

// applyRoomMetadataSnapshot replaces metadata with a complete homeserver state
// snapshot. Entries omitted from the snapshot are removed, while local
// bookkeeping such as membership, join source, ownership flags and direct-chat
// markers is preserved.
func (b *Bot) applyRoomMetadataSnapshot(ctx context.Context, roomID id.RoomID, events []*event.Event) {
	var tombstoneTarget id.RoomID
	b.mutateRoom(roomID, func(info *RoomInfo) {
		// Start from a zero metadata snapshot while carrying over only local
		// bookkeeping. Absent state events therefore cannot leave stale fields.
		next := RoomInfo{
			RoomID:        roomID,
			Membership:    info.Membership,
			IsDirect:      info.IsDirect,
			MemberCount:   info.MemberCount,
			JoinSource:    info.JoinSource,
			OwnerKicked:   info.OwnerKicked,
			BlockedReason: info.BlockedReason,
			CallMembers:   retainStickyCallMembers(info.CallMembers, time.Now()),
		}
		if next.IsDirect || info.Kind() == pb.RoomTypeDM || b.IsDirectRoom(roomID) {
			next.IsDirect = true
			next.Type = pb.RoomTypeDM
		}
		if strings.HasPrefix(next.BlockedReason, unsupportedEncryptionPrefix) {
			next.BlockedReason = ""
		}
		for _, evt := range events {
			if evt == nil || evt.StateKey == nil {
				continue
			}
			b.updateStateStore(ctx, evt)
			if evt.Type == event.StateMember && *evt.StateKey != string(b.UserID()) {
				continue
			}
			target := b.foldStateEvent(&next, evt, *evt.StateKey)
			if target != "" {
				tombstoneTarget = target
			}
		}
		if IsHydrationBlocked(next) {
			next.BlockedReason = ""
		}
		*info = next
	})
	b.bumpRoomGeneration(roomID)
	if tombstoneTarget != "" {
		b.migrateRoomReferences(roomID, tombstoneTarget)
	}
}

func joinRulesFromContent(content *event.JoinRulesEventContent) JoinRules {
	if content == nil {
		return JoinRules{}
	}
	rules := JoinRules{Rule: content.JoinRule}
	if len(content.Allow) == 0 {
		return rules
	}
	seen := make(map[id.RoomID]struct{}, len(content.Allow))
	rules.Allows = make([]id.RoomID, 0, len(content.Allow))
	for _, allow := range content.Allow {
		if allow.Type != event.JoinRuleAllowRoomMembership || allow.RoomID == "" {
			continue
		}
		if _, exists := seen[allow.RoomID]; exists {
			continue
		}
		seen[allow.RoomID] = struct{}{}
		rules.Allows = append(rules.Allows, allow.RoomID)
	}
	if len(rules.Allows) == 0 {
		rules.Allows = nil
	}
	return rules
}

func advertisedAliases(alias id.RoomAlias, alternates []id.RoomAlias) []id.RoomAlias {
	out := make([]id.RoomAlias, 0, len(alternates)+1)
	seen := make(map[id.RoomAlias]struct{}, len(alternates)+1)
	add := func(value id.RoomAlias) {
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	add(alias)
	for _, alternate := range alternates {
		add(alternate)
	}
	return out
}

func (b *Bot) mutateRoom(roomID id.RoomID, fn func(*RoomInfo)) RoomInfo {
	b.roomsMu.Lock()
	defer b.roomsMu.Unlock()
	info := b.rooms[roomID]
	if info == nil {
		info = &RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom}
		if b.IsDirectRoom(roomID) {
			info.IsDirect = true
			info.Type = pb.RoomTypeDM
		}
		b.rooms[roomID] = info
	}
	fn(info)
	return cloneRoomInfo(info)
}

func cloneRoomInfo(info *RoomInfo) RoomInfo {
	if info == nil {
		return RoomInfo{}
	}
	out := *info
	out.Aliases = append([]id.RoomAlias(nil), info.Aliases...)
	out.AdditionalCreators = append([]id.UserID(nil), info.AdditionalCreators...)
	out.JoinRules = info.JoinRules.Clone()
	out.SpaceChildren = make(map[id.RoomID]SpaceChild, len(info.SpaceChildren))
	for k, v := range info.SpaceChildren {
		v.Via = append([]string(nil), v.Via...)
		out.SpaceChildren[k] = v
	}
	out.SpaceParents = make(map[id.RoomID]SpaceParent, len(info.SpaceParents))
	for k, v := range info.SpaceParents {
		v.Via = append([]string(nil), v.Via...)
		out.SpaceParents[k] = v
	}
	out.CallSlots = make(map[string]CallSlot, len(info.CallSlots))
	for k, v := range info.CallSlots {
		out.CallSlots[k] = v
	}
	out.CallMembers = make(map[string]CallMember, len(info.CallMembers))
	for k, v := range info.CallMembers {
		out.CallMembers[k] = v
	}
	return out
}

func (b *Bot) reconcileJoinedRooms(ctx context.Context) error {
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	resp, err := cli.JoinedRooms(ctx)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to reconcile joined rooms")
		return err
	}
	joinedIDs := append([]id.RoomID(nil), resp.JoinedRooms...)
	sort.Slice(joinedIDs, func(i, j int) bool { return joinedIDs[i] < joinedIDs[j] })
	joined := make(map[id.RoomID]struct{}, len(joinedIDs))
	for _, roomID := range joinedIDs {
		joined[roomID] = struct{}{}
		b.mutateRoom(roomID, func(info *RoomInfo) {
			if info.Membership != event.MembershipJoin {
				info.Membership = event.MembershipJoin
				if info.JoinSource == "" {
					info.JoinSource = "other"
				}
			}
			if info.BlockedReason == BlockedReasonNotJoinedStartup {
				info.BlockedReason = ""
			}
		})
	}
	b.roomsMu.RLock()
	var stale []id.RoomID
	for roomID, info := range b.rooms {
		if info.Membership == event.MembershipJoin {
			if _, ok := joined[roomID]; !ok {
				stale = append(stale, roomID)
			}
		}
	}
	b.roomsMu.RUnlock()
	for _, roomID := range stale {
		b.dropRoom(roomID)
	}
	// The homeserver's joined room list is authoritative. Hydrate metadata
	// for every joined room so a fresh process rebuilds Spaces, channels,
	// join rules and hierarchy links without persisted copies.
	for _, roomID := range joinedIDs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.markRoomMetadataStale(roomID)
		if err := b.RefreshRoomMetadata(ctx, roomID); err != nil {
			b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to load room metadata from homeserver")
		}
	}
	return nil
}

func (b *Bot) dropRoom(roomID id.RoomID) {
	b.roomsMu.Lock()
	delete(b.rooms, roomID)
	delete(b.members, roomID)
	delete(b.membersComplete, roomID)
	delete(b.metadataFresh, roomID)
	delete(b.roomGen, roomID)
	b.roomsMu.Unlock()
}

func countJoinedMembers(members map[id.UserID]MemberState) int {
	count := 0
	for _, state := range members {
		if state.Membership == event.MembershipJoin {
			count++
		}
	}
	return count
}

// migrateRoomReferences moves durable outbox rows to an upgraded room. Feature
// state is reconciled from live room state, so no feature tables are patched.
func (b *Bot) migrateRoomReferences(oldID, newID id.RoomID) {
	query := "UPDATE " + pb.CollectionOutbox +
		" SET " + pb.FieldRoomID + " = {:new}" +
		" WHERE " + pb.FieldRoomID + " = {:old}" +
		" AND " + pb.FieldStatus + " IN ({:pending}, {:failed}, {:sending})" +
		// Edit and redaction rows target an event in the original room.
		" AND COALESCE(" + pb.FieldMessageTarget + ", '') = ''"
	if _, err := b.app.DB().NewQuery(query).Bind(dbx.Params{
		"new": string(newID), "old": string(oldID),
		"pending": pb.OutboxPending, "failed": pb.OutboxFailed, "sending": pb.OutboxSending,
	}).Execute(); err != nil {
		b.log.Warn().Err(err).Str("old_room_id", string(oldID)).Str("new_room_id", string(newID)).Msg("failed to migrate outbox rows to upgraded room")
	}
}
