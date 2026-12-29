// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicdirectory implements the opt-in public frontend provider.
// Public top-level Spaces and their publicly joinable contents are listed
// automatically. Owners can explicitly list private Spaces and channels, and
// can explicitly unlist anything.
package publicdirectory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/publicsite"
	"github.com/plauderparty/butler/internal/spaces"
)

const Key = "directory"

type Feature struct {
	host *feature.Host
	site *publicsite.Service
}

func New(site *publicsite.Service) *Feature { return &Feature{site: site} }

func (f *Feature) Manifest() feature.Manifest {
	return feature.Manifest{
		Key:         Key,
		Name:        "Public Space directory",
		Description: "Publish top-level Spaces and their listed channels with activity and call presence.",
		Role:        access.Owner,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	if err := host.Command(feature.CommandSpec{
		Name: "list", Usage: "!butler directory list [--space <id|alias> | --room <id|alias>]", Summary: "List a non-public Space or channel; public entries are listed automatically",
		Handler: f.cmdList,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "unlist", Usage: "!butler directory unlist [--space <id|alias> | --room <id|alias>]", Summary: "Hide a Space or channel even when it is public",
		Handler: f.cmdUnlist,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "status", Usage: "!butler directory status [--space <id|alias> | --room <id|alias>]", Summary: "Show whether an entry is automatically, explicitly or not listed",
		Handler: f.cmdStatus,
	}); err != nil {
		return err
	}
	host.Subscribe(events.Subscription{
		Name:    Key,
		Kinds:   events.RoomChangeKinds(),
		Handler: func(context.Context, events.Event) error { f.site.Trigger(); return nil },
	})
	host.Bot().OnReady(func(context.Context) error { f.site.Trigger(); return nil })
	return nil
}

func (f *Feature) requireEnabled() error {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return errors.New("public directory is disabled on this server (PUBLIC_DIRECTORY_ENABLED=false)")
	}
	return nil
}

func (f *Feature) cmdList(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.requireEnabled(); err != nil {
		return feature.Response{}, err
	}
	if c.Target.Kind == spaces.KindSpace {
		if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
			return feature.Response{}, err
		}
		f.site.Trigger()
		return feature.Response{Text: fmt.Sprintf("Space %s is allowed in the public directory. Public top-level Spaces and their public contents are listed automatically; unlist overrides this.", c.Target.ID)}, nil
	}
	root, ok, err := f.listedCommunityFor(c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	if !ok {
		return feature.Response{}, errors.New("this channel is not in a listed top-level community")
	}
	cfg := map[string]any{"space_id": string(root)}
	if err := f.host.SetEnabled(spaces.KindRoom, c.Target.ID, true, cfg, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Channel %s is allowed in the public directory for community %s. Public channels are listed automatically; unlist overrides this.", c.Target.ID, root)}, nil
}

func (f *Feature) cmdUnlist(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.requireEnabled(); err != nil {
		return feature.Response{}, err
	}
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("%s is hidden from the public directory, even if it is public.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return feature.Response{}, err
	}
	public := newJoinRuleCache(f.host.Bot()).isPublicRoom(c.Target.ID)
	st, explicit := settings.get(c.Target.Kind, c.Target.ID)
	state := "not listed"
	switch {
	case explicit && !st.Enabled:
		state = "explicitly unlisted"
	case explicit && st.Enabled:
		state = "explicitly listed"
	case public:
		state = "listed automatically (public)"
	}
	kind := "Channel"
	position := ""
	if c.Target.Kind == spaces.KindSpace {
		kind = "Space"
		if len(f.host.Spaces().VerifiedParents(c.Target.ID)) == 0 {
			position = ", top-level community"
		} else {
			position = ", nested sub-Space"
		}
	}
	return feature.Response{Text: fmt.Sprintf("%s %s%s\nDirectory state: %s\nServer-wide switch: %t", kind, c.Target.ID, position, state, f.host.Bot().Settings().DirectoryEnabled)}, nil
}

// listedCommunityFor returns the first published top-level Space containing a
// channel through verified parent links. The channel's manual listing is
// scoped to that community so it cannot leak into another community.
func (f *Feature) listedCommunityFor(roomID id.RoomID) (id.RoomID, bool, error) {
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return "", false, err
	}
	rules := newJoinRuleCache(f.host.Bot())
	roots := f.topLevelRoots(roomID)
	sort.Slice(roots, func(i, j int) bool { return roots[i] < roots[j] })
	for _, root := range roots {
		info, ok := f.host.Bot().RoomInfo(root)
		if !ok || !info.IsSpace() || !f.host.Bot().RoomMetadataFresh(root) {
			continue
		}
		decision, err := settings.decide(spaces.KindSpace, root, root, rules.isPublicRoom(root))
		if err != nil {
			return "", false, err
		}
		if decision.Listed {
			return root, true, nil
		}
	}
	return "", false, nil
}

