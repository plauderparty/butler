// SPDX-License-Identifier: GPL-3.0-or-later

// Package directory maintains the cached public room directory shown on the
// website. It is deliberately fail-closed: if public visibility cannot be
// verified, entries are not listed.
package directory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

// Reader is the read-only public directory API available to plugins and the
// website. It deliberately excludes override writes and refresh triggers.
type Reader interface {
	Current() *Snapshot
	Entry(id.RoomID) (*Entry, bool)
	SpaceBySlug(string) (*Entry, bool)
	RoomBySlug(string) (*Entry, bool)
	Members(id.RoomID, int) []string
}

// Entry is one public space, room or call room.
type Entry struct {
	RoomID      id.RoomID
	Alias       id.RoomAlias
	Name        string
	Topic       string
	AvatarURL   string
	Kind        string
	JoinRule    event.JoinRule
	MemberCount int
	Slug        string
	ParentID    id.RoomID
	Public      bool
	Listed      bool
	Hidden      bool
	ShowMembers bool
	Children    []*Entry
}

// Snapshot is an immutable view published after a successful refresh.
type Snapshot struct {
	Spaces     []*Entry
	Rooms      []*Entry
	ByID       map[id.RoomID]*Entry
	BySlug     map[string]*Entry
	FetchedAt  time.Time
	Error      string
	Available  bool
	Source     string
	TotalRooms int
}

// Service refreshes and caches the public directory.
type Service struct {
	bot *matrix.Bot
	app core.App
	bus *events.Bus
	log zerolog.Logger

	mu          sync.RWMutex
	snap        *Snapshot
	overrides   map[string]*override
	lastAttempt time.Time
	lastSuccess time.Time
	lastError   string
	refreshing  bool
	dirty       bool
	wake        chan struct{}

	onChange func()
}

type override struct {
	Hidden      bool
	ShowMembers bool
}

// New creates a directory service. Call Start after the Matrix client is up.
func New(bot *matrix.Bot, app core.App, log zerolog.Logger) *Service {
	return &Service{
		bot:       bot,
		app:       app,
		log:       log.With().Str("component", "directory").Logger(),
		wake:      make(chan struct{}, 1),
		overrides: make(map[string]*override),
	}
}

// SetOnChange registers a cache-invalidation callback for the web layer.
func (s *Service) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// Subscribe installs the state-change trigger on the internal event bus.
func (s *Service) Subscribe(bus *events.Bus) func() {
	if bus == nil {
		return func() {}
	}
	s.bus = bus
	return bus.Subscribe(events.Subscription{
		Plugin: "directory",
		System: true,
		Kinds: []events.Kind{
			events.KindState,
			events.KindMember,
			events.KindSpaceChild,
			events.KindRoomUpgrade,
		},
		Handler: func(context.Context, events.Event) error {
			s.Trigger()
			return nil
		},
	})
}

// Start runs the periodic refresher. The initial refresh happens in the
// background so slow homeservers never delay startup.
func (s *Service) Start(ctx context.Context) {
	go s.run(ctx)
}

func (s *Service) run(ctx context.Context) {
	s.Trigger()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
		s.refreshIfDue(ctx)
	}
}

// Trigger asks the background worker to refresh soon.
func (s *Service) Trigger() {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) refreshIfDue(ctx context.Context) {
	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		return
	}
	s.mu.Lock()
	last := s.lastSuccess
	refreshing := s.refreshing
	dirty := s.dirty
	s.dirty = false
	s.mu.Unlock()
	if refreshing {
		return
	}
	due := last.IsZero() || time.Since(last) >= time.Duration(settings.DirectoryRefreshSeconds)*time.Second
	if !due && !dirty {
		return
	}
	_ = s.Refresh(ctx)
}

