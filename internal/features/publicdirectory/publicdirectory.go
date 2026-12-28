// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicdirectory implements the opt-in public frontend provider. A
// Space owner enables a Space; verified public channels are listed
// automatically. Private/invite-only channels stay hidden until explicitly
// listed with a command, and can still be hidden with an explicit override.
package publicdirectory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/access"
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
		Key:            Key,
		Name:           "Public Space directory",
		Description:    "Publish explicitly enabled Spaces and their public channels with member and call activity.",
		Role:           access.Owner,
		DefaultEnabled: false,
	}
}

func (f *Feature) Register(host *feature.Host) error {
	f.host = host
	host.OnStart(func(ctx context.Context) { <-ctx.Done() })
	if err := host.Command(feature.CommandSpec{
		Name: "enable", Usage: "!butler directory enable [--space <id|alias>]", Summary: "Publish a Space; its public channels are listed automatically",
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
		Name: "list", Usage: "!butler directory list [--room <id|alias>]", Summary: "Explicitly list a private/invite-only channel in a published Space",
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
	return host.Command(feature.CommandSpec{
		Name: "status", Usage: "!butler directory status [--space <id|alias>]", Summary: "Show publication state for a Space",
		Targets: []spaces.Kind{spaces.KindSpace}, Handler: f.cmdStatus,
	})
}

func (f *Feature) cmdEnable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return feature.Response{}, errors.New("public directory is disabled on this server (PUBLIC_DIRECTORY_ENABLED=false)")
	}
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, true, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Public directory enabled for %s. Verified public channels are listed automatically; private/invite-only channels require '!butler directory list'.", c.Target.ID)}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.Store().Set(Key, spaces.KindSpace, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Public directory disabled for %s. It will disappear from the public site.", c.Target.ID)}, nil
}

func (f *Feature) cmdStatus(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	st, ok, err := f.host.Store().Get(Key, spaces.KindSpace, c.Target.ID)
	if err != nil {
		return feature.Response{}, err
	}
	return feature.Response{Text: fmt.Sprintf("Public directory for %s\nEnabled: %t\nServer-wide switch: %t", c.Target.ID, ok && st.Enabled, f.host.Bot().Settings().DirectoryEnabled)}, nil
}

func (f *Feature) cmdList(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return feature.Response{}, errors.New("public directory is disabled on this server")
	}
	spaceID, ok := f.publishedParent(c.Target.ID)
	if !ok {
		return feature.Response{}, errors.New("this channel is not in a Space with the public directory enabled")
	}
	if err := f.host.Store().Set(Key, spaces.KindRoom, c.Target.ID, true, map[string]any{"space_id": string(spaceID)}, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Channel %s will be listed in published Space %s. Only metadata and activity counts are shown.", c.Target.ID, spaceID)}, nil
}

func (f *Feature) cmdUnlist(_ context.Context, c *feature.CommandContext) (feature.Response, error) {
	if err := f.host.Store().Set(Key, spaces.KindRoom, c.Target.ID, false, nil, c.Actor); err != nil {
		return feature.Response{}, err
	}
	f.site.Trigger()
	return feature.Response{Text: fmt.Sprintf("Channel %s is hidden from the public directory.", c.Target.ID)}, nil
}

func (f *Feature) publishedParent(roomID id.RoomID) (id.RoomID, bool) {
	for _, parentID := range f.host.Spaces().VerifiedParents(roomID) {
		if st, ok, _ := f.host.Store().Get(Key, spaces.KindSpace, parentID); ok && st.Enabled {
			return parentID, true
		}
	}
	return "", false
}

// Build implements publicsite.Provider.
func (f *Feature) Build(ctx context.Context) (*publicsite.Snapshot, error) {
	if !f.host.Bot().Settings().DirectoryEnabled {
		return nil, errors.New("public directory is disabled")
	}
	settings, err := f.host.Store().Enabled(Key)
	if err != nil {
		return nil, err
	}
	snap := &publicsite.Snapshot{Spaces: make([]*publicsite.Entry, 0)}
	seen := map[id.RoomID]bool{}
	for _, st := range settings {
		if st.TargetType != spaces.KindSpace || ctx.Err() != nil {
			continue
		}
		info, ok := f.host.Bot().RoomInfo(st.TargetID)
		if !ok || info.Membership != event.MembershipJoin || info.Kind() != "space" || info.OwnerKicked {
			continue
		}
		entry := entryFromInfo(info)
		entry.Listed = true
		entry.Public = true
		f.buildChildren(ctx, st.TargetID, entry, seen, 0)
		snap.Spaces = append(snap.Spaces, entry)
	}
	publicsite.SortAndIndex(snap)
	return snap, nil
}

