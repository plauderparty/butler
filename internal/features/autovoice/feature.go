// SPDX-License-Identifier: GPL-3.0-or-later

// Package autovoice maintains owner-configured ladders of shared MatrixRTC
// voice channels. Numbers are stable channel identities; owners may move and
// reorder channels without Butler undoing that placement.
package autovoice

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	emptyGrace      = time.Minute
	rescanInterval  = 5 * time.Minute
	maxLadderRooms  = 100
	maxManagedRooms = 500
)

type Feature struct {
	host  *framework.Host
	log   zerolog.Logger
	wake  chan struct{}
	now   func() time.Time
	cfg   *configStore
	moves *moveStore

	mu         sync.Mutex
	discoverMu sync.Mutex
	discovered map[id.RoomID]roomMarker
	scannedAt  time.Time
	emptySince map[id.RoomID]time.Time
}

func New() *Feature {
	return &Feature{
		now:        time.Now,
		discovered: make(map[id.RoomID]roomMarker),
		emptySince: make(map[id.RoomID]time.Time),
	}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Automatic voice channels",
		Description: "Maintain a numbered ladder of shared voice channels with one empty ready channel, while respecting manual placement and ordering.",
		Role:        framework.Owner,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	if host == nil {
		return nil
	}
	f.host = host
	f.log = host.Log()
	f.cfg = &configStore{docs: host.Documents(configNamespace)}
	f.moves = &moveStore{docs: host.Documents(moveNamespace)}
	f.wake = make(chan struct{}, 1)
	host.Subscribe(framework.Subscription{
		Name:    Key,
		Kinds:   framework.PresentationKinds(),
		Handler: func(context.Context, framework.Event) error { f.Wake(); return nil },
	})
	host.OnStart(f.run)
	for _, spec := range f.commands() {
		if err := host.Command(spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) Wake() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feature) run(ctx context.Context) {
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: 10 * time.Second,
		Initial:  time.Second,
		Debounce: 500 * time.Millisecond,
	}, func(cycleCtx context.Context) {
		if !f.host.Ready() {
			return
		}
		f.reconcileAll(cycleCtx)
	})
}

func (f *Feature) reconcileAll(ctx context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.processPendingMoves(ctx)
	configs, err := f.cfg.list(ctx)
	if err != nil {
		f.log.Warn().Err(err).Msg("failed to load automatic voice-channel configuration")
		return
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].RootID < configs[j].RootID })
	for _, cfg := range configs {
		if !cfg.Enabled {
			if err := f.drain(ctx, cfg); err != nil {
				f.log.Warn().Err(err).Str("space_id", cfg.RootID).Msg("automatic voice-channel drain failed; will retry")
			}
			continue
		}
		if err := f.reconcile(ctx, cfg); err != nil {
			f.log.Warn().Err(err).Str("space_id", cfg.RootID).Msg("automatic voice-channel reconciliation failed; will retry")
		}
	}
}

func (f *Feature) discover(ctx context.Context, force bool) (map[id.RoomID]roomMarker, error) {
	f.discoverMu.Lock()
	defer f.discoverMu.Unlock()
	if !force && f.now().Sub(f.scannedAt) < rescanInterval {
		return f.discovered, nil
	}
	found := make(map[id.RoomID]roomMarker)
	for _, roomID := range f.host.Rooms().IDs() {
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Kind() != framework.RoomTypeCall {
			continue
		}
		content, ok, err := f.host.Rooms().StateEvent(ctx, roomID, markerType, "")
		if err != nil {
			return nil, fmt.Errorf("read voice-channel marker: %w", err)
		}
		if !ok {
			continue
		}
		m, valid := parseMarker(content)
		if valid {
			if len(found) >= maxManagedRooms {
				return nil, fmt.Errorf("too many managed voice channels")
			}
			found[roomID] = m
		}
	}
	f.discovered = found
	f.scannedAt = f.now()
	for roomID := range f.emptySince {
		if _, ok := found[roomID]; !ok {
			delete(f.emptySince, roomID)
		}
	}
	return found, nil
}

// within reports whether target is root itself or a verified descendant.
func (f *Feature) within(ctx context.Context, root, target id.RoomID) (bool, error) {
	if root == "" || target == "" || f.host.Rooms().Protected(root) || f.host.Rooms().Protected(target) {
		return false, nil
	}
	if root == target {
		return true, nil
	}
	found := false
	complete := f.host.Spaces().Walk(ctx, root, func(item framework.WalkItem) bool {
		if item.Child.RoomID == target {
			found = true
			return false
		}
		return true
	})
	if !complete && !found {
		return false, fmt.Errorf("could not verify Space hierarchy")
	}
	return found, nil
}