// Refresh performs one directory fetch. Concurrent calls are coalesced.
func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	if s.refreshing {
		s.mu.Unlock()
		return nil
	}
	s.refreshing = true
	s.lastAttempt = time.Now()
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.refreshing = false
		s.mu.Unlock()
	}()

	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		s.publish(&Snapshot{Available: false, Error: "directory is disabled"})
		return nil
	}
	if s.bot.Client() == nil {
		return s.fail(fmt.Errorf("matrix client is not connected"))
	}

	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	snap, err := s.build(ctx, settings)
	if err != nil {
		return s.fail(err)
	}
	s.publish(snap)
	return nil
}

func (s *Service) publish(snap *Snapshot) {
	s.mu.Lock()
	s.snap = snap
	if snap.Available {
		s.lastSuccess = snap.FetchedAt
		s.lastError = ""
	} else if snap.Error != "" {
		s.lastError = snap.Error
	}
	onChange := s.onChange
	bus := s.bus
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
	if bus != nil && snap.Available {
		bus.Publish(context.Background(), events.Event{
			Kind:      events.KindDirectorySync,
			Timestamp: snap.FetchedAt,
		})
	}
}

func (s *Service) fail(err error) error {
	s.log.Warn().Err(err).Msg("public directory refresh failed")
	s.mu.Lock()
	s.lastError = err.Error()
	// Fail closed: a failed refresh means the current visibility set is no
	// longer verified. The next successful refresh replaces this snapshot.
	s.snap = &Snapshot{Available: false, Error: err.Error()}
	onChange := s.onChange
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
	return err
}

// Current returns a snapshot only while it is fresh enough to trust.
func (s *Service) Current() *Snapshot {
	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		return &Snapshot{Available: false, Error: "directory is disabled"}
	}
	s.mu.RLock()
	snap := s.snap
	lastError := s.lastError
	lastSuccess := s.lastSuccess
	s.mu.RUnlock()

	if snap == nil || !snap.Available {
		s.Trigger()
		return &Snapshot{Available: false, Error: firstNonEmpty(lastError, "directory is warming up")}
	}
	age := time.Since(lastSuccess)
	if age > time.Duration(settings.DirectoryStaleSeconds)*time.Second {
		s.Trigger()
		return &Snapshot{Available: false, Error: "directory data is stale"}
	}
	if age > time.Duration(settings.DirectoryRefreshSeconds)*time.Second {
		s.Trigger()
	}
	return snap
}

// Status returns diagnostic information for admins.
func (s *Service) Status() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	spaces, rooms := 0, 0
	if s.snap != nil {
		spaces = len(s.snap.Spaces)
		rooms = len(s.snap.Rooms)
	}
	return map[string]any{
		"last_attempt":   s.lastAttempt,
		"last_success":   s.lastSuccess,
		"last_error":     s.lastError,
		"refreshing":     s.refreshing,
		"has_snapshot":   s.snap != nil && s.snap.Available,
		"space_count":    spaces,
		"room_count":     rooms,
		"override_count": len(s.overrides),
	}
}

// Entry returns one entry from the current snapshot.
func (s *Service) Entry(roomID id.RoomID) (*Entry, bool) {
	snap := s.Current()
	if snap == nil || !snap.Available {
		return nil, false
	}
	e, ok := snap.ByID[roomID]
	return e, ok
}

// SpaceBySlug looks up a space page. It uses the freshness-checked snapshot,
// so stale or failed directory data cannot be served through a detail page.
func (s *Service) SpaceBySlug(slug string) (*Entry, bool) {
	snap := s.Current()
	if snap == nil || !snap.Available {
		return nil, false
	}
	e, ok := snap.BySlug[slug]
	return e, ok && e.Kind == pb.RoomTypeSpace
}

// RoomBySlug looks up a room page.
func (s *Service) RoomBySlug(slug string) (*Entry, bool) {
	snap := s.Current()
	if snap == nil || !snap.Available {
		return nil, false
	}
	e, ok := snap.BySlug[slug]
	return e, ok && e.Kind != pb.RoomTypeSpace
}

