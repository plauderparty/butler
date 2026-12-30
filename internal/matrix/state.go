// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

type MemberUpdate struct {
	RoomID      id.RoomID
	UserID      id.UserID
	Membership  event.Membership
	DisplayName string
	PowerLevel  int
}

// applyStateGuarded folds one state event into the in-memory cache and mirrors
// durable parts into PocketBase. Quarantined rooms are mirrored so state is
// not lost, but no automation is triggered from here.
func (b *Bot) applyStateGuarded(evt *event.Event) {
	if evt.StateKey == nil {
		return
	}
	stateKey := *evt.StateKey
	var dirty bool
	var tombstoneTarget id.RoomID
	snap := b.mutateRoom(evt.RoomID, func(info *RoomInfo) {
		dirty, tombstoneTarget = b.foldStateEvent(info, evt, stateKey)
	})
	if evt.Type == event.StateMember {
		b.enqueueMember(snap, evt, stateKey)
	}
	if dirty {
		b.persistRoom(snap)
	}
	if tombstoneTarget != "" {
		b.migrateRoomReferences(evt.RoomID, tombstoneTarget)
	}
}

// foldStateEvent applies one state event to an already locked room snapshot.
// It is shared by live events and authoritative metadata snapshots.
func (b *Bot) foldStateEvent(info *RoomInfo, evt *event.Event, stateKey string) (bool, id.RoomID) {
	var dirty bool
	var tombstoneTarget id.RoomID
	if at := time.UnixMilli(evt.Timestamp); at.After(info.LastEventAt) {
		info.LastEventAt = at
	}
	if isRTCSlotStateEventType(evt.Type.Type) {
		return applyRTCSlotStateEvent(info, evt, stateKey), ""
	}
	if isLegacyCallMemberStateEventType(evt.Type.Type) {
		return applyLegacyCallMemberStateEvent(info, evt, stateKey, time.Now()), ""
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
		if content.Predecessor != nil {
			info.TombstoneOf = content.Predecessor.RoomID
		}
		dirty = true
	case event.StateRoomName:
		info.Name = evt.Content.AsRoomName().Name
		dirty = true
	case event.StateTopic:
		info.Topic = evt.Content.AsTopic().Topic
		dirty = true
	case event.StateRoomAvatar:
		info.AvatarURL = evt.Content.AsRoomAvatar().URL
		dirty = true
	case event.StateCanonicalAlias:
		content := evt.Content.AsCanonicalAlias()
		info.Aliases = advertisedAliases(content.Alias, content.AltAliases)
		dirty = true
	case event.StateEncryption:
		content := evt.Content.AsEncryption()
		info.Encrypted = true
		if content.Algorithm != id.AlgorithmMegolmV1 {
			info.BlockedReason = fmt.Sprintf("%s %q", unsupportedEncryptionPrefix, content.Algorithm)
		} else if strings.HasPrefix(info.BlockedReason, unsupportedEncryptionPrefix) {
			info.BlockedReason = ""
		}
		dirty = true
	case event.StateJoinRules:
		info.JoinRules = joinRulesFromContent(evt.Content.AsJoinRules())
		dirty = true
	case event.StatePowerLevels:
		info.PowerLevels = evt.Content.AsPowerLevels()
		dirty = true
	case event.StateTombstone:
		info.UpgradedTo = evt.Content.AsTombstone().ReplacementRoom
		tombstoneTarget = info.UpgradedTo
		dirty = true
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
		dirty = true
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
		dirty = true
	case event.StateMember:
		content := evt.Content.AsMember()
		userID := id.UserID(stateKey)
		_, _, countChanged := b.setMemberLocked(info, evt.RoomID, userID, MemberState{
			Membership:  content.Membership,
			DisplayName: content.Displayname,
		})
		if countChanged {
			if last := b.lastCountWrite[evt.RoomID]; time.Since(last) > 30*time.Second {
				b.lastCountWrite[evt.RoomID] = time.Now()
				dirty = true
			} else {
				b.pendingCount[evt.RoomID] = struct{}{}
			}
		}
		if userID == b.UserID() {
			info.Membership = content.Membership
			dirty = true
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
		} else if content.IsDirect && (info.Type == "" || info.Type == pb.RoomTypeRoom) {
			info.IsDirect = true
			info.Type = pb.RoomTypeDM
			dirty = true
		}
	}
	return dirty, tombstoneTarget
}