func (f *Feature) topLevelRoots(roomID id.RoomID) []id.RoomID {
	out := make([]id.RoomID, 0, 1)
	seen := make(map[id.RoomID]struct{})
	var walk func(id.RoomID)
	walk = func(current id.RoomID) {
		if _, exists := seen[current]; exists {
			return
		}
		seen[current] = struct{}{}
		parents := f.host.Spaces().VerifiedParents(current)
		if len(parents) == 0 {
			info, ok := f.host.Bot().RoomInfo(current)
			if ok && info.IsSpace() {
				out = append(out, current)
			}
			return
		}
		for _, parent := range parents {
			walk(parent)
		}
	}
	walk(roomID)
	return out
}

// Build implements publicsite.Provider.
func (f *Feature) Build(ctx context.Context) (*publicsite.Snapshot, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return nil, errors.New("public directory is disabled")
	}
	if !f.host.Bot().Ready() {
		return nil, publicsite.ErrWaitingForMatrix
	}
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return nil, err
	}
	build := &directoryBuild{
		f: f, ctx: ctx, settings: settings, rules: newJoinRuleCache(f.host.Bot()),
		users: make(map[*publicsite.Entry][]id.UserID),
		now:   time.Now(),
	}
	snap := &publicsite.Snapshot{Communities: make([]*publicsite.Entry, 0)}
	roomIDs := f.host.Bot().RoomIDs()
	sort.Slice(roomIDs, func(i, j int) bool { return roomIDs[i] < roomIDs[j] })
	for _, roomID := range roomIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, ok := f.host.Bot().RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() || info.OwnerKicked || !f.host.Bot().RoomMetadataFresh(roomID) {
			continue
		}
		// A community must be top-level in the verified Matrix hierarchy,
		// independent of whether its parent is itself listed.
		if len(f.host.Spaces().VerifiedParents(roomID)) > 0 {
			continue
		}
		public := build.rules.isPublic(roomID, spaces.JoinRuleStateFromRoomInfo(info))
		decision, err := build.settings.decide(spaces.KindSpace, roomID, roomID, public)
		if err != nil {
			return nil, err
		}
		if !decision.Listed {
			continue
		}
		build.rootID = roomID
		build.users = make(map[*publicsite.Entry][]id.UserID)
		seen := make(map[id.RoomID]bool)
		entry := build.entryFromInfo(info)
		entry.Listed = true
		entry.Public = public
		entry.Manual = decision.Manual
		if err := build.appendChildren(roomID, entry, seen, 0); err != nil {
			return nil, err
		}
		entry.ActivePeople = build.uniqueUsers(entry)
		snap.Communities = append(snap.Communities, entry)
	}
	snap.NextExpiry = build.nextExpiry
	return snap, nil
}

type directoryBuild struct {
	f          *Feature
	ctx        context.Context
	settings   *listingSettings
	rules      *joinRuleCache
	users      map[*publicsite.Entry][]id.UserID
	rootID     id.RoomID
	now        time.Time
	nextExpiry time.Time
}

func (f *Feature) maxSpaceDepth() int {
	depth := f.host.Bot().Settings().SpaceMaxDepth
	if depth <= 0 {
		depth = f.host.Bot().Config().Matrix.SpaceMaxDepth
	}
	if depth <= 0 {
		depth = 12
	}
	return depth
}