// Members returns joined display names for a room when member visibility was
// explicitly enabled. The caller must have checked Entry.ShowMembers.
func (s *Service) Members(roomID id.RoomID, limit int) []string {
	if entry, ok := s.Entry(roomID); !ok || !entry.Listed || !entry.ShowMembers {
		return nil
	}
	if limit <= 0 {
		limit = 100
	}
	records, err := s.app.FindRecordsByFilter(pb.CollectionRoomMembers,
		"room_id = {:room} && membership = {:joined}", "display_name", limit, 0,
		map[string]any{"room": string(roomID), "joined": "join"})
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(records))
	for _, rec := range records {
		name := rec.GetString(pb.FieldDisplayName)
		if name == "" {
			name = rec.GetString(pb.FieldUserID)
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// SetHidden stores an owner/admin visibility override.
func (s *Service) SetHidden(ctx context.Context, subjectType, subjectID string, hidden bool, actor string) error {
	rec, err := s.overrideRecord(subjectType, subjectID)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldHidden, hidden)
	rec.Set(pb.FieldUpdatedBy, actor)
	if err := s.app.Save(rec); err != nil {
		return err
	}
	s.applyOverride(subjectID, &hidden, nil)
	s.Trigger()
	return nil
}

// SetShowMembers stores a member-name visibility override.
func (s *Service) SetShowMembers(ctx context.Context, subjectType, subjectID string, show bool, actor string) error {
	rec, err := s.overrideRecord(subjectType, subjectID)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldShowMembers, show)
	rec.Set(pb.FieldUpdatedBy, actor)
	if err := s.app.Save(rec); err != nil {
		return err
	}
	s.applyOverride(subjectID, nil, &show)
	s.Trigger()
	return nil
}

// applyOverride updates the in-memory snapshot immediately so a visibility
// change is not visible for another refresh interval. The next full refresh
// remains authoritative.
func (s *Service) applyOverride(subjectID string, hidden, show *bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.overrides == nil {
		s.overrides = make(map[string]*override)
	}
	o := s.overrides[subjectID]
	if o == nil {
		o = &override{}
		s.overrides[subjectID] = o
	}
	if hidden != nil {
		o.Hidden = *hidden
	}
	if show != nil {
		o.ShowMembers = *show
	}
	if s.snap == nil {
		return
	}
	e := s.snap.ByID[id.RoomID(subjectID)]
	if e == nil {
		return
	}
	// Publish a cloned snapshot. Readers may hold the previous pointer, so
	// mutating entries in place would race with an in-flight web render.
	next := cloneSnapshot(s.snap)
	e = next.ByID[id.RoomID(subjectID)]
	if e == nil {
		return
	}
	if hidden != nil {
		e.Hidden = *hidden
		e.Listed = e.Public && !e.Hidden
		if e.Kind == pb.RoomTypeSpace {
			for _, child := range e.Children {
				child.Hidden = *hidden
				child.Listed = child.Public && !child.Hidden
			}
		}
	}
	if show != nil {
		e.ShowMembers = *show
		if e.Kind == pb.RoomTypeSpace && e.Listed {
			for _, child := range e.Children {
				child.ShowMembers = *show
			}
		}
	}
	s.snap = next
	if s.onChange != nil {
		s.onChange()
	}
}

func cloneSnapshot(src *Snapshot) *Snapshot {
	out := &Snapshot{
		FetchedAt:  src.FetchedAt,
		Error:      src.Error,
		Available:  src.Available,
		Source:     src.Source,
		TotalRooms: src.TotalRooms,
		ByID:       make(map[id.RoomID]*Entry, len(src.ByID)),
		BySlug:     make(map[string]*Entry, len(src.BySlug)),
	}
	var clone func(*Entry) *Entry
	clone = func(e *Entry) *Entry {
		c := *e
		c.Children = make([]*Entry, 0, len(e.Children))
		for _, child := range e.Children {
			c.Children = append(c.Children, clone(child))
		}
		return &c
	}
	for _, space := range src.Spaces {
		c := clone(space)
		out.Spaces = append(out.Spaces, c)
		out.ByID[c.RoomID] = c
		out.BySlug[c.Slug] = c
		for _, child := range c.Children {
			out.ByID[child.RoomID] = child
			out.BySlug[child.Slug] = child
		}
	}
	for _, room := range src.Rooms {
		c := clone(room)
		out.Rooms = append(out.Rooms, c)
		out.ByID[c.RoomID] = c
		out.BySlug[c.Slug] = c
	}
	// Include any entries not reached through the top-level lists (defensive:
	// hidden or child-only entries still need lookups).
	for roomID, e := range src.ByID {
		if _, ok := out.ByID[roomID]; ok {
			continue
		}
		c := clone(e)
		out.ByID[c.RoomID] = c
		out.BySlug[c.Slug] = c
	}
	return out
}