func (f *Feature) parentsWithin(ctx context.Context, root, roomID id.RoomID) []id.RoomID {
	var out []id.RoomID
	for _, parent := range f.host.Spaces().Parents(roomID) {
		if parent.RoomID == root {
			out = append(out, parent.RoomID)
			continue
		}
		if ok, err := f.within(ctx, root, parent.RoomID); err == nil && ok {
			out = append(out, parent.RoomID)
		}
	}
	return out
}

func (f *Feature) ensureFresh(ctx context.Context, roomID id.RoomID) error {
	if f.host.Rooms().Fresh(roomID) {
		return nil
	}
	return f.host.Rooms().RefreshMetadata(ctx, roomID)
}

func (f *Feature) verifyLadder(ctx context.Context, cfg LadderConfig) (id.RoomID, error) {
	root, target := id.RoomID(cfg.RootID), id.RoomID(cfg.TargetID)
	if f.host.Rooms().Protected(root) || f.host.Rooms().Protected(target) {
		return "", framework.ErrProtectedRoom
	}
	if err := f.ensureFresh(ctx, root); err != nil {
		return "", fmt.Errorf("refresh root Space: %w", err)
	}
	if err := f.ensureFresh(ctx, target); err != nil {
		return "", fmt.Errorf("refresh target Space: %w", err)
	}
	rootInfo, ok := f.host.Rooms().Info(root)
	if !ok || rootInfo.Type != framework.RoomTypeSpace {
		return "", fmt.Errorf("configured root is no longer a Space")
	}
	targetInfo, ok := f.host.Rooms().Info(target)
	if !ok || targetInfo.Type != framework.RoomTypeSpace {
		return "", fmt.Errorf("configured destination is no longer a Space")
	}
	ok, err := f.within(ctx, root, target)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("configured destination is no longer inside the root Space")
	}
	return target, nil
}

type roomFact struct {
	ID         id.RoomID
	Marker     roomMarker
	Info       framework.RoomInfo
	Known      bool
	InUse      bool
	Frozen     bool
	EmptyFor   bool
	ValidLinks []id.RoomID
}