// applyRoomMetadataSnapshot replaces metadata with a complete homeserver state
// snapshot. Entries omitted from the snapshot are removed, while local
// bookkeeping such as membership, join source, ownership flags and direct-chat
// markers is preserved.
func (b *Bot) applyRoomMetadataSnapshot(roomID id.RoomID, events []*event.Event) {
	var tombstoneTarget id.RoomID
	snap := b.mutateRoom(roomID, func(info *RoomInfo) {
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
			LastEventAt:   info.LastEventAt,
			CallMembers:   retainStickyCallMembers(info.CallMembers, time.Now()),
		}
		if next.IsDirect || info.Kind() == pb.RoomTypeDM {
			next.Type = pb.RoomTypeDM
		}
		if strings.HasPrefix(next.BlockedReason, unsupportedEncryptionPrefix) {
			next.BlockedReason = ""
		}
		for _, evt := range events {
			if evt == nil || evt.StateKey == nil {
				continue
			}
			if evt.Type == event.StateMember && *evt.StateKey != string(b.UserID()) {
				continue
			}
			_, target := b.foldStateEvent(&next, evt, *evt.StateKey)
			if target != "" {
				tombstoneTarget = target
			}
		}
		if IsHydrationBlocked(next) {
			next.BlockedReason = ""
		}
		*info = next
	})
	b.persistRoom(snap)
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
		b.rooms[roomID] = info
	}
	nextRevision := info.revision + 1
	fn(info)
	info.revision = nextRevision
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

func (b *Bot) enqueueMember(info RoomInfo, evt *event.Event, userID string) {
	update := MemberUpdate{
		RoomID:      evt.RoomID,
		UserID:      id.UserID(userID),
		Membership:  evt.Content.AsMember().Membership,
		DisplayName: evt.Content.AsMember().Displayname,
		PowerLevel:  info.ActorPowerLevel(id.UserID(userID)),
	}
	select {
	case b.memberCh <- update:
	default:
		b.log.Debug().Msg("member mirror queue full, dropping update")
	}
}

