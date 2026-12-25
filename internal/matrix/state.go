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

// MemberUpdate is a queued write for the room_members mirror.
type MemberUpdate struct {
	RoomID      id.RoomID
	UserID      id.UserID
	Membership  event.Membership
	DisplayName string
	PowerLevel  int
}

// applyState folds one state event into the in-memory cache and mirrors the
// durable parts into PocketBase.
func (b *Bot) applyState(ctx context.Context, evt *event.Event) {
	b.applyStateGuarded(ctx, evt, false)
}

// applyStateGuarded is applyState with automation side effects suppressed for
// rooms that are still awaiting invite-authority verification.
func (b *Bot) applyStateGuarded(ctx context.Context, evt *event.Event, quarantined bool) {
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
				info.Type = "space"
			case "org.matrix.msc3417.call":
				info.Type = "call"
			default:
				if info.Type == "" {
					info.Type = "room"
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
			info.Algorithm = content.Algorithm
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

		case event.StateMember:
			content := evt.Content.AsMember()
			if _, counted := b.counted[evt.RoomID]; !counted {
				// The initial sync replays every member; do not add that to a
				// count restored from the database.
				info.MemberCount = 0
				b.counted[evt.RoomID] = struct{}{}
			}
			if b.members[evt.RoomID] == nil {
				b.members[evt.RoomID] = make(map[id.UserID]MemberState)
			}
			prev, known := b.members[evt.RoomID][id.UserID(stateKey)]
			b.members[evt.RoomID][id.UserID(stateKey)] = MemberState{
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
			// Persisting the count on every member event would turn an initial
			// sync into thousands of room-row writes. Throttle it per room.
			if countChanged {
				if last := b.lastCountWrite[evt.RoomID]; time.Since(last) > 30*time.Second {
					b.lastCountWrite[evt.RoomID] = time.Now()
					dirty = true
				}
			}

			if id.UserID(stateKey) == b.UserID() {
				info.Membership = content.Membership
				dirty = true
				switch content.Membership {
				case event.MembershipJoin:
					if info.JoinSource == "" {
						info.JoinSource = "other"
					}
					if content.IsDirect {
						info.IsDirect = true
						info.Type = "dm"
					}
					if !quarantined {
						if info.Type == "space" {
							b.StartSpaceWalk(evt.RoomID)
						}
						b.WakeSpaceEnrollment()
					}
				case event.MembershipLeave:
					if !quarantined {
						if info.Type == "space" && b.Settings().SpaceLeaveChildren {
							go b.LeaveSpaceChildren(context.Background(), evt.RoomID)
						}
						b.maybeRejoin(*info, "membership changed to leave")
					}
				case event.MembershipBan:
					info.BlockedReason = "banned from room"
				}
			} else if content.IsDirect && (info.Type == "" || info.Type == "room") {
				info.IsDirect = true
				info.Type = "dm"
				dirty = true
			}
		}
	})

	if evt.Type == event.StateMember {
		b.enqueueMember(snap, evt, stateKey)
		if !quarantined {
			// Invitations for the bot need policy handling.
			if stateKey == string(b.UserID()) && evt.Content.AsMember().Membership == event.MembershipInvite {
				b.handleInvite(ctx, evt, snap)
			} else if stateKey != string(b.UserID()) && snap.Kind() == pb.RoomTypeSpace &&
				evt.Content.AsMember().Membership == event.MembershipJoin {
				b.WakeSpaceEnrollment()
			}
		}
	}

	if dirty {
		b.persistRoom(snap)
	}
	if evt.Type == event.StateCreate && snap.Kind() == pb.RoomTypeSpace && snap.Membership == event.MembershipJoin {
		if !quarantined {
			b.maybeActivateEnrollmentFromVerifiedInvite(evt.RoomID)
			b.StartSpaceWalk(evt.RoomID)
		}
	}
	if !quarantined {
		switch evt.Type {
		case event.StateCreate, event.StateJoinRules, event.StatePowerLevels:
			b.WakeSpaceEnrollment()
		}
	}

	if evt.Type == event.StateSpaceChild {
		if !quarantined {
			b.handleSpaceChild(ctx, evt, snap)
		}
	}
	if evt.Type == event.StateSpaceParent {
		content := evt.Content.AsSpaceParent()
		parentID := id.RoomID(stateKey)
		if content.Canonical {
			b.setParentSpace(evt.RoomID, parentID)
		}
		if b.enrollment != nil {
			b.enrollment.InvalidateSpaceParent(evt.RoomID, parentID)
			if !quarantined {
				b.WakeSpaceEnrollment()
			}
		}
	}
	if evt.Type == event.StateTombstone {
		replacement := evt.Content.AsTombstone().ReplacementRoom
		if replacement != "" && !quarantined {
			b.log.Info().
				Str("room_id", string(evt.RoomID)).
				Str("replacement", string(replacement)).
				Msg("room upgraded (tombstone)")
			b.migrateRoomReferences(evt.RoomID, replacement)
			if b.cfg.Matrix.FollowUpgrade && snap.Membership == event.MembershipJoin && b.joins != nil {
				b.joins.Enqueue(JoinRequest{
					RoomID:      replacement,
					Source:      "rejoin",
					ParentSpace: snap.ParentSpace,
					Reason:      "room upgrade",
				})
			}
		}
	}
}

