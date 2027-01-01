// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicdirectory implements the opt-in public frontend provider.
// Top-level Spaces and standalone rooms stay unlisted until an owner lists
// them in Butler's direct chat; listed communities expose public children
// unless explicitly unlisted.
package publicdirectory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/plaintext"
	"github.com/plauderparty/butler/internal/publicsite"
)

const Key = "directory"

type Feature struct {
	host *framework.Host
	site *publicsite.Service
}

func New(site *publicsite.Service) *Feature { return &Feature{site: site} }

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Public Space directory",
		Description: "Publish top-level Spaces and their listed channels with activity and call presence.",
		Role:        framework.Owner,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	for _, group := range []framework.CommandGroupSpec{
		{Path: []string{"directory"}, Summary: "Public directory", Order: 40},
		{Path: []string{"directory", "entry"}, Summary: "Public directory entries", Order: 10},
	} {
		if err := host.CommandGroup(group); err != nil {
			return err
		}
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"directory", "entry"}, Order: 10,
		Name:       "list",
		DirectOnly: true, Summary: "List a non-public Space or channel; public entries are listed automatically",
		Confirm: "list {target} in the public directory",
		Effect:  framework.EffectChange, Access: &framework.AccessRule{Role: framework.Owner, RoomLocal: true},
		Preflight:  f.preflightList,
		Applicable: f.listApplicable,
		Model: &framework.ModelHint{
			Name: "directory_publish", Description: "Publish a non-public Space or room in the public website directory.",
			Examples: []string{"publish this Space in the directory", "list this room publicly"},
		},
		Handler: f.cmdList,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"directory", "entry"}, Order: 20,
		Name:       "unlist",
		DirectOnly: true, Summary: "Hide a Space or channel even when it is public",
		Confirm: "hide {target} from the public directory",
		Effect:  framework.EffectChange, Access: &framework.AccessRule{Role: framework.Owner, RoomLocal: true},
		Preflight:  f.preflightUnlist,
		Applicable: f.unlistApplicable,
		Model: &framework.ModelHint{
			Name: "directory_hide", Description: "Hide a Space or room from the public website directory, even if it would be public automatically.",
			Examples: []string{"hide this Space from the directory", "unlist this room"},
		},
		Handler: f.cmdUnlist,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"directory", "entry"}, Order: 30,
		Name:       "status",
		DirectOnly: true, HiddenFromChat: true, Summary: "Show whether an entry is automatically, explicitly or not listed",
		Effect: framework.EffectReadOnly, Access: &framework.AccessRule{Role: framework.Owner, RoomLocal: true},
		Model:   &framework.ModelHint{Name: "directory_status", Description: "Show public directory status"},
		Handler: f.cmdStatus,
	}); err != nil {
		return err
	}
	host.Subscribe(framework.Subscription{
		Name:    Key,
		Kinds:   framework.PresentationKinds(),
		Handler: func(context.Context, framework.Event) error { f.site.Trigger(); return nil },
	})
	host.OnReady(func(context.Context) error { f.site.Trigger(); return nil })
	return nil
}

func (f *Feature) requireEnabled() error {
	if !f.host.DirectoryEnabled() {
		return errors.New("public directory is disabled on this server (PUBLIC_DIRECTORY_ENABLED=false)")
	}
	return nil
}

func (f *Feature) currentlyListed(target framework.Target) (bool, error) {
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return false, err
	}
	return f.listedWithSettings(settings, target)
}

func (f *Feature) listedWithSettings(settings *listingSettings, target framework.Target) (bool, error) {
	topLevel := len(f.host.Spaces().Parents(target.ID)) == 0
	var rootID id.RoomID
	if target.Kind == framework.KindSpace {
		rootID = target.ID
	} else if !topLevel {
		if roots := f.topLevelRoots(target.ID); len(roots) > 0 {
			rootID = roots[0]
		}
	}
	public := newJoinRuleCache(f.host.Rooms()).isPublicRoom(target.ID)
	return settings.listed(target.Kind, target.ID, rootID, public, topLevel)
}

func (f *Feature) listApplicable(_ context.Context, c *framework.CommandContext) bool {
	if c == nil || !f.host.DirectoryEnabled() {
		return false
	}
	listed, err := f.currentlyListed(c.Target)
	return err == nil && !listed
}