func (b *Bot) flushMembers(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	batch := make([]MemberUpdate, 0, 200)
	flush := func() {
		for _, u := range batch {
			if err := b.saveMemberMirror(u); err != nil {
				b.log.Debug().Err(err).Str("room_id", string(u.RoomID)).Str("user_id", string(u.UserID)).Msg("failed to mirror member")
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			// Drain queued updates before the final flush so state changes are
			// not lost on shutdown.
			for {
				select {
				case u := <-b.memberCh:
					batch = append(batch, u)
				default:
					flush()
					b.flushPendingCounts()
					return
				}
			}
		case u := <-b.memberCh:
			batch = append(batch, u)
			if len(batch) >= 200 {
				flush()
			}
		case <-ticker.C:
			if len(batch) > 0 {
				flush()
			}
			b.flushPendingCounts()
		}
	}
}

func (b *Bot) flushPendingCounts() {
	now := time.Now()
	b.roomsMu.Lock()
	var snaps []RoomInfo
	for roomID := range b.pendingCount {
		if now.Sub(b.lastCountWrite[roomID]) < 30*time.Second {
			continue
		}
		delete(b.pendingCount, roomID)
		b.lastCountWrite[roomID] = now
		if info := b.rooms[roomID]; info != nil {
			snaps = append(snaps, cloneRoomInfo(info))
		}
	}
	b.roomsMu.Unlock()
	for _, info := range snaps {
		b.persistRoom(info)
	}
}

func (b *Bot) upsertMemberRecord(u MemberUpdate) error {
	rec, created, err := recordutil.FindOrNew(b.app, pb.CollectionRoomMembers,
		pb.And(pb.Eq(pb.FieldRoom, "room"), pb.Eq(pb.FieldUserID, "user")),
		dbx.Params{"room": string(u.RoomID), "user": string(u.UserID)})
	if err != nil {
		return err
	}
	if created {
		rec.Set(pb.FieldRoom, string(u.RoomID))
		rec.Set(pb.FieldUserID, string(u.UserID))
	}
	rec.Set(pb.FieldMembership, string(u.Membership))
	rec.Set(pb.FieldDisplayName, u.DisplayName)
	rec.Set(pb.FieldPowerLevel, u.PowerLevel)
	return b.app.Save(rec)
}

func (b *Bot) persistRoom(info RoomInfo) {
	b.persistMu.Lock()
	defer b.persistMu.Unlock()
	if b.persistedRevisions == nil {
		b.persistedRevisions = make(map[id.RoomID]uint64)
	}
	if info.revision != 0 && info.revision <= b.persistedRevisions[info.RoomID] {
		return
	}
	b.roomsMu.RLock()
	recID := b.roomIDs[info.RoomID]
	b.roomsMu.RUnlock()
	var rec *core.Record
	var err error
	if recID != "" {
		rec, err = b.app.FindRecordById(pb.CollectionRooms, recID)
	}
	if rec == nil {
		rec, err = b.app.FindFirstRecordByFilter(pb.CollectionRooms,
			pb.Eq(pb.FieldRoomID, "id"), map[string]any{"id": string(info.RoomID)})
	}
	if err != nil || rec == nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionRooms)
		if cerr != nil {
			b.log.Warn().Err(cerr).Msg("rooms collection missing")
			return
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldRoomID, string(info.RoomID))
	}
	rec.Set(pb.FieldName, info.Name)
	rec.Set(pb.FieldTopic, info.Topic)
	rec.Set(pb.FieldAvatarURL, string(info.AvatarURL))
	rec.Set(pb.FieldRoomType, info.Kind())
	rec.Set(pb.FieldIsDirect, info.IsDirect)
	rec.Set(pb.FieldEncrypted, info.Encrypted)
	rec.Set(pb.FieldMembership, string(info.Membership))
	rec.Set(pb.FieldBotPowerLevel, info.ActorPowerLevel(b.UserID()))
	rec.Set(pb.FieldCreator, string(info.Creator))
	setJSONFields(b, rec, map[string]any{
		pb.FieldAliases:            info.Aliases,
		pb.FieldJoinRules:          info.JoinRules.Clone(),
		pb.FieldPowerLevels:        info.PowerLevels,
		pb.FieldAdditionalCreators: info.AdditionalCreators,
		pb.FieldSpaceChildren:      info.SpaceChildren,
		pb.FieldSpaceParents:       info.SpaceParents,
		pb.FieldCallSlots:          info.CallSlots,
		pb.FieldCallMembers:        info.CallMembers,
	})
	rec.Set(pb.FieldMemberCount, info.MemberCount)
	rec.Set(pb.FieldTombstoneOf, string(info.TombstoneOf))
	rec.Set(pb.FieldUpgradedTo, string(info.UpgradedTo))
	rec.Set(pb.FieldOwnerKicked, info.OwnerKicked)
	rec.Set(pb.FieldJoinSource, info.JoinSource)
	rec.Set(pb.FieldBlockedReason, info.BlockedReason)
	if !info.LastEventAt.IsZero() {
		rec.Set(pb.FieldLastEventAt, info.LastEventAt.UTC())
	}
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Str("room_id", string(info.RoomID)).Msg("failed to mirror room")
		return
	}
	b.roomsMu.Lock()
	b.roomIDs[info.RoomID] = rec.Id
	b.roomsMu.Unlock()
	if info.revision > b.persistedRevisions[info.RoomID] {
		b.persistedRevisions[info.RoomID] = info.revision
	}
}

func setJSONFields(b *Bot, rec *core.Record, fields map[string]any) {
	for field, value := range fields {
		if err := recordutil.SetJSON(rec, field, value); err != nil {
			b.log.Debug().Err(err).Str("field", field).Msg("failed to encode room JSON field")
		}
	}
}

