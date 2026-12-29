// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicdirectory implements the opt-in public frontend provider. A
// Space owner enables a Space; publicly joinable channels are listed
// automatically. Channels restricted to a publicly joinable Space count as
// public, while invite-only, knock-only and other private channels stay hidden
// until explicitly listed with a command.
package publicdirectory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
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

	wake       chan struct{}
	generation atomic.Uint64
	ready      atomic.Bool

	staleMu sync.Mutex
	stale   map[id.RoomID]struct{}
}

func New(site *publicsite.Service) *Feature {
	return &Feature{site: site, wake: make(chan struct{}, 1), stale: make(map[id.RoomID]struct{})}
}

func (f *Feature) Manifest() feature.Manifest {
	return feature.Manifest{
		Key:         Key,
		Name:        "Public Space directory",
		Description: "Publish explicitly enabled Spaces and their publicly joinable channels with member and call activity.",
		Role:        access.Owner,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	if err := host.Command(feature.CommandSpec{
		Name: "enable", Usage: "!butler directory enable [--space <id|alias>]", Summary: "Publish a Space; its publicly joinable channels are listed automatically",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "disable", Usage: "!butler directory disable [--space <id|alias>]", Summary: "Stop publishing a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "list", Usage: "!butler directory list [--room <id|alias>]", Summary: "Explicitly list a private, invite-only or request-access channel in a published Space",
		Targets: []spaces.Kind{spaces.KindRoom}, Handler: f.cmdList,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "unlist", Usage: "!butler directory unlist [--room <id|alias>]", Summary: "Hide a channel even when it is public",
		Targets: []spaces.Kind{spaces.KindRoom}, Handler: f.cmdUnlist,
	}); err != nil {
		return err
	}
	if err := host.Command(feature.CommandSpec{
		Name: "status", Usage: "!butler directory status [--space <id|alias>]", Summary: "Show publication state for a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdStatus,
	}); err != nil {
		return err
	}
	host.Subscribe(events.Subscription{
		Name:  Key,
		Kinds: events.RoomChangeKinds(),
		Handler: func(_ context.Context, evt events.Event) error {
			if evt.Type == event.StateJoinRules && evt.RoomID != "" {
				f.markFresh(evt.RoomID)
			}
			f.site.Trigger()
			return nil
		},
	})
	host.Bot().OnReady(func(context.Context) error {
		f.generation.Add(1)
		f.ready.Store(false)
		f.Wake()
		f.site.Trigger()
		return nil
	})
	host.OnStart(f.run)
	return nil
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) run(ctx context.Context) {
	retry := time.NewTicker(time.Minute)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
			if !f.ready.Load() || !f.host.Bot().Settings().DirectoryEnabled {
				continue
			}
			if f.retryStale(ctx) {
				f.site.Trigger()
			}
		case <-f.wake:
			if !f.host.Bot().Settings().DirectoryEnabled {
				f.ready.Store(false)
				continue
			}
			generation := f.generation.Load()
			f.reconcile(ctx)
			if ctx.Err() != nil {
				return
			}
			if f.generation.Load() != generation {
				continue
			}
			f.ready.Store(true)
			f.site.Trigger()
		}
	}
}

// reconcile refreshes the current state of every joined Space, subspace and
// channel in the Space hierarchy. Unjoined descendants are discovered from the
// hierarchy endpoint by the directory snapshot build.

// retryStale retries rooms whose startup state refresh failed. Recovered rooms
// become eligible for the next snapshot; rooms that stayed failed stay hidden.
func (f *Feature) retryStale(ctx context.Context) bool {
	if f.host.Bot().Client() == nil {
		return false
	}
	f.staleMu.Lock()
	ids := make([]id.RoomID, 0, len(f.stale))
	for roomID := range f.stale {
		ids = append(ids, roomID)
	}
	f.staleMu.Unlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	recovered := false
	for _, roomID := range ids {
		if ctx.Err() != nil {
			return recovered
		}
		info, ok := f.host.Bot().RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			f.markFresh(roomID)
			continue
		}
		if err := f.host.Bot().RefreshRoomMetadata(ctx, roomID); err != nil {
			continue
		}
		f.markFresh(roomID)
		recovered = true
	}
	return recovered
}