// mutateRoom applies fn under the room lock and returns a snapshot.
func (b *Bot) mutateRoom(roomID id.RoomID, fn func(*RoomInfo)) RoomInfo {
	b.roomsMu.Lock()
	defer b.roomsMu.Unlock()
	info := b.rooms[roomID]
	if info == nil {
		info = &RoomInfo{RoomID: roomID, Type: "room", AutoRejoin: b.cfg.Matrix.AutoRejoin}
		b.rooms[roomID] = info
	}
	fn(info)
	return *info
}

func (b *Bot) setParentSpace(roomID, spaceID id.RoomID) {
	b.roomsMu.Lock()
	defer b.roomsMu.Unlock()
	if info := b.rooms[roomID]; info != nil && info.ParentSpace == "" {
		info.ParentSpace = spaceID
	}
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

// flushMembers batches room_members writes so a large initial sync does not
// block the event loop.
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
		"room_id = {:room} && user_id = {:user}",
		map[string]any{"room": string(u.RoomID), "user": string(u.UserID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionRoomMembers)
		if cerr != nil {
			return cerr
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldRoomID, string(u.RoomID))
		rec.Set(pb.FieldUserID, string(u.UserID))
	}
	rec.Set(pb.FieldMembership, string(u.Membership))
	rec.Set(pb.FieldDisplayName, u.DisplayName)
	rec.Set(pb.FieldPowerLevel, u.PowerLevel)
	return b.app.Save(rec)
}

// persistRoom mirrors a room snapshot into PocketBase.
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
	rec.Set(pb.FieldBotPowerLevel, info.ActorPowerLevel(b.UserID()))
	rec.Set(pb.FieldMembership, string(info.Membership))
	rec.Set(pb.FieldMemberCount, info.MemberCount)
	rec.Set(pb.FieldParentSpace, string(info.ParentSpace))
	rec.Set(pb.FieldTombstoneOf, string(info.TombstoneOf))
	rec.Set(pb.FieldUpgradedTo, string(info.UpgradedTo))
	rec.Set(pb.FieldAutoRejoin, info.AutoRejoin)
	if info.JoinSource != "" {
		rec.Set(pb.FieldJoinSource, info.JoinSource)
	}
	if info.BlockedReason != "" {
		rec.Set(pb.FieldBlockedReason, info.BlockedReason)
	}
	if !info.LastEventAt.IsZero() {
		rec.Set(pb.FieldLastEventAt, info.LastEventAt.UTC())
	}
	if info.PowerLevels != nil {
		if raw, err := json.Marshal(info.PowerLevels); err == nil {
			var obj any
			if json.Unmarshal(raw, &obj) == nil {
				rec.Set(pb.FieldPowerLevels, obj)
			}
		}
	}
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Str("room_id", string(info.RoomID)).Msg("failed to mirror room")
		return
	}
	b.roomsMu.Lock()
	b.roomIDs[info.RoomID] = rec.Id
	b.roomsMu.Unlock()
}