func (b *Bot) loadRoomCache(_ context.Context) {
	roomCollection, err := b.app.FindCollectionByNameOrId(pb.CollectionRooms)
	if err != nil {
		return
	}
	roomRecords, err := b.app.FindAllRecords(roomCollection)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to load room cache")
		return
	}
	memberCollection, err := b.app.FindCollectionByNameOrId(pb.CollectionRoomMembers)
	if err != nil {
		return
	}
	memberRecords, err := b.app.FindAllRecords(memberCollection)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to load member cache")
		return
	}

	accountDirect := make(map[id.RoomID]struct{})
	var directIDs []string
	if ok, err := pb.GetState(b.app, stateAccountDirect, &directIDs); err != nil {
		b.log.Warn().Err(err).Msg("failed to load direct-chat account data")
	} else if ok {
		for _, roomID := range directIDs {
			if roomID != "" {
				accountDirect[id.RoomID(roomID)] = struct{}{}
			}
		}
	}

	members := make(map[id.RoomID]map[id.UserID]MemberState)
	for _, rec := range memberRecords {
		roomID := id.RoomID(rec.GetString(pb.FieldRoom))
		userID := id.UserID(rec.GetString(pb.FieldUserID))
		if roomID == "" || userID == "" {
			continue
		}
		if members[roomID] == nil {
			members[roomID] = make(map[id.UserID]MemberState)
		}
		members[roomID][userID] = MemberState{
			Membership:  event.Membership(rec.GetString(pb.FieldMembership)),
			DisplayName: rec.GetString(pb.FieldDisplayName),
		}
	}

	b.roomsMu.Lock()
	if b.accountDirect == nil {
		b.accountDirect = make(map[id.RoomID]struct{})
	}
	for roomID := range accountDirect {
		b.accountDirect[roomID] = struct{}{}
	}
	roomCount := 0
	for _, rec := range roomRecords {
		roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
		if roomID == "" {
			continue
		}
		roomCount++
		info := &RoomInfo{
			RoomID:        roomID,
			Name:          rec.GetString(pb.FieldName),
			Topic:         rec.GetString(pb.FieldTopic),
			AvatarURL:     id.ContentURIString(rec.GetString(pb.FieldAvatarURL)),
			Type:          rec.GetString(pb.FieldRoomType),
			IsDirect:      rec.GetBool(pb.FieldIsDirect),
			Encrypted:     rec.GetBool(pb.FieldEncrypted),
			Membership:    event.Membership(rec.GetString(pb.FieldMembership)),
			Creator:       id.UserID(rec.GetString(pb.FieldCreator)),
			MemberCount:   rec.GetInt(pb.FieldMemberCount),
			TombstoneOf:   id.RoomID(rec.GetString(pb.FieldTombstoneOf)),
			UpgradedTo:    id.RoomID(rec.GetString(pb.FieldUpgradedTo)),
			OwnerKicked:   rec.GetBool(pb.FieldOwnerKicked),
			JoinSource:    rec.GetString(pb.FieldJoinSource),
			BlockedReason: rec.GetString(pb.FieldBlockedReason),
			LastEventAt:   pb.TimeOf(rec, pb.FieldLastEventAt),
			SpaceChildren: make(map[id.RoomID]SpaceChild),
			SpaceParents:  make(map[id.RoomID]SpaceParent),
			CallSlots:     make(map[string]CallSlot),
			CallMembers:   make(map[string]CallMember),
		}
		recordutil.DecodeJSON(rec, pb.FieldAliases, &info.Aliases)
		recordutil.DecodeJSON(rec, pb.FieldJoinRules, &info.JoinRules)
		recordutil.DecodeJSON(rec, pb.FieldPowerLevels, &info.PowerLevels)
		recordutil.DecodeJSON(rec, pb.FieldAdditionalCreators, &info.AdditionalCreators)
		recordutil.DecodeJSON(rec, pb.FieldSpaceChildren, &info.SpaceChildren)
		recordutil.DecodeJSON(rec, pb.FieldSpaceParents, &info.SpaceParents)
		recordutil.DecodeJSON(rec, pb.FieldCallSlots, &info.CallSlots)
		recordutil.DecodeJSON(rec, pb.FieldCallMembers, &info.CallMembers)
		if info.SpaceChildren == nil {
			info.SpaceChildren = make(map[id.RoomID]SpaceChild)
		}
		if info.SpaceParents == nil {
			info.SpaceParents = make(map[id.RoomID]SpaceParent)
		}
		if info.CallSlots == nil {
			info.CallSlots = make(map[string]CallSlot)
		}
		if info.CallMembers == nil {
			info.CallMembers = make(map[string]CallMember)
		}
		pruneCallMembers(info.CallMembers, time.Now())
		if b.members[roomID] == nil {
			b.members[roomID] = make(map[id.UserID]MemberState)
		}
		for userID, state := range members[roomID] {
			if _, exists := b.members[roomID][userID]; !exists {
				b.members[roomID][userID] = state
			}
		}
		if len(b.members[roomID]) > 0 {
			info.MemberCount = countJoinedMembers(b.members[roomID])
		}
		if previous := b.rooms[roomID]; previous != nil {
			info.revision = previous.revision
		}
		b.rooms[roomID] = info
		b.roomIDs[roomID] = rec.Id
	}
	b.roomsMu.Unlock()
	b.log.Info().Int("rooms", roomCount).Msg("room cache loaded")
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

