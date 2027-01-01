// SPDX-License-Identifier: GPL-3.0-or-later

// Package spacecleanup implements the explicit owner-only command to find and
// remove stale m.space.child references from a Space and its declared
// sub-Spaces. It never deletes rooms and fails closed when it cannot prove a
// target room is missing.
package spacecleanup

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	Key                = "space-cleanup"
	maxReportEntries   = 20
	lookupTimeout      = 15 * time.Second
	adminGrantTimeout  = 15 * time.Second
	kindMissing        = "missing room"
	kindTombstoned     = "tombstoned room"
	skipNoParentOwner  = "you are not an owner of this Space"
	skipNoBotPower     = "Butler lacks permission to send m.space.child in this Space"
	elevationRemovable = "removable; Butler will be granted room admin permission during prune"
)

type Feature struct {
	host *framework.Host
	log  zerolog.Logger
}

func New() *Feature { return &Feature{} }

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Space cleanup",
		Description: "Find and remove stale room references from a Space and its sub-Spaces.",
		Role:        framework.Owner,
		Chat:        true,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	f.log = host.Log()
	if err := host.CommandGroup(framework.CommandGroupSpec{Path: []string{"space", "cleanup"}, Summary: "Find and remove stale Space links", Order: 30}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Group: []string{"space", "cleanup"}, Order: 10,
		Name:       "scan",
		DirectOnly: true,
		Summary:    "Report stale room references in a Space and its sub-Spaces without changing anything",
		Targets:    []framework.Kind{framework.KindSpace},
		Effect:     framework.EffectReadOnly,
		Default:    true,
		Model: &framework.ModelHint{
			Name: "cleanup_scan", Description: "Scan a Space and its sub-Spaces for stale or dead room references without changing anything.",
			Examples: []string{"scan this Space for broken room links", "find stale rooms"},
		},
		Handler: f.cmdScan,
	}); err != nil {
		return err
	}
	return host.Command(framework.CommandSpec{
		Group: []string{"space", "cleanup"}, Order: 20,
		Name:       "prune",
		DirectOnly: true,
		Summary:    "Remove stale room references found by scan (requires explicit confirm)",
		Confirm:    "remove stale room references from {target}",
		Targets:    []framework.Kind{framework.KindSpace},
		Effect:     framework.EffectDestructive,
		Preflight: func(ctx context.Context, c *framework.CommandContext) error {
			if !strings.EqualFold(c.Arguments.String("confirm"), "confirm") {
				return errors.New("usage: !butler space cleanup prune confirm")
			}
			_, err := f.scan(ctx, c.Target.ID, c.Actor)
			return err
		},
		Model: &framework.ModelHint{
			Name: "cleanup_prune", Description: "Remove stale room references found in a Space; requires confirmation.",
			Examples: []string{"remove broken room links from this Space"},
		},
		Parameters: []framework.Parameter{{
			Name: "confirm", Summary: "Must be the literal confirmation token", Type: framework.ParameterEnum,
			Required: true, Values: []string{"confirm"},
		}},
		Handler: f.cmdPrune,
	})
}

type staleFinding struct {
	ParentID       id.RoomID
	ParentLabel    string
	ChildID        id.RoomID
	ChildLabel     string
	Kind           string
	CanRemove      bool
	NeedsElevation bool
	SkipReason     string
}

type lookupIssue struct {
	ParentID    id.RoomID
	ParentLabel string
	ChildID     id.RoomID
	ChildLabel  string
	Err         error
}

type treeNote struct {
	SpaceID    id.RoomID
	SpaceLabel string
	Reason     string
}

type scanResult struct {
	RootID        id.RoomID
	RootLabel     string
	SpacesChecked int
	Findings      []staleFinding
	Unverified    []lookupIssue
	Notes         []treeNote
}

type roomLookup struct {
	exists bool
	err    error
}

type parentCapability struct {
	actorOwner bool
	botCanEdit bool
	canElevate bool
	skipReason string
}

