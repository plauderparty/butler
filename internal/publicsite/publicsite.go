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
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/rs/zerolog"
	"golang.org/x/text/unicode/norm"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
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
	Name string
}

type Entry struct {
	RoomID       id.RoomID
	Alias        id.RoomAlias
	Aliases      []id.RoomAlias
	Name         string
	Topic        string
	Kind         string
	JoinRule     string
	MemberCount  int
	CallCount    int
	Participants []Participant
	ActivePeople int
	Slug         string
	Anchor       string
	ParentID     id.RoomID
	RootID       id.RoomID
	TopLevel     bool
	Listed       bool
	Public       bool
	Manual       bool
	Children     []*Entry
	MatrixURL    string
	IconClass    string
	KindLabel    string
	Initial      string
	ChannelCount int
}

// Target identifies a resolved public page and the entry within it. Entry is
// the requested Space, which may be a sub-Space of Community.
type Target struct {
	Community *Entry
	Entry     *Entry
}

type Snapshot struct {
	Spaces     []*Entry
	ByID       map[id.RoomID]*Entry
	BySlug     map[string]*Entry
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

	mu          sync.RWMutex
	snap        *Snapshot
	lastSuccess time.Time
	lastError   string
	lastAttempt time.Time
	refreshing  bool
	dirty       bool
	wake        chan struct{}
	onChange    func()
	wg          sync.WaitGroup
}

func New(bot *matrix.Bot, log zerolog.Logger) *Service {
	return &Service{
		bot: bot, log: log.With().Str("component", "publicsite").Logger(),
		wake: make(chan struct{}, 1),
	}
}

func (s *Service) SetProvider(p Provider) { s.provider = p }
func (s *Service) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Service) Subscribe(bus *events.Bus) {
	if bus == nil {
		return
	}
	bus.Subscribe(events.Subscription{
		Name:    "publicsite",
		Kinds:   events.RoomChangeKinds(),
		Handler: func(context.Context, events.Event) error { s.Trigger(); return nil },
	})
}

func (s *Service) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.run(ctx)
	}()
}

// Wait blocks until the refresh worker has returned after cancellation.
func (s *Service) Wait() { s.wg.Wait() }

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
		due := s.lastSuccess.IsZero() || now.Sub(s.lastSuccess) >= time.Duration(settings.DirectoryRefreshSeconds)*time.Second
		if !due && !s.dirty && s.snap != nil && !s.snap.NextExpiry.IsZero() && !now.Before(s.snap.NextExpiry) {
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
		return s.fail(err)
	}
	limitSnapshot(snap, settings.DirectoryMaxEntries)
	SortAndIndex(snap)
	snap.FetchedAt = time.Now()
	snap.Available = true
	s.publish(snap)
	return nil
}

func limitSnapshot(snap *Snapshot, maxEntries int) {
	if snap == nil || maxEntries <= 0 {
		return
	}
	count := 0
	var keep func([]*Entry) []*Entry
	keep = func(entries []*Entry) []*Entry {
		out := make([]*Entry, 0, len(entries))
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			if count >= maxEntries {
				break
			}
			count++
			entry.Children = keep(entry.Children)
			out = append(out, entry)
		}
		return out
	}
	snap.Spaces = keep(snap.Spaces)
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
		return &Snapshot{Available: false, Error: firstNonEmpty(lastError, "public directory is warming up")}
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
		st.Spaces = len(s.snap.Spaces)
		st.Rooms = s.snap.Total
	}
	return st
}

type Status struct {
	Available   bool
	Spaces      int
	Rooms       int
	Refreshing  bool
	LastError   string
	LastAttempt time.Time
	LastSuccess time.Time
}

// Slug is the stable opaque token for a room. It remains accepted for every
// Space so links keep working regardless of later names or aliases.
func Slug(roomID id.RoomID) string {
	sum := sha256.Sum256([]byte(roomID))
	return hex.EncodeToString(sum[:6])
}

func Enrich(e *Entry) {
	if e == nil {
		return
	}
	e.MatrixURL = "https://matrix.to/#/" + string(e.RoomID)
	e.Anchor = Slug(e.RoomID)
	e.Initial = initial(e.Name)
	switch e.Kind {
	case pb.RoomTypeSpace:
		e.KindLabel = "Space"
		e.IconClass = "fa-solid fa-people-group"
	case pb.RoomTypeCall:
		e.KindLabel = "Voice / call"
		e.IconClass = "fa-solid fa-phone"
	default:
		e.KindLabel = "Channel"
		e.IconClass = "fa-solid fa-hashtag"
	}
}