func (b *Bot) reconcileJoinedRooms(ctx context.Context) {
	cli := b.Client()
	if cli == nil {
		return
	}
	resp, err := cli.JoinedRooms(ctx)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to reconcile joined rooms")
		return
	}
	joinedIDs := append([]id.RoomID(nil), resp.JoinedRooms...)
	sort.Slice(joinedIDs, func(i, j int) bool { return joinedIDs[i] < joinedIDs[j] })
	joined := make(map[id.RoomID]struct{}, len(joinedIDs))
	for _, roomID := range joinedIDs {
		joined[roomID] = struct{}{}
		snap := b.mutateRoom(roomID, func(info *RoomInfo) {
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
		b.persistRoom(snap)
	}
	b.roomsMu.RLock()
	var stale []RoomInfo
	for roomID, info := range b.rooms {
		if info.Membership == event.MembershipJoin {
			if _, ok := joined[roomID]; !ok {
				stale = append(stale, *info)
			}
		}
	}
	b.roomsMu.RUnlock()
	for _, info := range stale {
		snap := b.mutateRoom(info.RoomID, func(i *RoomInfo) {
			i.Membership = event.MembershipLeave
			i.BlockedReason = BlockedReasonNotJoinedStartup
		})
		b.persistRoom(snap)
		b.markRoomMetadataFresh(info.RoomID)
	}
	// The homeserver's joined room list is authoritative. Rehydrate metadata
	// for every joined room so a fresh or reset database recovers Spaces,
	// subspaces, channels, join rules and hierarchy links automatically.
	for _, roomID := range joinedIDs {
		if ctx.Err() != nil {
			return
		}
		if err := b.RefreshRoomMetadata(ctx, roomID); err != nil {
			b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to recover room metadata from homeserver")
		}
	}
}

func (b *Bot) upsertUserRecord(u MemberUpdate) error {
	fingerprint := string(u.Membership) + "|" + u.DisplayName
	b.usersMu.Lock()
	if b.userSeen[string(u.UserID)] == fingerprint {
		b.usersMu.Unlock()
		return nil
	}
	b.userSeen[string(u.UserID)] = fingerprint
	b.usersMu.Unlock()
	rec, created, err := recordutil.FindOrNew(b.app, pb.CollectionUsers, pb.Eq(pb.FieldMXID, "mxid"), dbx.Params{"mxid": string(u.UserID)})
	if err != nil {
		b.usersMu.Lock()
		delete(b.userSeen, string(u.UserID))
		b.usersMu.Unlock()
		return err
	}
	if created {
		rec.Set(pb.FieldMXID, string(u.UserID))
	}
	if u.DisplayName != "" {
		rec.Set(pb.FieldDisplayName, u.DisplayName)
	}
	rec.Set(pb.FieldMembership, string(u.Membership))
	rec.Set(pb.FieldLastSeen, pb.Now())
	if err := b.app.Save(rec); err != nil {
		b.usersMu.Lock()
		delete(b.userSeen, string(u.UserID))
		b.usersMu.Unlock()
		return err
	}
	return nil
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