func (c parentCapability) canRemove() bool {
	return c.actorOwner && (c.botCanEdit || c.canElevate)
}

func (c parentCapability) needsElevation() bool {
	return c.actorOwner && !c.botCanEdit && c.canElevate
}

func (f *Feature) cmdScan(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	result, err := f.scan(ctx, c.Target.ID, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: formatScan(result)}, nil
}

type pruneOutcome struct {
	Finding staleFinding
	Status  string
}

func (f *Feature) cmdPrune(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if !strings.EqualFold(c.Arguments.String("confirm"), "confirm") {
		return framework.Response{}, errors.New("usage: !butler space cleanup prune confirm")
	}
	result, err := f.scan(ctx, c.Target.ID, c.Actor)
	if err != nil {
		return framework.Response{}, err
	}
	outcomes := make([]pruneOutcome, 0, len(result.Findings))
	removed, skipped, failed := 0, 0, 0
	var lastErr error
	elevated := make(map[id.RoomID]bool)
	elevationErrors := make(map[id.RoomID]error)
	for _, finding := range result.Findings {
		if !finding.CanRemove {
			skipped++
			outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "skipped: " + finding.SkipReason})
			continue
		}
		if ctx.Err() != nil {
			failed++
			lastErr = ctx.Err()
			outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "failed: " + ctx.Err().Error()})
			continue
		}
		// Revalidate the finding immediately before mutating; a scan result can
		// become stale while a long prune is running.
		if !f.host.Authorize(ctx, c.Actor, framework.KindSpace, finding.ParentID, framework.Owner) {
			skipped++
			outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "skipped: you are no longer an owner of the parent Space"})
			continue
		}
		switch finding.Kind {
		case kindTombstoned:
			if err := f.host.Rooms().RefreshMetadata(ctx, finding.ChildID); err != nil {
				skipped++
				outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "skipped: child state could not be refreshed"})
				continue
			}
			if info, ok := f.host.Rooms().Info(finding.ChildID); !ok || info.UpgradedTo == "" {
				skipped++
				outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "skipped: child is no longer tombstoned"})
				continue
			}
		case kindMissing:
			exists, err := f.host.Members().RoomExists(ctx, finding.ChildID)
			if err != nil {
				failed++
				lastErr = err
				outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "failed: " + err.Error()})
				continue
			}
			if exists {
				skipped++
				outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "skipped: child room now exists"})
				continue
			}
		}
		if finding.NeedsElevation {
			if err := elevationErrors[finding.ParentID]; err != nil {
				failed++
				lastErr = err
				outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "failed: " + err.Error()})
				continue
			}
			if !elevated[finding.ParentID] {
				grantCtx, cancel := context.WithTimeout(ctx, adminGrantTimeout)
				err := f.ensureRoomAdmin(grantCtx, finding.ParentID)
				cancel()
				if err != nil {
					elevationErrors[finding.ParentID] = err
					failed++
					lastErr = err
					outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "failed: " + err.Error()})
					f.log.Warn().Err(err).
						Str("space_id", string(result.RootID)).
						Str("parent_id", string(finding.ParentID)).
						Msg("failed to grant Butler room admin permission for Space cleanup")
					continue
				}
				elevated[finding.ParentID] = true
				f.log.Info().
					Str("space_id", string(result.RootID)).
					Str("parent_id", string(finding.ParentID)).
					Msg("granted Butler room admin permission for Space cleanup")
			}
		}
		if err := f.host.Actions().RemoveSpaceChild(ctx, finding.ParentID, finding.ChildID); err != nil {
			failed++
			lastErr = err
			outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "failed: " + err.Error()})
			f.log.Warn().Err(err).
				Str("space_id", string(result.RootID)).
				Str("parent_id", string(finding.ParentID)).
				Str("room_id", string(finding.ChildID)).
				Msg("failed to remove stale Space child")
			continue
		}
		removed++
		outcomes = append(outcomes, pruneOutcome{Finding: finding, Status: "removed"})
		f.log.Info().
			Str("space_id", string(result.RootID)).
			Str("parent_id", string(finding.ParentID)).
			Str("room_id", string(finding.ChildID)).
			Str("reason", finding.Kind).
			Msg("removed stale Space child")
	}
	return framework.Response{Text: formatPrune(result, outcomes, removed, skipped, failed, lastErr)}, nil
}

