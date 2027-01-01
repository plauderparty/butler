// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicsite owns the optional, cached public directory snapshot and
// render cache invalidation. Its data provider is a feature; this package has
// no knowledge of how publication is configured.
package publicsite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rs/zerolog"
	"golang.org/x/text/unicode/norm"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

// ErrWaitingForMatrix marks the expected startup state before Butler has
// reconciled its room cache from the homeserver. It is a transient, fail-closed
// condition rather than a directory failure.
var ErrWaitingForMatrix = errors.New("public directory is waiting for Matrix room reconciliation")

// Participant is a display-only, room-scoped call participant. Matrix user,
// device and call identifiers deliberately never enter the public snapshot.
type Participant struct {
	Name     string
	JoinedAt time.Time
}

type Entry struct {
	RoomID  id.RoomID
	Aliases []id.RoomAlias
	Name    string
	Topic   string
	Kind    string
	// Order is the parent Space's m.space.child order value. Empty sorts after
	// ordered children, matching Matrix clients.
	Order        string
	MemberCount  int
	Participants []Participant
	ActivePeople int
	Slug         string
	Anchor       string
	Public       bool
	Children     []*Entry
	MatrixURL    string
	IconClass    string
	Initial      string
	AvatarURL    string
	ChannelCount int
}

// Target identifies a resolved public page and the entry within it. Entry is
// the requested Space, which may be a sub-Space of Community.
// IsSpace reports whether the entry is a Matrix Space. It is also used by
// templates so presentation code has one definition of the Space kind.
func (e *Entry) IsSpace() bool {
	return e != nil && e.Kind == pb.RoomTypeSpace
}

type Target struct {
	Community *Entry
	Entry     *Entry
}

type Snapshot struct {
	Communities []*Entry
	// Rooms are standalone public rooms that are not inside any Space.
	Rooms      []*Entry
	bySlug     map[string]*Entry
	FetchedAt  time.Time
	NextExpiry time.Time
	Error      string
	Available  bool
	Total      int

	byRoom   map[id.RoomID]Target
	byOpaque map[string]Target
	byAlias  map[string]Target
	byName   map[string]Target
}

// Provider builds an unindexed snapshot. Service.Refresh is the single place
// that sorts entries and assigns slugs/lookup indexes before publishing.
type Provider interface {
	Build(context.Context) (*Snapshot, error)
}

type Service struct {
	bot      *matrix.Bot
	log      zerolog.Logger
	provider Provider
	avatars  *avatarManager

	mu          sync.RWMutex
	snap        *Snapshot
	lastSuccess time.Time
	lastError   string
	lastAttempt time.Time
	refreshing  bool
	dirty       bool
	generation  uint64
	wake        chan struct{}
	onChange    func()
	wg          sync.WaitGroup
}

func New(bot *matrix.Bot, dataDir string, log zerolog.Logger) *Service {
	s := &Service{
		bot: bot, log: log.With().Str("component", "publicsite").Logger(),
		wake: make(chan struct{}, 1),
	}
	var download avatarDownloadFunc
	if bot != nil {
		download = bot.DownloadMedia
	}
	s.avatars = newAvatarManager(dataDir, download, s.Trigger, s.log)
	return s
}

func (s *Service) SetProvider(p Provider) {
	s.mu.Lock()
	s.provider = p
	s.mu.Unlock()
}

// Generation increments whenever the published snapshot changes. Consumers
// use it to reject cache entries rendered from an older snapshot.
func (s *Service) Generation() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.generation
}
func (s *Service) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Service) Start(ctx context.Context) {
	s.avatars.start(ctx)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.run(ctx)
	}()
}

// Wait blocks until the refresh and avatar workers have returned after
// cancellation.
func (s *Service) Wait() {
	s.wg.Wait()
	s.avatars.wait()
}

func (s *Service) Trigger() {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	s.Trigger()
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

func (s *Service) refreshIfDue(ctx context.Context) {
	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		s.publishUnavailable("public directory is disabled")
		return
	}
	if !s.startRefresh(settings, true) {
		return
	}
	_ = s.executeRefresh(ctx)
}

func (s *Service) Refresh(ctx context.Context) error {
	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		s.publishUnavailable("public directory is disabled")
		return nil
	}
	if s.provider == nil {
		s.publishUnavailable("public directory provider unavailable")
		return nil
	}
	if !s.startRefresh(settings, false) {
		return nil
	}
	return s.executeRefresh(ctx)
}