func (f *Feature) buildChildren(ctx context.Context, parentID id.RoomID, parent *publicsite.Entry, globalSeen map[id.RoomID]bool, depth int) {
	if depth > 12 || ctx.Err() != nil {
		return
	}
	nodes := f.host.Spaces().Tree(ctx, spaces.Target{Kind: spaces.KindSpace, ID: parentID})
	byParent := make(map[id.RoomID][]spaces.Node)
	known := make(map[id.RoomID]bool)
	for _, node := range nodes {
		if node.RoomID == parentID {
			continue
		}
		if node.Verified {
			known[node.RoomID] = true
		}
		if node.ParentID != "" {
			byParent[node.ParentID] = append(byParent[node.ParentID], node)
		}
	}
	f.appendVerifiedChildren(ctx, parentID, parent, byParent, globalSeen, depth)
	// Public children of a joined Space may not be joined by Butler. Discover
	// them through the standard hierarchy endpoint and list public metadata.
	f.appendHierarchyChildren(ctx, parentID, parent, known, globalSeen, depth)
}

func (f *Feature) appendVerifiedChildren(ctx context.Context, parentID id.RoomID, parent *publicsite.Entry, byParent map[id.RoomID][]spaces.Node, globalSeen map[id.RoomID]bool, depth int) {
	children := byParent[parentID]
	sort.Slice(children, func(i, j int) bool { return children[i].RoomID < children[j].RoomID })
	for _, node := range children {
		if !node.Joined || globalSeen[node.RoomID] {
			continue
		}
		listed, manual := f.roomListed(node.RoomID, node.Info.JoinRule)
		if !listed {
			continue
		}
		// Public channels linked by an enabled Space owner are public metadata.
		// Privileged features (and private manual listings) still require the
		// reciprocal parent link used by authority resolution.
		if !node.Verified && (manual || node.Info.JoinRule != event.JoinRulePublic) {
			continue
		}
		globalSeen[node.RoomID] = true
		entry := entryFromInfo(node.Info)
		entry.Listed = true
		entry.Public = node.Info.JoinRule == event.JoinRulePublic
		entry.Manual = manual
		entry.ParentID = parentID
		parent.Children = append(parent.Children, entry)
		if node.Kind == spaces.KindSpace {
			f.buildChildren(ctx, node.RoomID, entry, globalSeen, depth+1)
		}
	}
}

func (f *Feature) appendHierarchyChildren(ctx context.Context, parentID id.RoomID, parent *publicsite.Entry, known map[id.RoomID]bool, globalSeen map[id.RoomID]bool, depth int) {
	cli := f.host.Bot().Client()
	if cli == nil || depth > 8 {
		return
	}
	depthLimit := 1
	from := ""
	for page := 0; page < 20; page++ {
		resp, err := cli.Hierarchy(ctx, parentID, &mautrix.ReqHierarchy{Limit: 200, MaxDepth: &depthLimit, From: from})
		if err != nil || resp == nil {
			return
		}
		for _, chunk := range resp.Rooms {
			if chunk == nil || chunk.RoomID == "" || chunk.RoomID == parentID || known[chunk.RoomID] || globalSeen[chunk.RoomID] {
				continue
			}
			if chunk.JoinRule != event.JoinRulePublic {
				continue
			}
			if listed, manual := f.roomListed(chunk.RoomID, chunk.JoinRule); !listed {
				continue
			} else {
				globalSeen[chunk.RoomID] = true
				entry := &publicsite.Entry{
					RoomID: chunk.RoomID, Alias: chunk.CanonicalAlias, Name: chunk.Name, Topic: chunk.Topic,
					Kind: pb.RoomTypeRoom, JoinRule: string(chunk.JoinRule), MemberCount: chunk.NumJoinedMembers,
					Listed: true, Public: true, Manual: manual, ParentID: parentID,
				}
				if chunk.RoomType == event.RoomTypeSpace {
					entry.Kind = pb.RoomTypeSpace
				}
				if entry.Name == "" {
					entry.Name = string(entry.Alias)
				}
				if entry.Name == "" {
					entry.Name = string(entry.RoomID)
				}
				parent.Children = append(parent.Children, entry)
				if entry.Kind == pb.RoomTypeSpace {
					f.appendHierarchyChildren(ctx, entry.RoomID, entry, nil, globalSeen, depth+1)
				}
			}
		}
		from = resp.NextBatch
		if from == "" {
			break
		}
	}
}

func (f *Feature) roomListed(roomID id.RoomID, joinRule event.JoinRule) (listed, manual bool) {
	st, ok, _ := f.host.Store().Get(Key, spaces.KindRoom, roomID)
	if ok {
		return st.Enabled, true
	}
	return joinRule == event.JoinRulePublic, false
}

func entryFromInfo(info matrix.RoomInfo) *publicsite.Entry {
	name := info.Name
	if name == "" {
		name = string(info.Alias)
	}
	if name == "" {
		name = string(info.RoomID)
	}
	return &publicsite.Entry{
		RoomID: info.RoomID, Alias: info.Alias, Name: name, Topic: info.Topic,
		Kind: info.Kind(), JoinRule: string(info.JoinRule), MemberCount: info.MemberCount,
		CallCount: fActiveCalls(info),
	}
}

func fActiveCalls(info matrix.RoomInfo) int {
	now := time.Now()
	n := 0
	for _, member := range info.CallMembers {
		if member.ExpiresAt.After(now) {
			n++
		}
	}
	return n
}