func (f *Feature) scan(ctx context.Context, rootID id.RoomID, actor id.UserID) (*scanResult, error) {
	if rootID == "" || actor == "" {
		return nil, errors.New("Space target and actor are required")
	}
	maxDepth := f.host.Spaces().MaxDepth()
	if err := f.host.Rooms().RefreshMetadata(ctx, rootID); err != nil {
		return nil, fmt.Errorf("refresh Space %s: %w", f.host.Label(framework.KindSpace, rootID), err)
	}
	rootInfo, ok := f.host.Rooms().Info(rootID)
	if !ok || !rootInfo.IsSpace() || rootInfo.Membership != event.MembershipJoin || rootInfo.OwnerKicked {
		return nil, errors.New("target is not a joined Space")
	}

	result := &scanResult{RootID: rootID, RootLabel: framework.RoomLabel(rootInfo), SpacesChecked: 1}
	parents := map[id.RoomID]bool{rootID: true}
	lookups := make(map[id.RoomID]roomLookup)
	lookup := func(roomID id.RoomID) roomLookup {
		if cached, ok := lookups[roomID]; ok {
			return cached
		}
		lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
		exists, err := f.host.Members().RoomExists(lookupCtx, roomID)
		cancel()
		res := roomLookup{exists: exists, err: err}
		lookups[roomID] = res
		return res
	}

	// Walk discovers the declared joined sub-Spaces using the shared Space
	// traversal limits. Each sub-Space is refreshed before Walk enumerates its
	// children, and all inspected parents are scanned in a second pass so a
	// stale child declared by multiple parents is reported for every parent.
	walkComplete := f.host.Spaces().Walk(ctx, rootID, func(item framework.WalkItem) bool {
		child := item.Child
		if !child.Known || !child.Info.IsSpace() || child.Info.UpgradedTo != "" {
			return false
		}
		if child.Info.Membership != event.MembershipJoin || child.Info.OwnerKicked {
			result.Notes = append(result.Notes, treeNote{
				SpaceID: child.RoomID, SpaceLabel: framework.RoomLabel(child.Info),
				Reason: "sub-Space is not joined by Butler; descendants were not inspected",
			})
			return false
		}
		if err := f.host.Rooms().RefreshMetadata(ctx, child.RoomID); err != nil {
			result.Notes = append(result.Notes, treeNote{
				SpaceID: child.RoomID, SpaceLabel: framework.RoomLabel(child.Info),
				Reason: "metadata refresh failed: " + err.Error(),
			})
			return false
		}
		info, ok := f.host.Rooms().Info(child.RoomID)
		if !ok || !info.IsSpace() || info.Membership != event.MembershipJoin || info.OwnerKicked {
			result.Notes = append(result.Notes, treeNote{
				SpaceID: child.RoomID, SpaceLabel: framework.RoomLabel(child.Info),
				Reason: "not a joined Space; descendants were not inspected",
			})
			return false
		}
		result.SpacesChecked++
		if item.Depth >= maxDepth {
			if len(info.SpaceChildren) > 0 {
				result.Notes = append(result.Notes, treeNote{
					SpaceID: child.RoomID, SpaceLabel: framework.RoomLabel(info),
					Reason: "descendants exceed space_max_depth and were not inspected",
				})
			}
			return false
		}
		parents[child.RoomID] = true
		return true
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !walkComplete {
		result.Notes = append(result.Notes, treeNote{
			SpaceID: rootID, SpaceLabel: result.RootLabel,
			Reason: "Space tree walk was incomplete; some descendants were not inspected",
		})
	}

	parentIDs := make([]id.RoomID, 0, len(parents))
	for parentID := range parents {
		parentIDs = append(parentIDs, parentID)
	}
	sort.Slice(parentIDs, func(i, j int) bool { return parentIDs[i] < parentIDs[j] })
	for _, parentID := range parentIDs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		info, ok := f.host.Rooms().Info(parentID)
		if !ok || !info.IsSpace() {
			continue
		}
		capability := f.parentCapability(ctx, parentID, actor, info)
		parentLabel := framework.RoomLabel(info)
		for _, child := range f.host.Spaces().Children(parentID) {
			switch {
			case child.Known && child.Info.UpgradedTo != "":
				result.Findings = append(result.Findings, staleFinding{
					ParentID: parentID, ParentLabel: parentLabel,
					ChildID: child.RoomID, ChildLabel: framework.RoomLabel(child.Info), Kind: kindTombstoned,
					CanRemove: capability.canRemove(), NeedsElevation: capability.needsElevation(),
					SkipReason: capability.skipReason,
				})
			case !child.Known:
				lookupResult := lookup(child.RoomID)
				if lookupResult.err != nil {
					result.Unverified = append(result.Unverified, lookupIssue{
						ParentID: parentID, ParentLabel: parentLabel,
						ChildID: child.RoomID, ChildLabel: "Unnamed room", Err: lookupResult.err,
					})
					continue
				}
				if !lookupResult.exists {
					result.Findings = append(result.Findings, staleFinding{
						ParentID: parentID, ParentLabel: parentLabel,
						ChildID: child.RoomID, ChildLabel: "missing room", Kind: kindMissing,
						CanRemove: capability.canRemove(), NeedsElevation: capability.needsElevation(),
						SkipReason: capability.skipReason,
					})
				} else {
					result.Notes = append(result.Notes, treeNote{
						SpaceID: child.RoomID, SpaceLabel: framework.RoomLabel(info),
						Reason: "existing child is not joined by Butler; its kind and descendants could not be verified",
					})
				}
			}
		}
	}
	sort.Slice(result.Findings, func(i, j int) bool {
		if result.Findings[i].ParentID != result.Findings[j].ParentID {
			return result.Findings[i].ParentID < result.Findings[j].ParentID
		}
		return result.Findings[i].ChildID < result.Findings[j].ChildID
	})
	sort.Slice(result.Unverified, func(i, j int) bool {
		if result.Unverified[i].ParentID != result.Unverified[j].ParentID {
			return result.Unverified[i].ParentID < result.Unverified[j].ParentID
		}
		return result.Unverified[i].ChildID < result.Unverified[j].ChildID
	})
	sort.Slice(result.Notes, func(i, j int) bool {
		if result.Notes[i].SpaceID != result.Notes[j].SpaceID {
			return result.Notes[i].SpaceID < result.Notes[j].SpaceID
		}
		return result.Notes[i].Reason < result.Notes[j].Reason
	})
	return result, nil
}

func (f *Feature) parentCapability(ctx context.Context, spaceID id.RoomID, actor id.UserID, info framework.RoomInfo) parentCapability {
	capability := parentCapability{
		actorOwner: f.host.Authorize(ctx, actor, framework.KindSpace, spaceID, framework.Owner),
		botCanEdit: canEditSpaceChildren(info, f.host.UserID()),
	}
	if !capability.actorOwner {
		capability.skipReason = skipNoParentOwner
		return capability
	}
	if capability.botCanEdit {
		return capability
	}
	available, err := f.host.Members().ForcedJoinAvailable(ctx)
	if available {
		capability.canElevate = true
		return capability
	}
	capability.skipReason = skipNoBotPower + " and server-admin elevation is unavailable"
	if err != nil {
		capability.skipReason += " (" + err.Error() + ")"
	}
	return capability
}

func (f *Feature) ensureRoomAdmin(ctx context.Context, parentID id.RoomID) error {
	botID := f.host.UserID()
	label := f.host.Label(framework.KindSpace, parentID)
	if err := f.host.Members().MakeRoomAdmin(ctx, parentID, botID); err != nil {
		return fmt.Errorf("grant Butler room admin in %s: %w", label, err)
	}
	if err := f.host.Rooms().RefreshMetadata(ctx, parentID); err != nil {
		return fmt.Errorf("refresh Space %s after room admin grant: %w", label, err)
	}
	info, ok := f.host.Rooms().Info(parentID)
	if !ok || !info.IsSpace() {
		return fmt.Errorf("Space %s metadata unavailable after room admin grant", label)
	}
	if !canEditSpaceChildren(info, botID) {
		return fmt.Errorf("Butler still lacks permission to send m.space.child in %s after room admin grant", framework.RoomLabel(info))
	}
	return nil
}

func canEditSpaceChildren(info framework.RoomInfo, userID id.UserID) bool {
	return framework.CanSendEvent(info, userID, event.StateSpaceChild)
}

func formatScan(result *scanResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Space cleanup scan for %s\nSpaces checked: %d\nStale children: %d",
		result.RootLabel, result.SpacesChecked, len(result.Findings))
	appendFindings(&b, result.Findings)
	appendScanDetails(&b, result)
	return b.String()
}