func (f *Feature) unlistApplicable(_ context.Context, c *framework.CommandContext) bool {
	if c == nil || !f.host.DirectoryEnabled() {
		return false
	}
	listed, err := f.currentlyListed(c.Target)
	return err == nil && listed
}

func (f *Feature) preflightList(ctx context.Context, c *framework.CommandContext) error {
	if err := f.requireEnabled(); err != nil {
		return err
	}
	if c.Target.Kind == framework.KindRoom && len(f.host.Spaces().Parents(c.Target.ID)) > 0 {
		_, ok, err := f.listedCommunityFor(c.Target.ID)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("this channel is not in a listed top-level community")
		}
	}
	return nil
}

func (f *Feature) preflightUnlist(_ context.Context, c *framework.CommandContext) error {
	if err := f.requireEnabled(); err != nil {
		return err
	}
	if c == nil || c.Target.ID == "" {
		return errors.New("a target is required")
	}
	return nil
}

func (f *Feature) cmdList(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.requireEnabled(); err != nil {
		return framework.Response{}, err
	}
	if err := f.preflightList(ctx, c); err != nil {
		return framework.Response{}, err
	}
	label := f.host.TargetLabel(c.Target)
	if st, ok, err := f.host.Setting(c.Target.Kind, c.Target.ID); err == nil && ok && st.Enabled {
		return framework.Response{Text: fmt.Sprintf("%s is already explicitly listed in the public directory.", label)}, nil
	}
	if c.Target.Kind == framework.KindSpace {
		if err := f.host.SetEnabled(framework.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
			return framework.Response{}, err
		}
		f.site.Trigger()
		return framework.Response{Text: fmt.Sprintf("Space %s is allowed in the public directory. Public top-level Spaces and their public contents are listed automatically; unlist overrides this.", label)}, nil
	}
	// A top-level room is listed independently; a room inside a Space is
	// listed inside its published top-level community.
	if len(f.host.Spaces().Parents(c.Target.ID)) == 0 {
		if err := f.host.SetEnabled(framework.KindRoom, c.Target.ID, true, map[string]any{}, c.Actor); err != nil {
			return framework.Response{}, err
		}
		f.site.Trigger()
		return framework.Response{Text: fmt.Sprintf("Room %s is allowed in the public directory as a standalone room. Public rooms are listed automatically; unlist overrides this.", label)}, nil
	}
	root, ok, err := f.listedCommunityFor(c.Target.ID)
	if err != nil {
		return framework.Response{}, err
	}
	if !ok {
		return framework.Response{}, errors.New("this channel is not in a listed top-level community")
	}
	cfg := map[string]any{"space_id": string(root)}
	if err := f.host.SetEnabled(framework.KindRoom, c.Target.ID, true, cfg, c.Actor); err != nil {
		return framework.Response{}, err
	}
	f.site.Trigger()
	return framework.Response{Text: fmt.Sprintf("Channel %s is allowed in the public directory for community %s. Public channels are listed automatically; unlist overrides this.", label, f.host.Label(framework.KindSpace, root))}, nil
}

