// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"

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

type targetOutcome struct {
	child  discoveryChild
	parent id.RoomID
	status string
	detail string
}

func targetStatusRank(status string) int {
	switch status {
	case pb.EnrollTargetEligible:
		return 4
	case pb.EnrollTargetNoPerm:
		return 3
	case pb.EnrollTargetPendingJoin:
		return 2
	case pb.EnrollTargetNeedsInvite:
		return 1
	default:
		return 0
	}
}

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
	walkQueued := map[id.RoomID]struct{}{}
	seen := make(map[id.RoomID]struct{})
	outcomes := make(map[id.RoomID]*targetOutcome)
	changed := false
	complete := true

	for len(queue) > 0 {
		if len(seen) >= enrollmentMaxRooms {
			complete = false
			break
		}
		current := queue[0]
		queue = queue[1:]
		if current.depth >= maxDepth {
			complete = false
			continue
		}
		children, childrenComplete, err := s.directChildren(ctx, current.id)
		if err != nil {
			return len(seen), changed, err
		}
		if !childrenComplete {
			complete = false
		}
		for _, child := range children {
			if child.RoomID == "" || child.RoomID == root {
				continue
			}
			if len(seen) >= enrollmentMaxRooms {
				complete = false
				break
			}
			seen[child.RoomID] = struct{}{}
			status, detail := s.evaluateTarget(ctx, current.id, child.RoomID, child.JoinRule)
			prev, exists := outcomes[child.RoomID]
			if !exists || targetStatusRank(status) > targetStatusRank(prev.status) {
				outcomes[child.RoomID] = &targetOutcome{
					child:  child,
					parent: current.id,
					status: status,
					detail: detail,
				}
			}
			if child.IsSpace {
				if _, queued := walkQueued[child.RoomID]; !queued {
					childInfo, known := s.bot.roomInfo(child.RoomID)
					if known && childInfo.Membership == event.MembershipJoin &&
						s.hasReciprocalParent(ctx, child.RoomID, current.id) {
						walkQueued[child.RoomID] = struct{}{}
						if _, dup := visited[child.RoomID]; !dup {
							visited[child.RoomID] = struct{}{}
							queue = append(queue, node{id: child.RoomID, depth: current.depth + 1})
						}
					}
				}
			}
		}
	}

	for roomID, outcome := range outcomes {
		created, err := s.upsertTarget(enrollment, roomID, outcome.status, outcome.detail)
		if err != nil {
			s.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to mirror enrollment target")
			continue
		}
		if created {
			changed = true
			s.log.Debug().
				Str("space_id", string(root)).
				Str("room_id", string(roomID)).
				Str("parent_space_id", string(outcome.parent)).
				Str("status", outcome.status).
				Msg("enrollment target discovered")
		}
		switch outcome.status {
		case pb.EnrollTargetNeedsInvite:
			s.log.Debug().Str("space_id", string(root)).Str("room_id", string(roomID)).Msg("enrollment target requires an invite")
		case pb.EnrollTargetEligible:
			s.queueTargetMembers(ctx, enrollment, roomID)
		case pb.EnrollTargetPendingJoin:
			s.bot.joins.Enqueue(JoinRequest{
				RoomID:      roomID,
				Source:      "space",
				ParentSpace: outcome.parent,
				Via:         append([]string(nil), outcome.child.Via...),
				Reason:      "space enrollment hierarchy",
			})
		}
	}

	if complete {
		existing, err := findAllByFilter(s.bot.app, pb.CollectionEnrollTargets,
			"space_id = {:space}", "room_id", map[string]any{"space": string(root)})
		if err != nil {
			return len(seen), changed, err
		}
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
	}

	scanNote := ""
	if !complete {
		scanNote = "target discovery was truncated; stale targets were retained"
		s.log.Warn().Str("space_id", string(root)).Msg(scanNote)
	}
	if _, err := s.bot.app.DB().NewQuery(
		"UPDATE space_enrollments SET last_scan_at = {:at}, last_error = {:err} WHERE space_id = {:space}").
		Bind(dbx.Params{
			"at":    pb.FilterDate(s.now().UTC()),
			"err":   scanNote,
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

func (s *SpaceEnrollment) directChildren(ctx context.Context, spaceID id.RoomID) (children []discoveryChild, complete bool, err error) {
	if cli := s.bot.Client(); cli != nil {
		depth := 1
		from := ""
		seenTokens := make(map[string]struct{})
		failed := false
		complete = true
		for {
			resp, reqErr := cli.Hierarchy(ctx, spaceID, &mautrix.ReqHierarchy{
				Limit: 200, MaxDepth: &depth, From: from,
			})
			if reqErr != nil {
				failed = true
				complete = false
				break
			}
			for _, child := range resp.Rooms {
				via, _, _ := childMeta(child, spaceID)
				children = append(children, discoveryChild{
					RoomID: child.RoomID, IsSpace: child.RoomType == event.RoomTypeSpace,
					JoinRule: child.JoinRule, Via: via,
				})
			}
			from = resp.NextBatch
			if from == "" {
				break
			}
			if _, seen := seenTokens[from]; seen {
				complete = false
				break
			}
			seenTokens[from] = struct{}{}
		}
		if !failed {
			return children, complete, nil
		}
		// A connection failure falls back to the already mirrored child graph
		// so a restart does not discard known work.
		children = nil
	}

	records, dbErr := findAllByFilter(s.bot.app, pb.CollectionSpaceChildren,
		"space_id = {:space}", "child_id", map[string]any{"space": string(spaceID)})
	if dbErr != nil {
		return nil, false, dbErr
	}
	children = make([]discoveryChild, 0, len(records))
	for _, rec := range records {
		roomID := id.RoomID(rec.GetString(pb.FieldChildID))
		info, _ := s.bot.roomInfo(roomID)
		var via []string
		if raw := rec.Get(pb.FieldVia); raw != nil {
			if data, marshalErr := json.Marshal(raw); marshalErr == nil {
				_ = json.Unmarshal(data, &via)
			}
		}
		children = append(children, discoveryChild{
			RoomID: roomID, IsSpace: rec.GetString(pb.FieldChildType) == pb.RoomTypeSpace,
			JoinRule: info.JoinRule, Via: via,
		})
	}
	return children, false, nil
}

func (s *SpaceEnrollment) classifyTarget(ctx context.Context, parent, roomID id.RoomID, discoveredRule event.JoinRule, _ []string) (string, string) {
	return s.evaluateTarget(ctx, parent, roomID, discoveredRule)
}

func (s *SpaceEnrollment) evaluateTarget(ctx context.Context, parent, roomID id.RoomID, discoveredRule event.JoinRule) (string, string) {
	info, known := s.bot.roomInfo(roomID)
	if !known || info.Membership != event.MembershipJoin {
		rule := discoveredRule
		if known && info.JoinRule != "" {
			rule = info.JoinRule
		}
		joinable := rule == event.JoinRulePublic || rule == event.JoinRuleRestricted
		if joinable && s.bot.Settings().SpaceAutoJoin && (!known || info.Membership != event.MembershipBan) {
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
	if cli := s.bot.Client(); cli != nil {
		var content event.SpaceParentEventContent
		if err := cli.StateEvent(ctx, child, event.StateSpaceParent, string(parent), &content); err == nil {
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
// target. Only public rooms admit arbitrary members; invite-only, knock,
// restricted, private and unknown join rules require Butler to hold the room's
// invite power so target-room administrators retain authority.
func (b *Bot) canForceJoin(info RoomInfo) bool {
	if info.Membership != event.MembershipJoin {
		return false
	}
	if info.JoinRule == event.JoinRulePublic {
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