func (d *directoryBuild) appendChildren(parentID id.RoomID, parent *publicsite.Entry, seen map[id.RoomID]bool, depth int) error {
	if depth > d.f.maxSpaceDepth() {
		return nil
	}
	if err := d.ctx.Err(); err != nil {
		return err
	}
	nodes := d.f.host.Spaces().Tree(d.ctx, spaces.Target{Kind: spaces.KindSpace, ID: parentID})
	if err := d.ctx.Err(); err != nil {
		return err
	}
	byParent := make(map[id.RoomID][]spaces.Node)
	known := make(map[id.RoomID]bool)
	for _, node := range nodes {
		if node.RoomID == parentID {
			continue
		}
		if node.Joined {
			known[node.RoomID] = true
		}
		if node.ParentID != "" {
			byParent[node.ParentID] = append(byParent[node.ParentID], node)
		}
	}
	if err := d.appendVerifiedChildren(parentID, parent, byParent, seen, depth); err != nil {
		return err
	}
	// Children of a joined Space may not be joined by Butler. Discover them
	// through the standard hierarchy endpoint and list publicly joinable or
	// explicitly listed metadata.
	return d.appendHierarchyChildren(parentID, parent, known, seen, depth)
}

// addChild applies explicit overrides and public-joinability rules, then
// appends one listed child to its parent. It returns nil when the room is
// hidden.
func (d *directoryBuild) addChild(parentID id.RoomID, parent *publicsite.Entry, info matrix.RoomInfo, state spaces.JoinRuleState, verified bool, seen map[id.RoomID]bool) (*publicsite.Entry, error) {
	public := d.rules.isPublic(info.RoomID, state)
	kind := spaces.KindRoom
	if info.IsSpace() {
		kind = spaces.KindSpace
	}
	decision, err := d.settings.decide(kind, info.RoomID, d.rootID, public)
	if err != nil {
		return nil, err
	}
	if !decision.Listed {
		return nil, nil
	}
	// Publicly joinable rooms are public metadata even without a reciprocal
	// parent link. Manual listings require verification so an unrelated Space
	// cannot expose a private room.
	if !verified && (decision.Manual || !public) {
		return nil, nil
	}
	seen[info.RoomID] = true
	entry := d.entryFromInfo(info)
	entry.Listed = true
	entry.Public = public
	entry.Manual = decision.Manual
	entry.ParentID = parentID
	parent.Children = append(parent.Children, entry)
	return entry, nil
}