func (f *Feature) cmdUnlist(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	if err := f.requireEnabled(); err != nil {
		return framework.Response{}, err
	}
	listed, err := f.currentlyListed(c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	if !listed {
		return framework.Response{Text: fmt.Sprintf("%s is not listed in the public directory.", f.host.TargetLabel(c.Target))}, nil
	}
	if err := f.host.SetEnabled(c.Target.Kind, c.Target.ID, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	f.site.Trigger()
	return framework.Response{Text: fmt.Sprintf("%s is hidden from the public directory, even if it is public.", f.host.TargetLabel(c.Target))}, nil
}

func (f *Feature) cmdStatus(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return framework.Response{}, err
	}
	st, explicit := settings.get(c.Target.Kind, c.Target.ID)
	listed, err := f.listedWithSettings(settings, c.Target)
	if err != nil {
		return framework.Response{}, err
	}
	state := "not listed (owner opt-in required)"
	switch {
	case explicit && !st.Enabled:
		state = "explicitly unlisted"
	case explicit && st.Enabled:
		state = "explicitly listed"
	case listed:
		state = "listed automatically (public)"
	}
	kind := "Room"
	position := ""
	if c.Target.Kind == framework.KindSpace {
		kind = "Space"
		if len(f.host.Spaces().Parents(c.Target.ID)) == 0 {
			position = " (top-level community)"
		} else {
			position = " (nested sub-Space)"
		}
	}
	return framework.Response{Text: fmt.Sprintf("%s: %s%s\nDirectory state: %s\nServer-wide switch: %t", kind, f.host.TargetLabel(c.Target), position, state, f.host.DirectoryEnabled())}, nil
}

// listedCommunityFor returns the first published top-level Space containing a
// channel through structural parent links. The channel's manual listing is
// scoped to that community so it cannot leak into another community.
func (f *Feature) listedCommunityFor(roomID id.RoomID) (id.RoomID, bool, error) {
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return "", false, err
	}
	rules := newJoinRuleCache(f.host.Rooms())
	roots := f.topLevelRoots(roomID)
	sort.Slice(roots, func(i, j int) bool { return roots[i] < roots[j] })
	for _, root := range roots {
		info, ok := f.host.Rooms().Info(root)
		if !ok || !info.IsSpace() || !f.host.Rooms().Fresh(root) {
			continue
		}
		listed, err := settings.listed(framework.KindSpace, root, root, rules.isPublicRoom(root), true)
		if err != nil {
			return "", false, err
		}
		if listed {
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
		parents := f.host.Spaces().Parents(current)
		if len(parents) == 0 {
			info, ok := f.host.Rooms().Info(current)
			if ok && info.IsSpace() {
				out = append(out, current)
			}
			return
		}
		for _, parent := range parents {
			walk(parent.RoomID)
		}
	}
	walk(roomID)
	return out
}

// Build implements publicsite.Provider.
func (f *Feature) Build(ctx context.Context) (*publicsite.Snapshot, error) {
	if !f.host.DirectoryEnabled() {
		return nil, errors.New("public directory is disabled")
	}
	if !f.host.Ready() {
		return nil, publicsite.ErrWaitingForMatrix
	}
	settings, err := loadListingSettings(f.host)
	if err != nil {
		return nil, err
	}
	build := &directoryBuild{
		f: f, ctx: ctx, settings: settings, rules: newJoinRuleCache(f.host.Rooms()),
		users: make(map[*publicsite.Entry][]id.UserID),
		now:   time.Now(),
	}
	snap := &publicsite.Snapshot{Communities: make([]*publicsite.Entry, 0), Rooms: make([]*publicsite.Entry, 0)}
	roomIDs := f.host.Rooms().IDs()
	sort.Slice(roomIDs, func(i, j int) bool { return roomIDs[i] < roomIDs[j] })
	for _, roomID := range roomIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() || info.OwnerKicked || info.UpgradedTo != "" || !f.host.Rooms().Fresh(roomID) {
			continue
		}
		// A community must be top-level in the structural Matrix hierarchy,
		// independent of whether its parent is itself listed. A one-sided
		// m.space.child still makes this a sub-Space; verification is an
		// ownership boundary, not a hierarchy requirement.
		if len(f.host.Spaces().Parents(roomID)) > 0 {
			continue
		}
		public := build.rules.isPublic(roomID, framework.JoinRuleStateFromRoomInfo(info))
		listed, err := build.settings.listed(framework.KindSpace, roomID, roomID, public, true)
		if err != nil {
			return nil, err
		}
		if !listed {
			continue
		}
		build.rootID = roomID
		build.users = make(map[*publicsite.Entry][]id.UserID)
		seen := map[id.RoomID]bool{roomID: true}
		entry := build.entryFromInfo(info)
		entry.Public = public
		if err := build.appendChildren(roomID, entry, seen, 0); err != nil {
			return nil, err
		}
		entry.ActivePeople = build.uniqueUsers(entry)
		snap.Communities = append(snap.Communities, entry)
	}
	// Standalone top-level rooms are listed independently of any Space.
	for _, roomID := range roomIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin || info.IsSpace() || info.IsDM() || info.OwnerKicked || info.UpgradedTo != "" || !f.host.Rooms().Fresh(roomID) {
			continue
		}
		if len(f.host.Spaces().Parents(roomID)) > 0 || f.host.Rooms().Protected(roomID) {
			continue
		}
		public := build.rules.isPublic(roomID, framework.JoinRuleStateFromRoomInfo(info))
		listed, err := build.settings.listed(framework.KindRoom, roomID, "", public, true)
		if err != nil {
			return nil, err
		}
		if !listed {
			continue
		}
		build.rootID = roomID
		build.users = make(map[*publicsite.Entry][]id.UserID)
		entry := build.entryFromInfo(info)
		entry.Public = public
		entry.ActivePeople = build.uniqueUsers(entry)
		snap.Rooms = append(snap.Rooms, entry)
	}
	snap.NextExpiry = build.nextExpiry
	return snap, nil
}