// Override returns the persisted visibility override.
func (s *Service) Override(subjectID string) (hidden, showMembers bool, exists bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.overrides[subjectID]
	if !ok {
		return false, false, false
	}
	return o.Hidden, o.ShowMembers, true
}

func (s *Service) overrideRecord(subjectType, subjectID string) (*core.Record, error) {
	rec, err := s.app.FindFirstRecordByFilter(pb.CollectionDirectoryOverrides,
		"subject_id = {:id}", map[string]any{"id": subjectID})
	if err == nil {
		rec.Set(pb.FieldSubjectType, subjectType)
		return rec, nil
	}
	collection, err := s.app.FindCollectionByNameOrId(pb.CollectionDirectoryOverrides)
	if err != nil {
		return nil, err
	}
	rec = core.NewRecord(collection)
	rec.Set(pb.FieldSubjectType, subjectType)
	rec.Set(pb.FieldSubjectID, subjectID)
	return rec, nil
}

func (s *Service) build(ctx context.Context, settings pb.Settings) (*Snapshot, error) {
	public, err := s.fetchPublicRooms(ctx, settings)
	if err != nil {
		return nil, err
	}
	overrides, err := s.loadOverrides()
	if err != nil {
		return nil, err
	}

	snap := &Snapshot{
		ByID:       make(map[id.RoomID]*Entry, len(public)),
		BySlug:     make(map[string]*Entry, len(public)),
		FetchedAt:  time.Now(),
		Available:  true,
		Source:     "matrix-public-directory",
		TotalRooms: len(public),
	}

	for roomID, info := range public {
		if settings.DirectoryRequireJoined {
			if room, ok := s.bot.RoomInfo(roomID); !ok || room.Membership != event.MembershipJoin {
				continue
			}
		}
		e := entryFromPublic(roomID, info, s.bot)
		snap.ByID[roomID] = e
		snap.BySlug[e.Slug] = e
	}

	// Public spaces are communities. For spaces the bot has joined, fetch the
	// hierarchy and attach only children that are also publicly listed.
	spaceIDs := make([]id.RoomID, 0)
	for roomID, e := range snap.ByID {
		if e.Kind == pb.RoomTypeSpace {
			spaceIDs = append(spaceIDs, roomID)
		}
	}
	sort.Slice(spaceIDs, func(i, j int) bool { return string(spaceIDs[i]) < string(spaceIDs[j]) })
	if len(spaceIDs) > 50 {
		// Hierarchy calls are the expensive part of a refresh. The limit keeps
		// a hostile or very large public directory from pinning the bot.
		spaceIDs = spaceIDs[:50]
	}
	claimed := make(map[id.RoomID]struct{})
	for _, spaceID := range spaceIDs {
		space := snap.ByID[spaceID]
		children, err := s.fetchHierarchy(ctx, spaceID, snap.ByID)
		if err != nil {
			s.log.Debug().Err(err).Str("space_id", string(spaceID)).Msg("hierarchy unavailable")
		}
		for _, child := range children {
			child.ParentID = spaceID
			space.Children = append(space.Children, child)
			claimed[child.RoomID] = struct{}{}
		}
	}

	for roomID, e := range snap.ByID {
		if e.Kind == pb.RoomTypeSpace {
			continue
		}
		if _, inSpace := claimed[roomID]; inSpace {
			continue
		}
		snap.Rooms = append(snap.Rooms, e)
	}
	for _, e := range snap.ByID {
		if e.Kind == pb.RoomTypeSpace {
			snap.Spaces = append(snap.Spaces, e)
		}
	}

	// Apply visibility overrides. A hidden space hides all of its children on
	// this website, regardless of the child's own state.
	for _, space := range snap.Spaces {
		o := overrides[string(space.RoomID)]
		if o != nil && o.Hidden {
			space.Hidden = true
		}
		if o != nil {
			space.ShowMembers = o.ShowMembers
		} else if settings.DirectoryShowMemberNames {
			space.ShowMembers = true
		}
		space.Listed = space.Public && !space.Hidden
		if !space.Listed {
			for _, child := range space.Children {
				child.Hidden = true
				child.Listed = false
			}
		} else if space.ShowMembers {
			for _, child := range space.Children {
				child.ShowMembers = true
			}
		}
	}
	for _, e := range snap.ByID {
		if e.Kind == pb.RoomTypeSpace {
			continue
		}
		o := overrides[string(e.RoomID)]
		if o != nil {
			e.Hidden = o.Hidden
			e.ShowMembers = o.ShowMembers
		} else if settings.DirectoryShowMemberNames {
			e.ShowMembers = true
		}
		e.Listed = e.Public && !e.Hidden
	}

	// A hidden parent space also hides descendants that were not part of the
	// fetched hierarchy but are known through the space_children mirror. Iterate
	// to a fixed point so hiding a grandparent also hides nested rooms.
	edges := s.loadParentEdges()
	changed := true
	for changed {
		changed = false
		for child, parents := range edges {
			e := snap.ByID[child]
			if e == nil || e.Hidden {
				continue
			}
			for _, parent := range parents {
				if p := snap.ByID[parent]; p != nil && p.Hidden {
					e.Hidden = true
					e.Listed = false
					changed = true
					break
				}
			}
		}
	}

	sort.Slice(snap.Spaces, func(i, j int) bool {
		return strings.ToLower(snap.Spaces[i].Name) < strings.ToLower(snap.Spaces[j].Name)
	})
	for _, space := range snap.Spaces {
		sort.Slice(space.Children, func(i, j int) bool {
			if space.Children[i].Kind != space.Children[j].Kind {
				return space.Children[i].Kind < space.Children[j].Kind
			}
			return strings.ToLower(space.Children[i].Name) < strings.ToLower(space.Children[j].Name)
		})
	}
	sort.Slice(snap.Rooms, func(i, j int) bool {
		return strings.ToLower(snap.Rooms[i].Name) < strings.ToLower(snap.Rooms[j].Name)
	})
	return snap, nil
}