// SortAndIndex orders the public forest, assigns one canonical readable slug
// to each top-level community and builds all fail-closed resolver indexes.
func SortAndIndex(snap *Snapshot) {
	if snap == nil {
		return
	}
	snap.ByID = make(map[id.RoomID]*Entry)
	snap.BySlug = make(map[string]*Entry)
	snap.byRoom = make(map[id.RoomID]Target)
	snap.byOpaque = make(map[string]Target)
	snap.byAlias = make(map[string]Target)
	snap.byName = make(map[string]Target)
	snap.Total = 0

	sortEntries(snap.Spaces)
	used := make(map[string]struct{}, len(snap.Spaces))
	for _, space := range snap.Spaces {
		if space == nil {
			continue
		}
		base := readableSlug(space)
		slug := base
		if _, exists := used[slug]; exists {
			slug = base + "-" + Slug(space.RoomID)
		}
		for {
			if _, exists := used[slug]; !exists {
				break
			}
			slug += "-" + Slug(space.RoomID)
		}
		used[slug] = struct{}{}
		space.Slug = slug
		snap.BySlug[slug] = space
	}

	for _, space := range snap.Spaces {
		if space == nil {
			continue
		}
		seen := make(map[id.RoomID]struct{})
		var index func(*Entry, *Entry)
		index = func(e *Entry, root *Entry) {
			if e == nil || !e.Listed {
				return
			}
			if _, exists := seen[e.RoomID]; exists {
				return
			}
			seen[e.RoomID] = struct{}{}
			Enrich(e)
			if root != nil {
				e.RootID = root.RoomID
				if e != root {
					e.Slug = ""
				}
			}
			if _, exists := snap.ByID[e.RoomID]; !exists {
				snap.ByID[e.RoomID] = e
			}
			snap.Total++
			target := Target{Community: root, Entry: e}
			if root == nil {
				target.Community = e
				target.Entry = e
			}
			snap.indexTarget(e, target)
			sortEntries(e.Children)
			for _, child := range e.Children {
				if child != nil && child.Listed {
					child.ParentID = e.RoomID
					index(child, root)
				}
			}
			e.ChannelCount = 0
			for _, child := range e.Children {
				if child == nil || !child.Listed {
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
}

func sortEntries(entries []*Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		if a, b := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name); a != b {
			return a < b
		}
		return entries[i].RoomID < entries[j].RoomID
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
	for _, alias := range publicAliases(e) {
		lower := strings.ToLower(string(alias))
		if _, exists := s.byAlias[lower]; !exists {
			s.byAlias[lower] = target
		}
		local := normalizedSlug(aliasLocalpart(string(alias)))
		if local != "" {
			if _, exists := s.byAlias[local]; !exists {
				s.byAlias[local] = target
			}
		}
	}
	nameSlug := normalizedSlug(e.Name)
	if nameSlug != "" {
		if _, exists := s.byName[nameSlug]; !exists {
			s.byName[nameSlug] = target
		}
	}
}

// Resolve maps a canonical slug, Matrix room ID, opaque legacy token, public
// alias or readable Space name to a published target. Non-Spaces are never
// indexed because they do not have standalone pages.
func Resolve(snap *Snapshot, identifier string) (Target, bool) {
	if snap == nil || !snap.Available {
		return Target{}, false
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return Target{}, false
	}
	if root, ok := snap.BySlug[identifier]; ok {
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
	if target, ok := snap.byName[normalizedSlug(identifier)]; ok {
		return target, true
	}
	return Target{}, false
}

func readableSlug(e *Entry) string {
	for _, alias := range publicAliases(e) {
		if slug := normalizedSlug(aliasLocalpart(string(alias))); slug != "" {
			return slug
		}
	}
	if slug := normalizedSlug(e.Name); slug != "" {
		return slug
	}
	return Slug(e.RoomID)
}

func publicAliases(e *Entry) []id.RoomAlias {
	if e == nil {
		return nil
	}
	if len(e.Aliases) > 0 {
		return e.Aliases
	}
	if e.Alias != "" {
		return []id.RoomAlias{e.Alias}
	}
	return nil
}

func aliasLocalpart(alias string) string {
	value := strings.TrimSpace(alias)
	value = strings.TrimPrefix(value, "#")
	if at := strings.IndexByte(value, ':'); at >= 0 {
		value = value[:at]
	}
	return value
}

func normalizedSlug(value string) string {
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func initial(value string) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) == 0 {
		return "?"
	}
	return strings.ToUpper(string(runes[0]))
}