const maxBuildEntries = 10000

type directoryBuild struct {
	entries    int
	f          *Feature
	ctx        context.Context
	settings   *listingSettings
	rules      *joinRuleCache
	users      map[*publicsite.Entry][]id.UserID
	rootID     id.RoomID
	now        time.Time
	nextExpiry time.Time
}

func (f *Feature) maxSpaceDepth() int { return f.host.Spaces().MaxDepth() }

func (d *directoryBuild) appendChildren(parentID id.RoomID, parent *publicsite.Entry, seen map[id.RoomID]bool, depth int) error {
	if depth >= d.f.maxSpaceDepth() {
		return nil
	}
	if err := d.ctx.Err(); err != nil {
		return err
	}
	nodes := d.f.host.Spaces().Tree(d.ctx, framework.KindSpace, parentID)
	if err := d.ctx.Err(); err != nil {
		return err
	}
	byParent := make(map[id.RoomID][]framework.Node)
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
	// explicitly listed metadata after verifying protected-account membership.
	return d.appendHierarchyChildren(parentID, parent, known, seen, depth)
}

// addChild applies explicit overrides and public-joinability rules, then
// appends one listed child to its parent. It returns nil when the room is
// hidden. Hierarchy-only rooms are checked for protected-account membership
// before publication; lookup failures fail closed.
func (d *directoryBuild) addChild(parentID id.RoomID, parent *publicsite.Entry, info framework.RoomInfo, state framework.JoinRuleState, verified bool, order string, seen map[id.RoomID]bool, verifyProtection bool) (*publicsite.Entry, error) {
	if info.UpgradedTo != "" {
		return nil, nil
	}
	if d.entries >= maxBuildEntries {
		return nil, nil
	}
	if err := d.ctx.Err(); err != nil {
		return nil, err
	}
	public := d.rules.isPublic(info.RoomID, state)
	kind := framework.KindRoom
	if info.IsSpace() {
		kind = framework.KindSpace
	}
	listed, err := d.settings.listed(kind, info.RoomID, d.rootID, public, false)
	if err != nil {
		return nil, err
	}
	if !listed {
		return nil, nil
	}
	// Publicly joinable rooms are public metadata even without a reciprocal
	// parent link. Non-public listings require verification so an unrelated
	// Space cannot expose a private room.
	if !verified && !public {
		return nil, nil
	}
	if verifyProtection {
		protected, checkErr := d.f.host.Rooms().HasProtectedMember(d.ctx, info.RoomID)
		if checkErr != nil {
			logger := d.f.host.Log()
			logger.Debug().Err(checkErr).Str("room_id", string(info.RoomID)).Msg("skipping hierarchy room whose protected-account status is unknown")
			protected = true
		}
		if protected {
			seen[info.RoomID] = true
			return nil, nil
		}
	}
	seen[info.RoomID] = true
	d.entries++
	entry := d.entryFromInfo(info)
	entry.Order = order
	entry.Public = public
	parent.Children = append(parent.Children, entry)
	return entry, nil
}