func (s *Service) fetchPublicRooms(ctx context.Context, settings pb.Settings) (map[id.RoomID]*mautrix.PublicRoomInfo, error) {
	client := s.bot.Client()
	if client == nil {
		return nil, fmt.Errorf("matrix client is not connected")
	}
	out := make(map[id.RoomID]*mautrix.PublicRoomInfo)
	since := ""
	for page := 0; page < 30; page++ {
		resp, err := client.PublicRooms(ctx, &mautrix.ReqPublicRooms{Limit: 200, Since: since})
		if err != nil {
			return nil, fmt.Errorf("public rooms page %d: %w", page, err)
		}
		for _, info := range resp.Chunk {
			if info == nil || info.RoomID == "" {
				continue
			}
			if info.JoinRule != "" && info.JoinRule != event.JoinRulePublic {
				continue
			}
			if info.JoinRule == "" {
				// The server did not tell us how to join. Fail closed.
				continue
			}
			// Live state is fresher than the public directory for joined rooms.
			if room, ok := s.bot.RoomInfo(info.RoomID); ok &&
				room.JoinRule != "" && room.JoinRule != event.JoinRulePublic {
				continue
			}
			if !settings.DirectoryIncludeRemote && !sameServer(info.RoomID, s.bot.UserID()) {
				continue
			}
			out[info.RoomID] = info
		}
		since = resp.NextBatch
		if since == "" {
			break
		}
	}
	if settings.DirectoryMaxEntries > 0 && len(out) > settings.DirectoryMaxEntries {
		out = limitPublicRooms(out, settings.DirectoryMaxEntries)
	}
	return out, nil
}