func (s *Service) startRefresh(settings pb.Settings, checkDue bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshing || s.provider == nil {
		return false
	}
	if checkDue {
		now := time.Now()
		due := s.dirty || s.lastSuccess.IsZero() || now.Sub(s.lastSuccess) >= time.Duration(settings.DirectoryRefreshSeconds)*time.Second
		if !due && s.snap != nil && !s.snap.NextExpiry.IsZero() && !now.Before(s.snap.NextExpiry) {
			due = true
		}
		if !due {
			return false
		}
	}
	s.dirty = false
	s.refreshing = true
	s.lastAttempt = time.Now()
	return true
}

func (s *Service) executeRefresh(ctx context.Context) error {
	defer func() {
		s.mu.Lock()
		s.refreshing = false
		s.mu.Unlock()
	}()
	settings := s.bot.Settings()
	if s.provider == nil || !settings.DirectoryEnabled {
		s.publishUnavailable("public directory is disabled")
		return nil
	}
	buildCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	snap, err := s.provider.Build(buildCtx)
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return s.fail(err)
	}
	if snap == nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return s.fail(errors.New("public directory provider returned no snapshot"))
	}
	SortAndIndex(snap)
	if limitSnapshot(snap, settings.DirectoryMaxEntries) {
		SortAndIndex(snap)
	}
	desiredAvatars := s.avatars.attach(snap, s.avatarSource)
	snap.FetchedAt = time.Now()
	snap.Available = true
	s.publish(snap)
	s.avatars.syncPublished(desiredAvatars)
	return nil
}

func (s *Service) avatarSource(roomID id.RoomID) (string, bool) {
	if s.bot == nil {
		return "", false
	}
	info, ok := s.bot.RoomInfo(roomID)
	if !ok || info.AvatarURL == "" {
		return "", false
	}
	return string(info.AvatarURL), true
}

// OpenAvatar returns a cached public avatar only while the current, fresh
// public snapshot references exactly that token and digest.
func (s *Service) OpenAvatar(token, digest string) (*os.File, error) {
	if !validAvatarToken(token) || !validAvatarDigest(digest) {
		return nil, os.ErrNotExist
	}
	snap := s.Current()
	if snap == nil || !snap.Available {
		return nil, os.ErrNotExist
	}
	target, ok := snap.byOpaque[token]
	if !ok || target.Entry == nil || target.Entry.AvatarURL != avatarPublicPath(token, digest) {
		return nil, os.ErrNotExist
	}
	return s.avatars.open(token, digest)
}

// limitSnapshot caps the number of published entries in place. It returns
// true when entries were removed so the caller can refresh indexes.
func limitSnapshot(snap *Snapshot, maxEntries int) bool {
	if snap == nil || maxEntries <= 0 {
		return false
	}
	count := 0
	removed := false
	var keep func([]*Entry) []*Entry
	keep = func(entries []*Entry) []*Entry {
		out := make([]*Entry, 0, len(entries))
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			if count >= maxEntries {
				removed = true
				break
			}
			count++
			entry.Children = keep(entry.Children)
			out = append(out, entry)
		}
		return out
	}
	snap.Communities = keep(snap.Communities)
	snap.Rooms = keep(snap.Rooms)
	return removed
}