func (f *Feature) reconcile(ctx context.Context) {
	if f.host.Bot().Client() == nil {
		return
	}
	visited := make(map[id.RoomID]bool)
	refreshed := make(map[id.RoomID]bool)
	for _, roomID := range f.host.Bot().RoomIDs() {
		if ctx.Err() != nil {
			return
		}
		info, ok := f.host.Bot().RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() {
			continue
		}
		f.reconcileSpaceTree(ctx, roomID, visited, refreshed)
	}
}

func (f *Feature) reconcileSpaceTree(ctx context.Context, root id.RoomID, visited, refreshed map[id.RoomID]bool) {
	queue := []id.RoomID{root}
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return
		}
		roomID := queue[0]
		queue = queue[1:]
		if visited[roomID] {
			continue
		}
		visited[roomID] = true
		info, ok := f.host.Bot().RoomInfo(roomID)
		if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() {
			continue
		}
		if !refreshed[roomID] {
			f.refreshRoomState(ctx, roomID)
			refreshed[roomID] = true
			info, ok = f.host.Bot().RoomInfo(roomID)
			if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() {
				continue
			}
		}
		for _, child := range f.host.Spaces().Children(roomID) {
			if child.RoomID == "" || visited[child.RoomID] {
				continue
			}
			if !child.Known || child.Info.Membership != event.MembershipJoin {
				continue
			}
			if !refreshed[child.RoomID] {
				f.refreshRoomState(ctx, child.RoomID)
				refreshed[child.RoomID] = true
			}
			updated, ok := f.host.Bot().RoomInfo(child.RoomID)
			if ok && updated.Membership == event.MembershipJoin && updated.IsSpace() {
				queue = append(queue, child.RoomID)
			}
		}
	}
}

func (f *Feature) refreshRoomState(ctx context.Context, roomID id.RoomID) {
	if err := f.host.Bot().RefreshRoomMetadata(ctx, roomID); err != nil {
		f.markStale(roomID)
		log := f.host.Bot().Log()
		log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to refresh room state for public directory")
		return
	}
	f.markFresh(roomID)
}

func (f *Feature) markStale(roomID id.RoomID) {
	if roomID == "" {
		return
	}
	f.staleMu.Lock()
	if f.stale == nil {
		f.stale = make(map[id.RoomID]struct{})
	}
	f.stale[roomID] = struct{}{}
	f.staleMu.Unlock()
}

func (f *Feature) markFresh(roomID id.RoomID) {
	if roomID == "" {
		return
	}
	f.staleMu.Lock()
	delete(f.stale, roomID)
	f.staleMu.Unlock()
}

func (f *Feature) isStale(roomID id.RoomID) bool {
	f.staleMu.Lock()
	_, ok := f.stale[roomID]
	f.staleMu.Unlock()
	return ok
}

func (f *Feature) cmdEnable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return feature.Response{}, errors.New("public directory is disabled on this server (PUBLIC_DIRECTORY_ENABLED=false)")
	}
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Public directory enabled for %s. Publicly joinable channels (including channels restricted to a public Space) are listed automatically; invite-only, request-access-only and private channels require '!butler directory list'.", c.Target.ID)}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Public directory disabled for %s. It will disappear from the public site.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	enabled, err := f.host.Enabled(spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Public directory for %s\nEnabled: %t\nServer-wide switch: %t", c.Target.ID, enabled, f.host.Bot().Settings().DirectoryEnabled)}, nil
}