func limitPublicRooms(in map[id.RoomID]*mautrix.PublicRoomInfo, max int) map[id.RoomID]*mautrix.PublicRoomInfo {
	spaces := make([]id.RoomID, 0)
	rooms := make([]id.RoomID, 0)
	for roomID, info := range in {
		if isSpaceType(string(info.RoomType)) {
			spaces = append(spaces, roomID)
		} else {
			rooms = append(rooms, roomID)
		}
	}
	sort.Slice(spaces, func(i, j int) bool { return string(spaces[i]) < string(spaces[j]) })
	sort.Slice(rooms, func(i, j int) bool { return string(rooms[i]) < string(rooms[j]) })
	out := make(map[id.RoomID]*mautrix.PublicRoomInfo, max)
	for _, roomID := range append(spaces, rooms...) {
		if len(out) >= max {
			break
		}
		out[roomID] = in[roomID]
	}
	return out
}

func isSpaceType(roomType string) bool {
	return roomType == string(event.RoomTypeSpace) || roomType == "org.matrix.msc1772.space"
}

func (s *Service) loadParentEdges() map[id.RoomID][]id.RoomID {
	records, err := s.app.FindAllRecords(pb.CollectionSpaceChildren)
	if err != nil {
		return nil
	}
	out := make(map[id.RoomID][]id.RoomID, len(records))
	for _, rec := range records {
		if rec.GetString(pb.FieldJoinStatus) == pb.JoinStatusLeft {
			continue
		}
		child := id.RoomID(rec.GetString(pb.FieldChildID))
		parent := id.RoomID(rec.GetString(pb.FieldSpaceID))
		if child == "" || parent == "" {
			continue
		}
		out[child] = append(out[child], parent)
	}
	return out
}

func (s *Service) fetchHierarchy(ctx context.Context, spaceID id.RoomID, public map[id.RoomID]*Entry) ([]*Entry, error) {
	depth := 3
	from := ""
	var out []*Entry
	seen := make(map[id.RoomID]struct{})
	for page := 0; page < 5; page++ {
		resp, err := s.bot.Client().Hierarchy(ctx, spaceID, &mautrix.ReqHierarchy{
			Limit:    200,
			MaxDepth: &depth,
			From:     from,
		})
		if err != nil {
			return out, err
		}
		for _, child := range resp.Rooms {
			if child == nil {
				continue
			}
			e, ok := public[child.RoomID]
			if !ok || !e.Public || e.Kind == pb.RoomTypeSpace {
				continue
			}
			if _, dup := seen[child.RoomID]; dup {
				continue
			}
			seen[child.RoomID] = struct{}{}
			out = append(out, e)
		}
		from = resp.NextBatch
		if from == "" {
			break
		}
	}
	return out, nil
}

func (s *Service) loadOverrides() (map[string]*override, error) {
	records, err := s.app.FindAllRecords(pb.CollectionDirectoryOverrides)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*override, len(records))
	for _, rec := range records {
		out[rec.GetString(pb.FieldSubjectID)] = &override{
			Hidden:      rec.GetBool(pb.FieldHidden),
			ShowMembers: rec.GetBool(pb.FieldShowMembers),
		}
	}
	s.mu.Lock()
	s.overrides = out
	s.mu.Unlock()
	return out, nil
}

