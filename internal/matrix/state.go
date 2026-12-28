// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

type MemberUpdate struct {
	RoomID      id.RoomID
	UserID      id.UserID
	Membership  event.Membership
	DisplayName string
	PowerLevel  int
}

var stateCallMember = event.Type{Type: "m.call.member", Class: event.StateEventType}

// applyStateGuarded folds one state event into the in-memory cache and mirrors
// durable parts into PocketBase. Quarantined rooms are mirrored so state is
// not lost, but no automation is triggered from here.
func (b *Bot) applyStateGuarded(_ context.Context, evt *event.Event, _ bool) {
	if evt.StateKey == nil {
		return
	}
	stateKey := *evt.StateKey
	dirty := false
	snap := b.mutateRoom(evt.RoomID, func(info *RoomInfo) {
		info.LastEventAt = time.UnixMilli(evt.Timestamp)
		switch evt.Type {
		case event.StateCreate:
			content := evt.Content.AsCreate()
			switch string(content.Type) {
			case string(event.RoomTypeSpace):
				info.Type = pb.RoomTypeSpace
			case "org.matrix.msc3417.call":
				info.Type = pb.RoomTypeCall
			default:
				if info.Type == "" {
					info.Type = pb.RoomTypeRoom
				}
			}
			info.CreateKnown = true
			info.Creator = content.Creator
			info.AdditionalCreators = append([]id.UserID(nil), content.AdditionalCreators...)
			info.CreatorPower = content.SupportsCreatorPower()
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
		case event.StateCanonicalAlias:
			info.Alias = evt.Content.AsCanonicalAlias().Alias
			dirty = true
		case event.StateEncryption:
			content := evt.Content.AsEncryption()
			info.Encrypted = true
			if content.Algorithm != id.AlgorithmMegolmV1 {
				info.BlockedReason = fmt.Sprintf("unsupported encryption algorithm %q", content.Algorithm)
			}
			dirty = true
		case event.StateJoinRules:
			info.JoinRule = evt.Content.AsJoinRules().JoinRule
			dirty = true
		case event.StatePowerLevels:
			info.PowerLevels = evt.Content.AsPowerLevels()
			dirty = true
		case event.StateTombstone:
			info.UpgradedTo = evt.Content.AsTombstone().ReplacementRoom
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
		case stateCallMember:
			if info.CallMembers == nil {
				info.CallMembers = make(map[id.UserID]CallMember)
			}
			userID := id.UserID(stateKey)
			if member, ok := parseCallMember(evt.Content.Raw); ok {
				info.CallMembers[userID] = member
			} else {
				delete(info.CallMembers, userID)
			}
			dirty = true
		case event.StateMember:
			content := evt.Content.AsMember()
			if _, counted := b.counted[evt.RoomID]; !counted {
				info.MemberCount = 0
				b.counted[evt.RoomID] = struct{}{}
			}
			if b.members[evt.RoomID] == nil {
				b.members[evt.RoomID] = make(map[id.UserID]MemberState)
			}
			userID := id.UserID(stateKey)
			prev, known := b.members[evt.RoomID][userID]
			b.members[evt.RoomID][userID] = MemberState{
				Membership:  content.Membership,
				DisplayName: content.Displayname,
			}
			countChanged := false
			if known {
				if prev.Membership != event.MembershipJoin && content.Membership == event.MembershipJoin {
					info.MemberCount++
					countChanged = true
				}
				if prev.Membership == event.MembershipJoin && content.Membership != event.MembershipJoin && info.MemberCount > 0 {
					info.MemberCount--
					countChanged = true
				}
			} else if content.Membership == event.MembershipJoin {
				info.MemberCount++
				countChanged = true
			}
			if countChanged {
				if last := b.lastCountWrite[evt.RoomID]; time.Since(last) > 30*time.Second {
					b.lastCountWrite[evt.RoomID] = time.Now()
					dirty = true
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
					if content.IsDirect {
						info.IsDirect = true
						info.Type = pb.RoomTypeDM
					}
				case event.MembershipBan:
					info.BlockedReason = "banned from room"
				}
			} else if content.IsDirect && (info.Type == "" || info.Type == pb.RoomTypeRoom) {
				info.IsDirect = true
				info.Type = pb.RoomTypeDM
				dirty = true
			}
		}
	})
	if evt.Type == event.StateMember {
		b.enqueueMember(snap, evt, stateKey)
	}
	if dirty {
		b.persistRoom(snap)
	}
}