// loadRoomCache hydrates the in-memory cache from PocketBase so permissions and
// profiles work immediately after a restart, before /sync delivers state.
func (b *Bot) loadRoomCache(ctx context.Context) {
	collection, err := b.app.FindCollectionByNameOrId(pb.CollectionRooms)
	if err != nil {
		return
	}
	records, err := b.app.FindAllRecords(collection)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to load room cache")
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
			RoomID:      roomID,
			Alias:       id.RoomAlias(rec.GetString(pb.FieldAlias)),
			Name:        rec.GetString(pb.FieldName),
			Topic:       rec.GetString(pb.FieldTopic),
			Type:        rec.GetString(pb.FieldRoomType),
			IsDirect:    rec.GetBool(pb.FieldIsDirect),
			Encrypted:   rec.GetBool(pb.FieldEncrypted),
			JoinRule:    event.JoinRule(rec.GetString(pb.FieldJoinRule)),
			Membership:  event.Membership(rec.GetString(pb.FieldMembership)),
			MemberCount: rec.GetInt(pb.FieldMemberCount),
			ParentSpace: id.RoomID(rec.GetString(pb.FieldParentSpace)),
			TombstoneOf: id.RoomID(rec.GetString(pb.FieldTombstoneOf)),
			UpgradedTo:  id.RoomID(rec.GetString(pb.FieldUpgradedTo)),
			JoinSource:  rec.GetString(pb.FieldJoinSource),
			AutoRejoin:  rec.GetBool(pb.FieldAutoRejoin),
			LastEventAt: pb.TimeOf(rec, pb.FieldLastEventAt),
		}
		if raw := rec.Get(pb.FieldPowerLevels); raw != nil {
			if data, err := json.Marshal(raw); err == nil {
				var pl event.PowerLevelsEventContent
				if json.Unmarshal(data, &pl) == nil {
					info.PowerLevels = &pl
				}
			}
		}
		b.rooms[roomID] = info
		b.roomIDs[roomID] = rec.Id
	}
	b.roomsMu.Unlock()

	// Rebuild the room -> space index from the space_children mirror.
	b.rebuildSpaceIndex()
	b.log.Info().Int("rooms", roomCount).Msg("room cache loaded")
}

func appendUniqueRoom(list []id.RoomID, room id.RoomID) []id.RoomID {
	for _, existing := range list {
		if existing == room {
			return list
		}
	}
	return append(list, room)
}