func entryFromPublic(roomID id.RoomID, info *mautrix.PublicRoomInfo, bot *matrix.Bot) *Entry {
	kind := pb.RoomTypeRoom
	switch {
	case isSpaceType(string(info.RoomType)):
		kind = pb.RoomTypeSpace
	case string(info.RoomType) == "org.matrix.msc3417.call":
		kind = pb.RoomTypeCall
	}
	name := info.Name
	topic := info.Topic
	alias := info.CanonicalAlias
	memberCount := info.NumJoinedMembers
	if bot != nil {
		if room, ok := bot.RoomInfo(roomID); ok {
			if name == "" {
				name = room.Name
			}
			if topic == "" {
				topic = room.Topic
			}
			if alias == "" {
				alias = room.Alias
			}
			if memberCount == 0 {
				memberCount = room.MemberCount
			}
			if kind == pb.RoomTypeRoom && room.Kind() != pb.RoomTypeRoom {
				kind = room.Kind()
			}
		}
	}
	if name == "" {
		name = string(roomID)
	}
	avatarURL := ""
	if bot != nil {
		avatarURL = MediaThumbnailURL(string(info.AvatarURL), bot.Config().Matrix.HomeserverURL, 96, 96)
	}
	return &Entry{
		RoomID:      roomID,
		Alias:       alias,
		Name:        name,
		Topic:       topic,
		AvatarURL:   avatarURL,
		Kind:        kind,
		JoinRule:    info.JoinRule,
		MemberCount: memberCount,
		Slug:        Slug(roomID),
		Public:      true,
	}
}

// Slug is a stable, opaque page identifier derived from the room ID.
func Slug(roomID id.RoomID) string {
	sum := sha256.Sum256([]byte(roomID))
	return hex.EncodeToString(sum[:8])
}

// MatrixToLink returns a client-independent link for a room.
func MatrixToLink(roomID id.RoomID, alias id.RoomAlias) string {
	if alias != "" {
		return "https://matrix.to/#/" + string(alias)
	}
	return "https://matrix.to/#/" + string(roomID)
}

// MediaThumbnailURL converts an mxc:// URI into an HTTP thumbnail URL on the
// bot's homeserver. Unknown or malformed URIs return an empty string so the
// template can use an initial-letter fallback instead of a broken image.
func MediaThumbnailURL(mxc, homeserver string, width, height int) string {
	if mxc == "" || homeserver == "" || !strings.HasPrefix(mxc, "mxc://") {
		return ""
	}
	rest := strings.TrimPrefix(mxc, "mxc://")
	idx := strings.Index(rest, "/")
	if idx <= 0 || idx == len(rest)-1 {
		return ""
	}
	server := rest[:idx]
	mediaID := rest[idx+1:]
	base := strings.TrimRight(homeserver, "/")
	return base + "/_matrix/media/v3/thumbnail/" + url.PathEscape(server) + "/" + url.PathEscape(mediaID) +
		"?width=" + url.QueryEscape(fmt.Sprint(width)) + "&height=" + url.QueryEscape(fmt.Sprint(height)) + "&method=crop"
}

// MatrixURL is the matrix.to link for an entry.
func (e *Entry) MatrixURL() string { return MatrixToLink(e.RoomID, e.Alias) }

// KindLabel is a human-readable room kind.
func (e *Entry) KindLabel() string {
	switch e.Kind {
	case pb.RoomTypeSpace:
		return "Space"
	case pb.RoomTypeCall:
		return "Voice / call"
	default:
		return "Room"
	}
}

// IconClass returns the Font Awesome icon for the entry kind.
func (e *Entry) IconClass() string {
	switch e.Kind {
	case pb.RoomTypeSpace:
		return "fa-solid fa-users"
	case pb.RoomTypeCall:
		return "fa-solid fa-video"
	default:
		return "fa-solid fa-comments"
	}
}

// Initial returns the first display letter for avatar fallbacks.
func (e *Entry) Initial() string {
	r := []rune(strings.TrimSpace(e.Name))
	if len(r) == 0 {
		return "#"
	}
	return strings.ToUpper(string(r[0]))
}

// ChannelCount returns the number of publicly listed children.
func (e *Entry) ChannelCount() int {
	n := 0
	for _, child := range e.Children {
		if child.Listed {
			n++
		}
	}
	return n
}

func sameServer(roomID id.RoomID, userID id.UserID) bool {
	return serverOf(string(roomID)) == serverOf(string(userID))
}

func serverOf(raw string) string {
	if idx := strings.LastIndex(raw, ":"); idx >= 0 {
		return raw[idx+1:]
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
