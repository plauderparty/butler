// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/plauderparty/butler/internal/pb"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// ---------------------------------------------------------------------------
// Target discovery and reconciliation
// ---------------------------------------------------------------------------

func (s *SpaceEnrollment) reconcileTargets(ctx context.Context, enrollment *core.Record) (int, bool, error) {
	root := id.RoomID(enrollment.GetString(pb.FieldSpaceID))
	if root == "" {
		return 0, false, nil
	}
	info, ok := s.bot.roomInfo(root)
	if !ok || info.Membership != event.MembershipJoin || info.Kind() != pb.RoomTypeSpace {
		return 0, false, nil
	}
	maxDepth := s.bot.Settings().SpaceMaxDepth
	if maxDepth <= 0 {
		maxDepth = s.bot.cfg.Matrix.SpaceMaxDepth
	}
	if maxDepth <= 0 {
		maxDepth = 4
	}

	type node struct {
		id    id.RoomID
		depth int
	}
	queue := []node{{id: root}}
	visited := map[id.RoomID]struct{}{root: {}}
	seen := make(map[id.RoomID]struct{})
	changed := false

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.depth >= maxDepth || len(seen) >= enrollmentMaxRooms {
			continue
		}
		children, err := s.directChildren(ctx, current.id)
		if err != nil {
			return len(seen), changed, err
		}
		for _, child := range children {
			if child.RoomID == "" || child.RoomID == root {
				continue
			}
			if len(seen) >= enrollmentMaxRooms {
				break
			}
			seen[child.RoomID] = struct{}{}
			status, detail := s.classifyTarget(ctx, current.id, child.RoomID, child.JoinRule, child.Via)
			created, err := s.upsertTarget(enrollment, child.RoomID, status, detail)
			if err != nil {
				s.log.Debug().Err(err).Str("room_id", string(child.RoomID)).Msg("failed to mirror enrollment target")
				continue
			}
			if created {
				changed = true
				s.log.Debug().Str("space_id", string(root)).Str("room_id", string(child.RoomID)).Str("parent_space_id", string(current.id)).Str("status", status).Msg("enrollment target discovered")
			}
			if status == pb.EnrollTargetNeedsInvite {
				s.log.Debug().Str("space_id", string(root)).Str("room_id", string(child.RoomID)).Msg("enrollment target requires an invite")
			}
			if status == pb.EnrollTargetEligible {
				s.queueTargetMembers(ctx, enrollment, child.RoomID)
			}
			if child.IsSpace && status != pb.EnrollTargetNoParent &&
				status != pb.EnrollTargetNeedsInvite && status != pb.EnrollTargetPendingJoin {
				if _, dup := visited[child.RoomID]; !dup {
					visited[child.RoomID] = struct{}{}
					queue = append(queue, node{id: child.RoomID, depth: current.depth + 1})
				}
			}
		}
	}

	existing, _ := s.bot.app.FindRecordsByFilter(pb.CollectionEnrollTargets,
		"space_id = {:space}", "", 2000, 0, map[string]any{"space": string(root)})
	for _, rec := range existing {
		roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
		if _, still := seen[roomID]; still || rec.GetString(pb.FieldStatus) == pb.EnrollTargetLeft {
			continue
		}
		rec.Set(pb.FieldStatus, pb.EnrollTargetLeft)
		if err := s.bot.app.Save(rec); err == nil {
			changed = true
			s.log.Info().Str("space_id", string(root)).Str("room_id", string(roomID)).Msg("enrollment target left the space tree")
		}
	}
	if _, err := s.bot.app.DB().NewQuery(
		"UPDATE space_enrollments SET last_scan_at = {:at}, last_error = {:err} WHERE space_id = {:space}").
		Bind(dbx.Params{
			"at":    pb.FilterDate(s.now().UTC()),
			"err":   "",
			"space": enrollment.GetString(pb.FieldSpaceID),
		}).Execute(); err != nil {
		return len(seen), changed, err
	}
	return len(seen), changed, nil
}

type discoveryChild struct {
	RoomID   id.RoomID
	IsSpace  bool
	JoinRule event.JoinRule
	Via      []string
}

func (s *SpaceEnrollment) directChildren(ctx context.Context, spaceID id.RoomID) ([]discoveryChild, error) {
	if s.bot.cli != nil {
		depth := 1
		var out []discoveryChild
		from := ""
		failed := false
		for page := 0; page < 50; page++ {
			resp, err := s.bot.cli.Hierarchy(ctx, spaceID, &mautrix.ReqHierarchy{
				Limit: 200, MaxDepth: &depth, From: from,
			})
			if err != nil {
				failed = true
				break
			}
			for _, child := range resp.Rooms {
				via, _, _ := childMeta(child, spaceID)
				out = append(out, discoveryChild{
					RoomID: child.RoomID, IsSpace: child.RoomType == event.RoomTypeSpace,
					JoinRule: child.JoinRule, Via: via,
				})
			}
			from = resp.NextBatch
			if from == "" {
				break
			}
		}
		if !failed {
			return out, nil
		}
		// A connection failure falls back to the already mirrored child graph
		// so a restart does not discard known work.
	}

	records, err := s.bot.app.FindRecordsByFilter(pb.CollectionSpaceChildren,
		"space_id = {:space}", "", 1000, 0, map[string]any{"space": string(spaceID)})
	if err != nil {
		return nil, err
	}
	out := make([]discoveryChild, 0, len(records))
	for _, rec := range records {
		roomID := id.RoomID(rec.GetString(pb.FieldChildID))
		info, _ := s.bot.roomInfo(roomID)
		out = append(out, discoveryChild{
			RoomID: roomID, IsSpace: rec.GetString(pb.FieldChildType) == pb.RoomTypeSpace,
			JoinRule: info.JoinRule,
		})
	}
	return out, nil
}