func (f *Feature) cmdList(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return feature.Response{}, errors.New("public directory is disabled on this server")
	}
	spaceID, ok, err := f.publishedParent(c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	if !ok {
		return feature.Response{}, errors.New("this channel is not in a Space with the public directory enabled")
	}
	if err := f.host.SetEnabled(spaces.KindRoom, c.Target.ID, true, map[string]any{"space_id": string(spaceID)}, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Channel %s will be listed in published Space %s. Only metadata and activity counts are shown.", c.Target.ID, spaceID)}, nil
}

func (f *Feature) cmdUnlist(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.SetEnabled(spaces.KindRoom, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Channel %s is hidden from the public directory.", c.Target.ID)}, nil
}

func (f *Feature) publishedParent(roomID id.RoomID) (id.RoomID, bool, error) {
	for _, parentID := range f.host.Spaces().VerifiedParents(roomID) {
		enabled, err := f.host.Enabled(spaces.KindSpace, parentID)
		if err != nil {
			return "", false, err
		}
		if enabled {
			return parentID, true, nil
		}
	}
	return "", false, nil
}

// Build implements publicsite.Provider.
func (f *Feature) Build(ctx context.Context) (*publicsite.Snapshot, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return nil, errors.New("public directory is disabled")
	}
	if !f.ready.Load() {
		f.Wake()
		return nil, errors.New("public directory is reconciling Matrix room state")
	}
	settings, err := f.host.EnabledSettings()
	if err != nil {
		return nil, err
	}
	build := &directoryBuild{f: f, ctx: ctx, fresh: make(map[id.RoomID]spaces.JoinRuleState)}
	snap := &publicsite.Snapshot{Spaces: make([]*publicsite.Entry, 0)}
	seen := map[id.RoomID]bool{}
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, ok := f.host.Bot().RoomInfo(st.TargetID)
		if !ok || info.Membership != event.MembershipJoin || !info.IsSpace() || info.OwnerKicked || f.isStale(st.TargetID) {
			continue
		}
		entry := f.entryFromInfo(info)
		entry.Listed = true
		entry.Public = true
		if err := build.appendChildren(st.TargetID, entry, seen, 0); err != nil {
			return nil, err
		}
		snap.Spaces = append(snap.Spaces, entry)
	}
	return snap, nil
}

type directoryBuild struct {
	f     *Feature
	ctx   context.Context
	fresh map[id.RoomID]spaces.JoinRuleState
}

func (d *directoryBuild) resolver(roomID id.RoomID) (spaces.JoinRuleState, bool) {
	if info, ok := d.f.host.Bot().RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
		if d.f.isStale(roomID) {
			return spaces.JoinRuleState{}, false
		}
		return spaces.JoinRuleStateFromRoomInfo(info), true
	}
	state, ok := d.fresh[roomID]
	return state, ok
}

func (d *directoryBuild) remember(roomID id.RoomID, state spaces.JoinRuleState) {
	state.Allows = append([]id.RoomID(nil), state.Allows...)
	d.fresh[roomID] = state
}