// reconcileJoinedRooms compares the server's joined room list with the mirror.
func (b *Bot) reconcileJoinedRooms(ctx context.Context) {
	resp, err := b.cli.JoinedRooms(ctx)
	if err != nil {
		b.log.Warn().Err(err).Msg("failed to fetch joined rooms")
		return
	}
	joined := make(map[id.RoomID]struct{}, len(resp.JoinedRooms))
	for _, roomID := range resp.JoinedRooms {
		joined[roomID] = struct{}{}
		snap := b.mutateRoom(roomID, func(info *RoomInfo) {
			if info.Membership != event.MembershipJoin {
				info.Membership = event.MembershipJoin
				if info.JoinSource == "" {
					info.JoinSource = "rejoin"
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
		b.log.Info().Str("room_id", string(info.RoomID)).Msg("room marked as left during reconciliation")
		b.maybeRejoin(snap, "missing from /joined_rooms at startup")
	}
}

// upsertUserRecord keeps matrix_users useful for the dashboard without writing
// a row for every membership event of the same user.
func (b *Bot) upsertUserRecord(u MemberUpdate) error {
	fingerprint := string(u.Membership) + "|" + u.DisplayName
	b.usersMu.Lock()
	if b.userSeen[string(u.UserID)] == fingerprint {
		b.usersMu.Unlock()
		return nil
	}
	b.userSeen[string(u.UserID)] = fingerprint
	b.usersMu.Unlock()

	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionUsers,
		"mxid = {:mxid}", map[string]any{"mxid": string(u.UserID)})
	created := false
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionUsers)
		if cerr != nil {
			return cerr
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldMXID, string(u.UserID))
		rec.Set(pb.FieldFirstSeen, pb.Now())
		created = true
	}
	if u.DisplayName != "" || created {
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

// markIntentionalLeave suppresses auto-rejoin after !leave, invite rejection or
// a space leave.
func (b *Bot) markIntentionalLeave(roomID id.RoomID) {
	b.rejoinMu.Lock()
	b.intentionalAt[roomID] = time.Now()
	b.rejoinMu.Unlock()
}

// maybeRejoin re-joins a public or restricted room after an unexpected leave.
// It is rate limited per room and never fights an intentional leave.
func (b *Bot) maybeRejoin(info RoomInfo, reason string) {
	if !info.AutoRejoin || info.UpgradedTo != "" {
		return
	}
	// Only rooms that can be joined without an invite are candidates.
	switch info.JoinRule {
	case event.JoinRulePublic, event.JoinRuleRestricted:
	default:
		return
	}
	b.rejoinMu.Lock()
	if time.Since(b.intentionalAt[info.RoomID]) < 10*time.Minute {
		b.rejoinMu.Unlock()
		return
	}
	if last, ok := b.rejoinAt[info.RoomID]; ok && time.Since(last) < 10*time.Minute {
		b.rejoinMu.Unlock()
		return
	}
	b.rejoinAt[info.RoomID] = time.Now()
	b.rejoinMu.Unlock()

	b.log.Info().Str("room_id", string(info.RoomID)).Str("reason", reason).Msg("rejoining room")
	b.joins.Enqueue(JoinRequest{RoomID: info.RoomID, Source: "rejoin", Reason: reason})
}

// migrateRoomReferences moves jobs, scopes, grants and space links to the
// replacement room after an upgrade. Conflicts (an existing child entry) are
// ignored so the upgrade itself never fails.
func (b *Bot) migrateRoomReferences(oldID, newID id.RoomID) {
	updates := []struct {
		query string
		old   string
	}{
		{"UPDATE bot_jobs SET target_room_id = {:new} WHERE target_room_id = {:old}", string(oldID)},
		{"UPDATE tool_scopes SET scope_id = {:new} WHERE scope_type = 'room' AND scope_id = {:old}", string(oldID)},
		{"UPDATE permission_grants SET scope_id = {:new} WHERE scope_type = 'room' AND scope_id = {:old}", string(oldID)},
		{"UPDATE permission_group_members SET subject_id = {:new} WHERE subject_type = 'room' AND subject_id = {:old}", string(oldID)},
		{"UPDATE bot_outbox SET room_id = {:new} WHERE room_id = {:old} AND status IN ('pending', 'failed', 'sending')", string(oldID)},
		{"UPDATE OR IGNORE space_children SET child_id = {:new} WHERE child_id = {:old}", string(oldID)},
		{"UPDATE OR IGNORE space_children SET space_id = {:new} WHERE space_id = {:old}", string(oldID)},
		{"UPDATE matrix_rooms SET parent_space = {:new} WHERE parent_space = {:old}", string(oldID)},
	}
	for _, u := range updates {
		if _, err := b.app.DB().NewQuery(u.query).
			Bind(dbx.Params{"new": string(newID), "old": u.old}).Execute(); err != nil {
			b.log.Debug().Err(err).Msg("room reference migration step failed")
		}
	}
	b.rebuildSpaceIndex()
	if b.onRoomUpgrade != nil {
		b.onRoomUpgrade()
	}
}