func (s *SpaceEnrollment) classifyTarget(ctx context.Context, parent, roomID id.RoomID, discoveredRule event.JoinRule, via []string) (string, string) {
	info, known := s.bot.roomInfo(roomID)
	if !known || info.Membership != event.MembershipJoin {
		rule := discoveredRule
		if known && info.JoinRule != "" {
			rule = info.JoinRule
		}
		joinable := rule == event.JoinRulePublic || rule == event.JoinRuleRestricted
		if joinable && s.bot.Settings().SpaceAutoJoin && (!known || info.Membership != event.MembershipBan) {
			s.bot.joins.Enqueue(JoinRequest{
				RoomID: roomID, Source: "space", ParentSpace: parent,
				Via: via, Reason: "space enrollment hierarchy",
			})
			return pb.EnrollTargetPendingJoin, "join queued"
		}
		return pb.EnrollTargetNeedsInvite, "bot is not joined"
	}
	if !s.hasReciprocalParent(ctx, roomID, parent) {
		return pb.EnrollTargetNoParent, "missing reciprocal m.space.parent"
	}
	if !s.bot.canForceJoin(info) {
		return pb.EnrollTargetNoPerm, "bot lacks invite permission"
	}
	return pb.EnrollTargetEligible, ""
}

func (s *SpaceEnrollment) hasReciprocalParent(ctx context.Context, child, parent id.RoomID) bool {
	key := spaceParentKey{child: child, parent: parent}
	s.parentMu.Lock()
	cached := s.parentSeen[key]
	s.parentMu.Unlock()
	if cached {
		return true
	}
	valid := false
	if s.bot.cli != nil {
		var content event.SpaceParentEventContent
		if err := s.bot.cli.StateEvent(ctx, child, event.StateSpaceParent, string(parent), &content); err == nil {
			valid = len(content.Via) > 0
		}
	} else if info, found := s.bot.roomInfo(child); found {
		valid = info.ParentSpace == parent
	}
	if valid {
		s.parentMu.Lock()
		s.parentSeen[key] = true
		s.parentMu.Unlock()
	}
	return valid
}

// InvalidateSpaceParent clears the reciprocal-parent cache for one edge. It is
// called when the bot observes an m.space.parent state event, including removal.
func (s *SpaceEnrollment) InvalidateSpaceParent(child, parent id.RoomID) {
	if s == nil {
		return
	}
	s.parentMu.Lock()
	delete(s.parentSeen, spaceParentKey{child: child, parent: parent})
	s.parentMu.Unlock()
}

// canForceJoin is the single eligibility rule for adding members to a joined
// target. Public/restricted rooms already admit members; invite-only and knock
// rooms additionally require Butler to hold the room's invite power.
func (b *Bot) canForceJoin(info RoomInfo) bool {
	if info.Membership != event.MembershipJoin {
		return false
	}
	if info.JoinRule != "" && info.JoinRule != event.JoinRuleInvite && info.JoinRule != event.JoinRuleKnock {
		return true
	}
	if info.PowerLevels == nil {
		return false
	}
	return info.ActorPowerLevel(b.UserID()) >= info.PowerLevels.Invite()
}

func (s *SpaceEnrollment) upsertTarget(enrollment *core.Record, roomID id.RoomID, status, detail string) (bool, error) {
	spaceID := enrollment.GetString(pb.FieldSpaceID)
	rec, err := s.bot.app.FindFirstRecordByFilter(pb.CollectionEnrollTargets,
		"space_id = {:space} && room_id = {:room}",
		map[string]any{"space": spaceID, "room": string(roomID)})
	created := false
	if err != nil {
		collection, cerr := s.bot.app.FindCollectionByNameOrId(pb.CollectionEnrollTargets)
		if cerr != nil {
			return false, cerr
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldSpaceID, spaceID)
		rec.Set(pb.FieldRoomID, string(roomID))
		rec.Set(pb.FieldStatus, status)
		created = true
	}
	rec.Set(pb.FieldStatus, status)
	rec.Set(pb.FieldLastError, detail)
	if err := s.bot.app.Save(rec); err != nil {
		return false, err
	}
	return created, nil
}