func (d *directoryBuild) appendVerifiedChildren(parentID id.RoomID, parent *publicsite.Entry, byParent map[id.RoomID][]framework.Node, seen map[id.RoomID]bool, depth int) error {
	for _, node := range byParent[parentID] {
		if !node.Joined || seen[node.RoomID] || !d.f.host.Rooms().Fresh(node.RoomID) {
			continue
		}
		entry, err := d.addChild(parentID, parent, node.Info, framework.JoinRuleStateFromRoomInfo(node.Info), node.Verified, node.Order, seen, false)
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		if node.Kind == framework.KindSpace {
			if err := d.appendChildren(node.RoomID, entry, seen, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *directoryBuild) appendHierarchyChildren(parentID id.RoomID, parent *publicsite.Entry, known map[id.RoomID]bool, seen map[id.RoomID]bool, depth int) error {
	if depth >= d.f.maxSpaceDepth() {
		return nil
	}
	if err := d.ctx.Err(); err != nil {
		return err
	}
	rooms, err := d.f.host.Rooms().Hierarchy(d.ctx, parentID, 1)
	if err != nil {
		if ctxErr := d.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		// The optional hierarchy endpoint is best-effort.
		return nil
	}
	for _, chunk := range rooms {
		d.rules.remember(chunk.RoomID, hierarchyJoinRuleState(chunk))
	}
	for _, chunk := range rooms {
		if err := d.ctx.Err(); err != nil {
			return err
		}
		if known[chunk.RoomID] || seen[chunk.RoomID] {
			continue
		}
		state := hierarchyJoinRuleState(chunk)
		info := framework.RoomInfo{
			RoomID: chunk.RoomID, Name: chunk.Name, Topic: chunk.Topic,
			JoinRules: state.Join.Clone(), MemberCount: chunk.NumJoinedMembers, Type: framework.RoomTypeRoom,
		}
		if chunk.CanonicalAlias != "" {
			info.Aliases = []id.RoomAlias{chunk.CanonicalAlias}
		}
		if state.IsSpace {
			info.Type = framework.RoomTypeSpace
		}
		order := ""
		if ref, ok := d.f.host.Spaces().Child(parentID, chunk.RoomID); ok {
			order = ref.Order
		}
		if order == "" {
			order = chunk.Order
		}
		entry, err := d.addChild(parentID, parent, info, state, d.f.isVerifiedParent(parentID, chunk.RoomID), order, seen, true)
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

func hierarchyJoinRuleState(chunk framework.HierarchyRoom) framework.JoinRuleState {
	return framework.JoinRuleState{
		Join:    framework.JoinRules{Rule: chunk.JoinRule, Allows: uniqueRoomIDs(chunk.AllowedRoomIDs)},
		IsSpace: chunk.RoomType == framework.RoomTypeSpace,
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

func (d *directoryBuild) entryFromInfo(info framework.RoomInfo) *publicsite.Entry {
	name := plaintext.Normalize(info.DisplayName(), 200)
	topic := plaintext.Normalize(info.Topic, 2000)
	aliases := make([]id.RoomAlias, 0, min(len(info.Aliases), 20))
	for _, alias := range info.Aliases {
		if len(aliases) >= 20 {
			break
		}
		aliases = append(aliases, id.RoomAlias(plaintext.Normalize(string(alias), 255)))
	}
	entry := &publicsite.Entry{
		RoomID: info.RoomID, Aliases: aliases, Name: name, Topic: topic,
		Kind: info.Kind(), MemberCount: info.MemberCount,
	}
	type activeParticipant struct {
		name     string
		userID   id.UserID
		joinedAt time.Time
	}
	active := d.f.host.Rooms().ActiveCallMembers(info.RoomID, d.now)
	participants := make([]activeParticipant, 0, len(active))
	userIDs := make([]id.UserID, 0, len(active))
	for userID, presence := range active {
		member, ok := d.f.host.Rooms().Member(info.RoomID, userID)
		if !ok || member.Membership != event.MembershipJoin {
			continue
		}
		if d.nextExpiry.IsZero() || presence.ExpiresAt.Before(d.nextExpiry) {
			d.nextExpiry = presence.ExpiresAt
		}
		participants = append(participants, activeParticipant{
			name: strings.TrimSpace(member.DisplayName), userID: userID, joinedAt: presence.JoinedAt,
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
	if len(participants) > 50 {
		participants = participants[:50]
	}
	entry.Participants = make([]publicsite.Participant, 0, len(participants))
	for _, participant := range participants {
		entry.Participants = append(entry.Participants, publicsite.Participant{
			Name: plaintext.Normalize(participant.name, 100), JoinedAt: participant.joinedAt,
		})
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