func (d *directoryBuild) isPublic(roomID id.RoomID, state spaces.JoinRuleState) bool {
	d.remember(roomID, state)
	return spaces.PubliclyJoinable(roomID, d.resolver)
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

func (d *directoryBuild) appendChildren(parentID id.RoomID, parent *publicsite.Entry, globalSeen map[id.RoomID]bool, depth int) error {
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
	if err := d.appendVerifiedChildren(parentID, parent, byParent, globalSeen, depth); err != nil {
		return err
	}
	// Children of a joined Space may not be joined by Butler. Discover them
	// through the standard hierarchy endpoint and list publicly joinable
	// metadata.
	return d.appendHierarchyChildren(parentID, parent, known, globalSeen, depth)
}

func (d *directoryBuild) appendVerifiedChildren(parentID id.RoomID, parent *publicsite.Entry, byParent map[id.RoomID][]spaces.Node, globalSeen map[id.RoomID]bool, depth int) error {
	children := byParent[parentID]
	sort.Slice(children, func(i, j int) bool { return children[i].RoomID < children[j].RoomID })
	for _, node := range children {
		if !node.Joined || globalSeen[node.RoomID] {
			continue
		}
		state := spaces.JoinRuleStateFromRoomInfo(node.Info)
		public := d.isPublic(node.RoomID, state)
		listed, manual, err := d.roomListed(node.RoomID, parentID, public)
		if err != nil {
			return err
		}
		if !listed {
			continue
		}
		// Public channels linked by an enabled Space owner are public metadata.
		// Privileged features (and private manual listings) still require the
		// reciprocal parent link used by authority resolution.
		if !node.Verified && (manual || !public) {
			continue
		}
		globalSeen[node.RoomID] = true
		entry := d.f.entryFromInfo(node.Info)
		entry.Listed = true
		entry.Public = public
		entry.Manual = manual
		entry.ParentID = parentID
		parent.Children = append(parent.Children, entry)
		if node.Kind == spaces.KindSpace {
			if err := d.appendChildren(node.RoomID, entry, globalSeen, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *directoryBuild) appendHierarchyChildren(parentID id.RoomID, parent *publicsite.Entry, known map[id.RoomID]bool, globalSeen map[id.RoomID]bool, depth int) error {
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
		d.remember(chunk.RoomID, hierarchyJoinRuleState(chunk))
	}
	for _, chunk := range rooms {
		if known[chunk.RoomID] || globalSeen[chunk.RoomID] {
			continue
		}
		state := hierarchyJoinRuleState(chunk)
		public := d.isPublic(chunk.RoomID, state)
		verified := d.f.isVerifiedParent(parentID, chunk.RoomID)
		listed, manual, err := d.roomListed(chunk.RoomID, parentID, public)
		if err != nil {
			return err
		}
		if !listed {
			continue
		}
		if !verified && (manual || !public) {
			continue
		}
		globalSeen[chunk.RoomID] = true
		info := matrix.RoomInfo{
			RoomID: chunk.RoomID, Alias: id.RoomAlias(chunk.CanonicalAlias), Name: chunk.Name, Topic: chunk.Topic,
			JoinRule: chunk.JoinRule, JoinRuleAllows: state.Allows, MemberCount: chunk.NumJoinedMembers, Type: pb.RoomTypeRoom,
		}
		if state.IsSpace {
			info.Type = pb.RoomTypeSpace
		}
		entry := d.f.entryFromInfo(info)
		entry.Listed = true
		entry.Public = public
		entry.Manual = manual
		entry.ParentID = parentID
		parent.Children = append(parent.Children, entry)
		if state.IsSpace {
			if err := d.appendHierarchyChildren(entry.RoomID, entry, nil, globalSeen, depth+1); err != nil {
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
		Rule:    chunk.JoinRule,
		Allows:  uniqueRoomIDs(chunk.AllowedRoomIDs),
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

func (d *directoryBuild) roomListed(roomID id.RoomID, parentID id.RoomID, public bool) (listed, manual bool, err error) {
	st, ok, err := d.f.host.Setting(spaces.KindRoom, roomID)
	if err != nil {
		// Fail closed: a database error must not expose a hidden room.
		return false, false, err
	}
	if ok {
		if !st.Enabled {
			return false, false, nil
		}
		var cfg struct {
			SpaceID string `json:"space_id"`
		}
		if err := st.DecodeConfig(&cfg); err != nil {
			return false, false, err
		}
		if cfg.SpaceID == "" || cfg.SpaceID == string(parentID) {
			return true, true, nil
		}
	}
	return public, false, nil
}

func (f *Feature) entryFromInfo(info matrix.RoomInfo) *publicsite.Entry {
	return &publicsite.Entry{
		RoomID: info.RoomID, Alias: info.Alias, Name: info.DisplayName(), Topic: info.Topic,
		Kind: info.Kind(), JoinRule: string(info.JoinRule), MemberCount: info.MemberCount,
		CallCount: f.host.Bot().ActiveCallCount(info.RoomID, time.Now()),
	}
}