func (s *Service) publish(snap *Snapshot) {
	s.mu.Lock()
	s.snap = snap
	s.generation++
	if snap.Available {
		s.lastSuccess = snap.FetchedAt
		s.lastError = ""
	} else if snap.Error != "" {
		s.lastError = snap.Error
	}
	onChange := s.onChange
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

func (s *Service) publishUnavailable(message string) {
	s.mu.Lock()
	if s.snap != nil && !s.snap.Available && s.snap.Error == message {
		s.lastError = message
		s.mu.Unlock()
		return
	}
	s.lastError = message
	s.snap = &Snapshot{Available: false, Error: message}
	s.generation++
	onChange := s.onChange
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

func (s *Service) fail(err error) error {
	if errors.Is(err, ErrWaitingForMatrix) {
		s.log.Debug().Err(err).Msg("public directory refresh deferred")
	} else {
		s.log.Warn().Err(err).Msg("public directory refresh failed")
	}
	s.publishUnavailable(err.Error())
	return err
}

func (s *Service) Current() *Snapshot {
	settings := s.bot.Settings()
	if !settings.DirectoryEnabled {
		return &Snapshot{Available: false, Error: "public directory is disabled"}
	}
	s.mu.RLock()
	snap := s.snap
	lastError := s.lastError
	lastSuccess := s.lastSuccess
	s.mu.RUnlock()
	if snap == nil || !snap.Available {
		s.Trigger()
		if lastError == "" {
			lastError = "public directory is warming up"
		}
		return &Snapshot{Available: false, Error: lastError}
	}
	age := time.Since(lastSuccess)
	if age > time.Duration(settings.DirectoryStaleSeconds)*time.Second {
		s.Trigger()
		return &Snapshot{Available: false, Error: "public directory data is stale"}
	}
	if age > time.Duration(settings.DirectoryRefreshSeconds)*time.Second {
		s.Trigger()
	}
	return snap
}

func (s *Service) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := Status{Refreshing: s.refreshing, LastError: s.lastError, LastAttempt: s.lastAttempt, LastSuccess: s.lastSuccess}
	if s.snap != nil {
		st.Available = s.snap.Available
		st.Communities = len(s.snap.Communities)
		st.Rooms = len(s.snap.Rooms)
		st.Entries = s.snap.Total
	}
	return st
}

type Status struct {
	Available   bool
	Communities int
	Rooms       int
	Entries     int
	Refreshing  bool
	LastError   string
	LastAttempt time.Time
	LastSuccess time.Time
}

// OpaqueID is the stable room token used for anchors and accepted alongside
// readable community slugs without changing when names or aliases change.
func OpaqueID(roomID id.RoomID) string {
	sum := sha256.Sum256([]byte(roomID))
	return hex.EncodeToString(sum[:6])
}

func enrichEntry(e *Entry) {
	if e == nil {
		return
	}
	e.MatrixURL = "https://matrix.to/#/" + string(e.RoomID)
	e.Anchor = OpaqueID(e.RoomID)
	e.Initial = initial(e.Name)
	switch e.Kind {
	case pb.RoomTypeSpace:
		e.IconClass = "fa-solid fa-people-group"
	case pb.RoomTypeCall:
		e.IconClass = "fa-solid fa-phone"
	default:
		e.IconClass = "fa-solid fa-hashtag"
	}
}

// SortAndIndex orders the public forest, assigns one canonical readable slug
// to each top-level community and builds all fail-closed resolver indexes.
func SortAndIndex(snap *Snapshot) {
	if snap == nil {
		return
	}
	snap.bySlug = make(map[string]*Entry)
	snap.byRoom = make(map[id.RoomID]Target)
	snap.byOpaque = make(map[string]Target)
	snap.byAlias = make(map[string]Target)
	snap.byName = make(map[string]Target)
	snap.Total = 0

	sortEntries(snap.Communities)
	used := make(map[string]struct{}, len(snap.Communities))
	for _, space := range snap.Communities {
		if space == nil {
			continue
		}
		base := readableOpaqueID(space)
		slug := base
		if _, exists := used[slug]; exists {
			slug = base + "-" + OpaqueID(space.RoomID)
		}
		for {
			if _, exists := used[slug]; !exists {
				break
			}
			slug += "-" + OpaqueID(space.RoomID)
		}
		used[slug] = struct{}{}
		space.Slug = slug
		snap.bySlug[slug] = space
	}

	globalSeen := make(map[id.RoomID]struct{})
	for _, space := range snap.Communities {
		if space == nil {
			continue
		}
		seen := globalSeen
		var index func(*Entry, *Entry)
		index = func(e *Entry, root *Entry) {
			if e == nil {
				return
			}
			if _, exists := seen[e.RoomID]; exists {
				return
			}
			seen[e.RoomID] = struct{}{}
			enrichEntry(e)
			if e != root {
				e.Slug = ""
			}
			snap.Total++
			snap.indexTarget(e, Target{Community: root, Entry: e})
			sortSpaceChildren(e.Children)
			for _, child := range e.Children {
				if child != nil {
					index(child, root)
				}
			}
			e.ChannelCount = 0
			for _, child := range e.Children {
				if child == nil {
					continue
				}
				if child.Kind == pb.RoomTypeSpace {
					e.ChannelCount += child.ChannelCount
				} else {
					e.ChannelCount++
				}
			}
		}
		index(space, space)
	}

	sortEntries(snap.Rooms)
	for _, room := range snap.Rooms {
		if room == nil {
			continue
		}
		enrichEntry(room)
		room.Slug = ""
		room.ChannelCount = 0
		snap.Total++
		snap.indexTarget(room, Target{Entry: room})
	}
}

// sortEntries gives top-level lists a deterministic name order. The UI ranks
// these lists by member count without mutating the snapshot.
func sortEntries(entries []*Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a == nil || b == nil {
			return a != nil && b == nil
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		an, bn := strings.ToLower(strings.TrimSpace(a.Name)), strings.ToLower(strings.TrimSpace(b.Name))
		if an != bn {
			return an < bn
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.RoomID < b.RoomID
	})
}

// sortSpaceChildren matches Matrix client ordering: lexicographic
// m.space.child order first, unordered entries after, then deterministic name
// and room-ID fallbacks for ties.
func sortSpaceChildren(entries []*Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a == nil || b == nil {
			return a != nil && b == nil
		}
		if a.Order != b.Order {
			if a.Order == "" {
				return false
			}
			if b.Order == "" {
				return true
			}
			return a.Order < b.Order
		}
		an, bn := strings.ToLower(strings.TrimSpace(a.Name)), strings.ToLower(strings.TrimSpace(b.Name))
		if an != bn {
			return an < bn
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.RoomID < b.RoomID
	})
}