func parseCallMember(raw map[string]any) (CallMember, bool) {
	var best CallMember
	if raw == nil {
		return best, false
	}
	now := time.Now()
	list, _ := raw["memberships"].([]any)
	found := false
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		expiresRaw, ok := entry["expires_ts"].(float64)
		if !ok {
			if n, ok := entry["expires_ts"].(json.Number); ok {
				if v, err := n.Int64(); err == nil {
					expiresRaw = float64(v)
				}
			}
		}
		if expiresRaw <= 0 {
			continue
		}
		expires := time.UnixMilli(int64(expiresRaw))
		if expires.Before(now) {
			continue
		}
		if !found || expires.After(best.ExpiresAt) {
			best.ExpiresAt = expires
			if v, ok := entry["device_id"].(string); ok {
				best.DeviceID = v
			}
			if v, ok := entry["call_id"].(string); ok {
				best.CallID = v
			}
			found = true
		}
	}
	return best, found
}

func (b *Bot) mutateRoom(roomID id.RoomID, fn func(*RoomInfo)) RoomInfo {
	b.roomsMu.Lock()
	defer b.roomsMu.Unlock()
	info := b.rooms[roomID]
	if info == nil {
		info = &RoomInfo{RoomID: roomID, Type: pb.RoomTypeRoom}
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
	out.AdditionalCreators = append([]id.UserID(nil), info.AdditionalCreators...)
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
	out.CallMembers = make(map[id.UserID]CallMember, len(info.CallMembers))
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
			if err := b.upsertMemberRecord(u); err != nil {
				b.log.Debug().Err(err).Str("room_id", string(u.RoomID)).Msg("failed to mirror member")
			}
			if err := b.upsertUserRecord(u); err != nil {
				b.log.Debug().Err(err).Str("user_id", string(u.UserID)).Msg("failed to mirror user")
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case u := <-b.memberCh:
			batch = append(batch, u)
			if len(batch) >= 200 {
				flush()
			}
		case <-ticker.C:
			if len(batch) > 0 {
				flush()
			}
		}
	}
}

func (b *Bot) upsertMemberRecord(u MemberUpdate) error {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionRoomMembers,
		"room = {:room} && user_id = {:user}",
		map[string]any{"room": string(u.RoomID), "user": string(u.UserID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionRoomMembers)
		if cerr != nil {
			return cerr
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldRoom, string(u.RoomID))
		rec.Set(pb.FieldUserID, string(u.UserID))
	}
	rec.Set(pb.FieldMembership, string(u.Membership))
	rec.Set(pb.FieldDisplayName, u.DisplayName)
	rec.Set(pb.FieldPowerLevel, u.PowerLevel)
	return b.app.Save(rec)
}

func (b *Bot) persistRoom(info RoomInfo) {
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
			"room_id = {:id}", map[string]any{"id": string(info.RoomID)})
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
	rec.Set(pb.FieldAlias, string(info.Alias))
	rec.Set(pb.FieldName, info.Name)
	rec.Set(pb.FieldTopic, info.Topic)
	rec.Set(pb.FieldRoomType, info.Kind())
	rec.Set(pb.FieldIsDirect, info.IsDirect)
	rec.Set(pb.FieldEncrypted, info.Encrypted)
	rec.Set(pb.FieldJoinRule, string(info.JoinRule))
	rec.Set(pb.FieldMembership, string(info.Membership))
	rec.Set(pb.FieldBotPowerLevel, info.ActorPowerLevel(b.UserID()))
	rec.Set(pb.FieldMemberCount, info.MemberCount)
	rec.Set(pb.FieldTombstoneOf, string(info.TombstoneOf))
	rec.Set(pb.FieldUpgradedTo, string(info.UpgradedTo))
	rec.Set(pb.FieldOwnerKicked, info.OwnerKicked)
	rec.Set(pb.FieldJoinSource, info.JoinSource)
	rec.Set(pb.FieldBlockedReason, info.BlockedReason)
	if !info.LastEventAt.IsZero() {
		rec.Set(pb.FieldLastEventAt, info.LastEventAt.UTC())
	}
	setJSONField(rec, pb.FieldPowerLevels, info.PowerLevels)
	setJSONField(rec, pb.FieldSpaceChildren, info.SpaceChildren)
	setJSONField(rec, pb.FieldSpaceParents, info.SpaceParents)
	setJSONField(rec, pb.FieldCallMembers, info.CallMembers)
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Str("room_id", string(info.RoomID)).Msg("failed to mirror room")
		return
	}
	b.roomsMu.Lock()
	b.roomIDs[info.RoomID] = rec.Id
	b.roomsMu.Unlock()
}