func formatPrune(result *scanResult, outcomes []pruneOutcome, removed, skipped, failed int, lastErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Space cleanup prune for %s\nSpaces checked: %d\nStale children: %d\nRemoved: %d\nSkipped: %d\nFailed: %d",
		result.RootLabel, result.SpacesChecked, len(result.Findings), removed, skipped, failed)
	if lastErr != nil {
		fmt.Fprintf(&b, "\nLast error: %v", lastErr)
	}
	if len(outcomes) > 0 {
		b.WriteString("\nResults:")
		for i, outcome := range outcomes {
			if i >= maxReportEntries {
				fmt.Fprintf(&b, "\n- ... and %d more", len(outcomes)-maxReportEntries)
				break
			}
			fmt.Fprintf(&b, "\n- %s in %s: %s (%s)",
				outcome.Finding.ChildLabel, outcome.Finding.ParentLabel,
				outcome.Finding.Kind, outcome.Status)
		}
	}
	appendScanDetails(&b, result)
	return b.String()
}

func appendFindings(b *strings.Builder, findings []staleFinding) {
	if len(findings) == 0 {
		return
	}
	b.WriteString("\nFindings:")
	for i, finding := range findings {
		if i >= maxReportEntries {
			fmt.Fprintf(b, "\n- ... and %d more", len(findings)-maxReportEntries)
			break
		}
		fmt.Fprintf(b, "\n- %s in %s: %s", finding.ChildLabel, finding.ParentLabel, finding.Kind)
		if finding.CanRemove {
			if finding.NeedsElevation {
				fmt.Fprintf(b, " (%s)", elevationRemovable)
			} else {
				b.WriteString(" (removable)")
			}
		} else {
			fmt.Fprintf(b, " (skipped: %s)", finding.SkipReason)
		}
	}
}

func appendScanDetails(b *strings.Builder, result *scanResult) {
	if len(result.Unverified) > 0 {
		fmt.Fprintf(b, "\nUnverified children: %d", len(result.Unverified))
		for i, issue := range result.Unverified {
			if i >= maxReportEntries {
				fmt.Fprintf(b, "\n- ... and %d more", len(result.Unverified)-maxReportEntries)
				break
			}
			fmt.Fprintf(b, "\n- %s in %s: %v", issue.ChildLabel, issue.ParentLabel, issue.Err)
		}
	}
	if len(result.Notes) > 0 {
		fmt.Fprintf(b, "\nNotes: %d", len(result.Notes))
		for i, note := range result.Notes {
			if i >= maxReportEntries {
				fmt.Fprintf(b, "\n- ... and %d more", len(result.Notes)-maxReportEntries)
				break
			}
			fmt.Fprintf(b, "\n- %s: %s", note.SpaceLabel, note.Reason)
		}
	}
}