func (s *Snapshot) indexTarget(e *Entry, target Target) {
	if e == nil {
		return
	}
	if _, exists := s.byRoom[e.RoomID]; !exists {
		s.byRoom[e.RoomID] = target
	}
	if _, exists := s.byOpaque[e.Anchor]; !exists {
		s.byOpaque[e.Anchor] = target
	}
	if e.Kind != pb.RoomTypeSpace {
		return
	}
	for _, alias := range e.Aliases {
		lower := strings.ToLower(string(alias))
		if _, exists := s.byAlias[lower]; !exists {
			s.byAlias[lower] = target
		}
		local := normalizedOpaqueID(aliasLocalpart(string(alias)))
		if local != "" {
			if _, exists := s.byAlias[local]; !exists {
				s.byAlias[local] = target
			}
		}
	}
	nameSlug := normalizedOpaqueID(e.Name)
	if nameSlug != "" {
		if _, exists := s.byName[nameSlug]; !exists {
			s.byName[nameSlug] = target
		}
	}
}

// Resolve maps a canonical slug, Matrix room ID, opaque legacy token, public
// alias or readable Space name to a published target. Non-Spaces are only
// indexed by room ID and opaque anchor (so channel identifiers can redirect to
// their community anchor); aliases and names are reserved for Spaces.
func Resolve(snap *Snapshot, identifier string) (Target, bool) {
	if snap == nil || !snap.Available {
		return Target{}, false
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return Target{}, false
	}
	if root, ok := snap.bySlug[identifier]; ok {
		return Target{Community: root, Entry: root}, true
	}
	if target, ok := snap.byRoom[id.RoomID(identifier)]; ok {
		return target, true
	}
	if target, ok := snap.byOpaque[identifier]; ok {
		return target, true
	}
	lower := strings.ToLower(identifier)
	if target, ok := snap.byAlias[lower]; ok {
		return target, true
	}
	if local := aliasLocalpart(lower); local != "" {
		if target, ok := snap.byAlias[local]; ok {
			return target, true
		}
	}
	if target, ok := snap.byName[normalizedOpaqueID(identifier)]; ok {
		return target, true
	}
	return Target{}, false
}

func readableOpaqueID(e *Entry) string {
	for _, alias := range e.Aliases {
		if slug := normalizedOpaqueID(aliasLocalpart(string(alias))); slug != "" {
			return slug
		}
	}
	if slug := normalizedOpaqueID(e.Name); slug != "" {
		return slug
	}
	return OpaqueID(e.RoomID)
}

func aliasLocalpart(alias string) string {
	value := strings.TrimSpace(alias)
	value = strings.TrimPrefix(value, "#")
	if at := strings.IndexByte(value, ':'); at >= 0 {
		value = value[:at]
	}
	return value
}

func normalizedOpaqueID(value string) string {
	var out strings.Builder
	dash := false
	for _, r := range norm.NFC.String(strings.TrimSpace(value)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && out.Len() > 0 {
				out.WriteByte('-')
			}
			dash = false
			out.WriteRune(unicode.ToLower(r))
			continue
		}
		dash = out.Len() > 0
	}
	return strings.Trim(out.String(), "-")
}

func initial(value string) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) == 0 {
		return "?"
	}
	return strings.ToUpper(string(runes[0]))
}