func setJSONField(rec *core.Record, field string, value any) {
	if value == nil {
		return
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	var obj any
	if json.Unmarshal(raw, &obj) == nil {
		rec.Set(field, obj)
	}
}

func (b *Bot) loadRoomCache(_ context.Context) {
	collection, err := b.app.FindCollectionByNameOrId(pb.CollectionRooms)
	if err != nil {
		return
	}
	records, err := b.app.FindAllRecords(collection)
	if err != nil {
		return
	}
	b.roomsMu.Lock()
	roomCount := 0
	for _, rec := range records {
		roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
		if roomID == "" {
			continue
		}
		roomCount++
		info := &RoomInfo{
			RoomID:        roomID,
			Alias:         id.RoomAlias(rec.GetString(pb.FieldAlias)),
			Name:          rec.GetString(pb.FieldName),
			Topic:         rec.GetString(pb.FieldTopic),
			Type:          rec.GetString(pb.FieldRoomType),
			IsDirect:      rec.GetBool(pb.FieldIsDirect),
			Encrypted:     rec.GetBool(pb.FieldEncrypted),
			JoinRule:      event.JoinRule(rec.GetString(pb.FieldJoinRule)),
			Membership:    event.Membership(rec.GetString(pb.FieldMembership)),
			MemberCount:   rec.GetInt(pb.FieldMemberCount),
			TombstoneOf:   id.RoomID(rec.GetString(pb.FieldTombstoneOf)),
			UpgradedTo:    id.RoomID(rec.GetString(pb.FieldUpgradedTo)),
			OwnerKicked:   rec.GetBool(pb.FieldOwnerKicked),
			JoinSource:    rec.GetString(pb.FieldJoinSource),
			BlockedReason: rec.GetString(pb.FieldBlockedReason),
			LastEventAt:   pb.TimeOf(rec, pb.FieldLastEventAt),
			SpaceChildren: make(map[id.RoomID]SpaceChild),
			SpaceParents:  make(map[id.RoomID]SpaceParent),
			CallMembers:   make(map[id.UserID]CallMember),
		}
		decodeJSON(rec, pb.FieldPowerLevels, &info.PowerLevels)
		decodeJSON(rec, pb.FieldSpaceChildren, &info.SpaceChildren)
		decodeJSON(rec, pb.FieldSpaceParents, &info.SpaceParents)
		decodeJSON(rec, pb.FieldCallMembers, &info.CallMembers)
		if info.SpaceChildren == nil {
			info.SpaceChildren = make(map[id.RoomID]SpaceChild)
		}
		if info.SpaceParents == nil {
			info.SpaceParents = make(map[id.RoomID]SpaceParent)
		}
		if info.CallMembers == nil {
			info.CallMembers = make(map[id.UserID]CallMember)
		}
		b.rooms[roomID] = info
		b.roomIDs[roomID] = rec.Id
	}
	b.roomsMu.Unlock()
	b.log.Info().Int("rooms", roomCount).Msg("room cache loaded")
}

func decodeJSON(rec *core.Record, field string, out any) {
	raw := rec.Get(field)
	if raw == nil {
		return
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, out)
}

func (b *Bot) reconcileJoinedRooms(ctx context.Context) {
	cli := b.Client()
	if cli == nil {
		return
	}
	resp, err := cli.JoinedRooms(ctx)
	if err != nil {
		return
	}
	joined := make(map[id.RoomID]struct{}, len(resp.JoinedRooms))
	for _, roomID := range resp.JoinedRooms {
		joined[roomID] = struct{}{}
		snap := b.mutateRoom(roomID, func(info *RoomInfo) {
			if info.Membership != event.MembershipJoin {
				info.Membership = event.MembershipJoin
				if info.JoinSource == "" {
					info.JoinSource = "other"
				}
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
			i.BlockedReason = "not present in /joined_rooms at startup"
		})
		b.persistRoom(snap)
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
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionUsers, "mxid = {:mxid}", map[string]any{"mxid": string(u.UserID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionUsers)
		if cerr != nil {
			return cerr
		}
		rec = core.NewRecord(collection)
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
	_, _ = b.app.DB().NewQuery("UPDATE bot_outbox SET room_id = {:new} WHERE room_id = {:old} AND status IN ('pending', 'failed', 'sending')").
		Bind(dbx.Params{"new": string(newID), "old": string(oldID)}).Execute()
}