func (f *Feature) facts(ctx context.Context, root id.RoomID, markers map[id.RoomID]roomMarker) ([]roomFact, error) {
	ids := make([]id.RoomID, 0, len(markers))
	for roomID, m := range markers {
		if m.Ladder == string(root) {
			ids = append(ids, roomID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > maxLadderRooms {
		return nil, fmt.Errorf("this voice-channel ladder has too many rooms")
	}
	out := make([]roomFact, 0, len(ids))
	for _, roomID := range ids {
		fact := roomFact{ID: roomID, Marker: markers[roomID]}
		if err := f.ensureFresh(ctx, roomID); err != nil {
			fact.Known = false
			out = append(out, fact)
			continue
		}
		info, ok := f.host.Rooms().Info(roomID)
		if !ok || info.Membership != event.MembershipJoin {
			fact.Known = false
			out = append(out, fact)
			continue
		}
		fact.Info = info
		fact.Frozen = info.JoinRules.Rule == framework.JoinRuleInvite
		fact.Known = f.host.Rooms().Fresh(roomID)
		fact.ValidLinks = f.parentsWithin(ctx, root, roomID)
		if fact.Known {
			inUse := len(f.host.Rooms().ActiveCallMembers(roomID, f.now())) > 0
			for _, member := range f.host.Rooms().JoinedMembers(roomID) {
				if member != f.host.UserID() {
					inUse = true
					break
				}
			}
			fact.InUse = inUse
			if inUse {
				delete(f.emptySince, roomID)
			} else {
				since, ok := f.emptySince[roomID]
				if !ok {
					since = f.now()
					f.emptySince[roomID] = since
				}
				fact.EmptyFor = f.now().Sub(since) >= emptyGrace
			}
		}
		out = append(out, fact)
	}
	return out, nil
}

func (f *Feature) reconcile(ctx context.Context, cfg LadderConfig) error {
	target, err := f.verifyLadder(ctx, cfg)
	if err != nil {
		return err
	}
	markers, err := f.discover(ctx, false)
	if err != nil {
		return err
	}
	rooms, err := f.facts(ctx, id.RoomID(cfg.RootID), markers)
	if err != nil {
		return err
	}
	byID := make(map[id.RoomID]roomFact, len(rooms))
	for _, room := range rooms {
		byID[room.ID] = room
	}
	for _, room := range rooms {
		switch {
		case room.Frozen && room.Known && room.InUse:
			if err := f.restore(ctx, cfg, target, room); err != nil {
				return err
			}
		case room.Frozen && room.Known && room.EmptyFor:
			if err := f.retire(ctx, cfg, room); err != nil {
				return err
			}
		case room.Frozen:
			// Freezing is intentional and must never be treated as ready.
		case room.Known && room.InUse:
			// Occupied channels keep their identity and placement.
		}
	}

	planInput := make([]roomState, 0, len(rooms))
	for _, room := range rooms {
		planInput = append(planInput, roomState{
			ID: room.ID, Number: room.Marker.Number, Known: room.Known,
			InUse: room.InUse, Frozen: room.Frozen, EmptyFor: room.EmptyFor,
		})
	}
	plan := planLadder(planInput)
	if plan.ReadyRoom != "" {
		room := byID[plan.ReadyRoom]
		if len(room.ValidLinks) == 0 {
			if err := f.linkDefault(ctx, cfg, target, room.ID, nil); err != nil {
				return err
			}
		}
	}
	for _, roomID := range plan.Retire {
		room := byID[roomID]
		if err := f.retire(ctx, cfg, room); err != nil {
			return err
		}
	}
	if plan.Create {
		if err := f.createReady(ctx, cfg, target, plan.ReadyNumber, markers); err != nil {
			return err
		}
	}
	return nil
}

func (f *Feature) drain(ctx context.Context, cfg LadderConfig) error {
	markers, err := f.discover(ctx, false)
	if err != nil {
		return err
	}
	rooms, err := f.facts(ctx, id.RoomID(cfg.RootID), markers)
	if err != nil {
		return err
	}
	for _, room := range rooms {
		if room.Known && room.InUse {
			if room.Frozen {
				if err := f.restore(ctx, cfg, id.RoomID(cfg.TargetID), room); err != nil {
					return err
				}
			}
			continue
		}
		if room.Known && room.EmptyFor {
			if err := f.retire(ctx, cfg, room); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *Feature) restore(ctx context.Context, cfg LadderConfig, target id.RoomID, room roomFact) error {
	if err := f.host.Actions().SetRoomJoinRule(ctx, room.ID, framework.JoinRuleRestricted, id.RoomID(cfg.RootID)); err != nil {
		return fmt.Errorf("restore voice channel access: %w", err)
	}
	if len(room.ValidLinks) == 0 {
		return f.linkDefault(ctx, cfg, target, room.ID, nil)
	}
	return nil
}

func (f *Feature) retire(ctx context.Context, cfg LadderConfig, room roomFact) error {
	if err := f.host.Rooms().RefreshState(ctx, room.ID, ""); err != nil {
		return fmt.Errorf("refresh voice-channel occupancy: %w", err)
	}
	type linkRef struct {
		parent id.RoomID
		order  string
	}
	links := make([]linkRef, 0, len(room.ValidLinks))
	for _, parent := range room.ValidLinks {
		order := ""
		if child, ok := f.host.Spaces().Child(parent, room.ID); ok {
			order = child.Order
		}
		links = append(links, linkRef{parent: parent, order: order})
	}
	if err := f.host.Actions().SetRoomJoinRule(ctx, room.ID, framework.JoinRuleInvite); err != nil {
		return fmt.Errorf("freeze surplus voice channel: %w", err)
	}
	for _, link := range links {
		if err := f.host.Actions().RemoveSpaceLink(ctx, link.parent, room.ID); err != nil {
			return fmt.Errorf("unlink surplus voice channel: %w", err)
		}
	}
	// Recheck live occupancy immediately before leaving. A room with people in
	// it is restored rather than abandoned outside the Space.
	if err := f.host.Rooms().RefreshState(ctx, room.ID, ""); err != nil {
		return fmt.Errorf("refresh voice-channel occupancy: %w", err)
	}
	if len(f.host.Rooms().JoinedMembers(room.ID)) > 1 || len(f.host.Rooms().ActiveCallMembers(room.ID, f.now())) > 0 {
		if err := f.host.Actions().SetRoomJoinRule(ctx, room.ID, framework.JoinRuleRestricted, id.RoomID(cfg.RootID)); err != nil {
			return fmt.Errorf("restore voice channel access: %w", err)
		}
		for _, link := range links {
			if err := f.host.Actions().AddOrderedSpaceChild(ctx, link.parent, room.ID, link.order); err != nil {
				return fmt.Errorf("restore voice-channel link: %w", err)
			}
		}
		return nil
	}
	if err := f.host.Actions().Leave(ctx, room.ID, "automatic voice channel no longer needed"); err != nil {
		return fmt.Errorf("leave surplus voice channel: %w", err)
	}
	delete(f.emptySince, room.ID)
	delete(f.discovered, room.ID)
	return nil
}