func (d *directoryBuild) appendVerifiedChildren(parentID id.RoomID, parent *publicsite.Entry, byParent map[id.RoomID][]spaces.Node, seen map[id.RoomID]bool, depth int) error {
	children := byParent[parentID]
	sort.Slice(children, func(i, j int) bool { return children[i].RoomID < children[j].RoomID })
	for _, node := range children {
		if !node.Joined || seen[node.RoomID] {
			continue
		}
		entry, err := d.addChild(parentID, parent, node.Info, spaces.JoinRuleStateFromRoomInfo(node.Info), node.Verified, seen)
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		if node.Kind == spaces.KindSpace {
			if err := d.appendChildren(node.RoomID, entry, seen, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *directoryBuild) appendHierarchyChildren(parentID id.RoomID, parent *publicsite.Entry, known map[id.RoomID]bool, seen map[id.RoomID]bool, depth int) error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	cli := d.f.host.Bot().Client()
	if cli == nil || depth > d.f.maxSpaceDepth() {
		return nil
	}
	depthLimit := 1
	from := ""
	var rooms []*mautrix.ChildRoomsChunk
	for page := 0; page < 20; page++ {
		if err := d.ctx.Err(); err != nil {
			return err
		}
		resp, err := cli.Hierarchy(d.ctx, parentID, &mautrix.ReqHierarchy{Limit: 200, MaxDepth: &depthLimit, From: from})
		if err != nil || resp == nil {
			if ctxErr := d.ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			// The optional hierarchy endpoint is best-effort; joined verified
			// children are already included above.
			return nil
		}
		for _, chunk := range resp.Rooms {
			if chunk == nil || chunk.RoomID == "" || chunk.RoomID == parentID {
				continue
			}
			rooms = append(rooms, chunk)
		}
		from = resp.NextBatch
		if from == "" {
			break
		}
	}
	// Register every chunk before evaluating rules so a restricted room can
	// resolve an allowed public Space returned on the same or a later page.
	for _, chunk := range rooms {
		d.rules.remember(chunk.RoomID, hierarchyJoinRuleState(chunk))
	}
	for _, chunk := range rooms {
		if known[chunk.RoomID] || seen[chunk.RoomID] {
			continue
		}
		state := hierarchyJoinRuleState(chunk)
		info := matrix.RoomInfo{
			RoomID: chunk.RoomID, Name: chunk.Name, Topic: chunk.Topic,
			JoinRules: state.Join.Clone(), MemberCount: chunk.NumJoinedMembers, Type: pb.RoomTypeRoom,
		}
		if chunk.CanonicalAlias != "" {
			info.Aliases = []id.RoomAlias{id.RoomAlias(chunk.CanonicalAlias)}
		}
		if state.IsSpace {
			info.Type = pb.RoomTypeSpace
		}
		entry, err := d.addChild(parentID, parent, info, state, d.f.isVerifiedParent(parentID, chunk.RoomID), seen)
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		if state.IsSpace {
			if err := d.appendHierarchyChildren(entry.RoomID, entry, nil, seen, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func hierarchyJoinRuleState(chunk *mautrix.ChildRoomsChunk) spaces.JoinRuleState {
	if chunk == nil {
		return spaces.JoinRuleState{}
	}
	return spaces.JoinRuleState{
		Join:    matrix.JoinRules{Rule: chunk.JoinRule, Allows: uniqueRoomIDs(chunk.AllowedRoomIDs)},
		IsSpace: chunk.RoomType == event.RoomTypeSpace,
	}
}

func (f *Feature) isVerifiedParent(parentID, roomID id.RoomID) bool {
	for _, verified := range f.host.Spaces().VerifiedParents(roomID) {
		if verified == parentID {
			return true
		}
	}
	return false
}

func uniqueRoomIDs(ids []id.RoomID) []id.RoomID {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[id.RoomID]struct{}, len(ids))
	out := make([]id.RoomID, 0, len(ids))
	for _, roomID := range ids {
		if roomID == "" {
			continue
		}
		if _, ok := seen[roomID]; ok {
			continue
		}
		seen[roomID] = struct{}{}
		out = append(out, roomID)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (d *directoryBuild) entryFromInfo(info matrix.RoomInfo) *publicsite.Entry {
	entry := &publicsite.Entry{
		RoomID: info.RoomID, Aliases: append([]id.RoomAlias(nil), info.Aliases...), Name: info.DisplayName(), Topic: info.Topic,
		Kind: info.Kind(), MemberCount: info.MemberCount,
	}
	type activeParticipant struct {
		name      string
		userID    id.UserID
		expiresAt time.Time
	}
	active := d.f.host.Bot().ActiveCallMembers(info.RoomID, d.now)
	participants := make([]activeParticipant, 0, len(active))
	userIDs := make([]id.UserID, 0, len(active))
	for userID, presence := range active {
		member, ok := d.f.host.Bot().Member(info.RoomID, userID)
		if !ok || member.Membership != event.MembershipJoin {
			continue
		}
		if d.nextExpiry.IsZero() || presence.ExpiresAt.Before(d.nextExpiry) {
			d.nextExpiry = presence.ExpiresAt
		}
		participants = append(participants, activeParticipant{
			name: strings.TrimSpace(member.DisplayName), userID: userID, expiresAt: presence.ExpiresAt,
		})
		userIDs = append(userIDs, userID)
	}
	sort.Slice(participants, func(i, j int) bool {
		a, b := strings.ToLower(participants[i].name), strings.ToLower(participants[j].name)
		if a != b {
			return a < b
		}
		if participants[i].name != participants[j].name {
			return participants[i].name < participants[j].name
		}
		return participants[i].userID < participants[j].userID
	})
	entry.Participants = make([]publicsite.Participant, 0, len(participants))
	for _, participant := range participants {
		entry.Participants = append(entry.Participants, publicsite.Participant{Name: participant.name})
	}
	d.users[entry] = userIDs
	return entry
}

func (d *directoryBuild) uniqueUsers(root *publicsite.Entry) int {
	seenEntries := make(map[*publicsite.Entry]bool)
	users := make(map[id.UserID]struct{})
	var walk func(*publicsite.Entry)
	walk = func(entry *publicsite.Entry) {
		if entry == nil || seenEntries[entry] {
			return
		}
		seenEntries[entry] = true
		for _, userID := range d.users[entry] {
			users[userID] = struct{}{}
		}
		for _, child := range entry.Children {
			walk(child)
		}
	}
	walk(root)
	return len(users)
}
