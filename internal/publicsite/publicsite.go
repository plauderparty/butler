// SPDX-License-Identifier: GPL-3.0-or-later

// Package publicsite owns the optional, cached public directory snapshot and
// render cache invalidation. Its data provider is a feature; this package has
// no knowledge of how publication is configured.
package publicsite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
)

type Entry struct {
	RoomID       id.RoomID
	Alias        id.RoomAlias
	Name         string
	Topic        string
	Kind         string
	JoinRule     string
	MemberCount  int
	CallCount    int
	Slug         string
	ParentID     id.RoomID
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

type Snapshot struct {
	Spaces    []*Entry
	ByID      map[id.RoomID]*Entry
	BySlug    map[string]*Entry
	FetchedAt time.Time
	Error     string
	Available bool
	Total     int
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
		Kinds:   []events.Kind{events.KindState, events.KindMember, events.KindSpaceChild, events.KindRoomUpgrade},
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
		s.publish(&Snapshot{Available: false, Error: "public directory is disabled"})
		return
	}
	s.mu.Lock()
	last := s.lastSuccess
	refreshing := s.refreshing
	dirty := s.dirty
	s.dirty = false
	s.mu.Unlock()
	if refreshing || s.provider == nil {
		return
	}
	due := last.IsZero() || time.Since(last) >= time.Duration(settings.DirectoryRefreshSeconds)*time.Second
	if !due && !dirty {
		return
	}
	_ = s.Refresh(ctx)
}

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
	if s.provider == nil || !s.bot.Settings().DirectoryEnabled {
		s.publish(&Snapshot{Available: false, Error: "public directory is disabled"})
		return nil
	}
	buildCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	snap, err := s.provider.Build(buildCtx)
	if err != nil {
		return s.fail(err)
	}
	SortAndIndex(snap)
	snap.FetchedAt = time.Now()
	snap.Available = true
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
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

func (s *Service) fail(err error) error {
	s.log.Warn().Err(err).Msg("public directory refresh failed")
	s.mu.Lock()
	s.lastError = err.Error()
	s.snap = &Snapshot{Available: false, Error: err.Error()}
	onChange := s.onChange
	s.mu.Unlock()
	if onChange != nil {
		onChange()
	}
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

func Slug(roomID id.RoomID) string {
	sum := sha256.Sum256([]byte(roomID))
	return hex.EncodeToString(sum[:6])
}

func Enrich(e *Entry) {
	if e == nil {
		return
	}
	e.Slug = Slug(e.RoomID)
	e.MatrixURL = "https://matrix.to/#/" + string(e.RoomID)
	e.Initial = initial(e.Name)
	switch e.Kind {
	case "space":
		e.KindLabel = "Space"
		e.IconClass = "fa-solid fa-people-group"
	case "call":
		e.KindLabel = "Voice / call"
		e.IconClass = "fa-solid fa-phone"
	default:
		e.KindLabel = "Channel"
		e.IconClass = "fa-solid fa-hashtag"
	}
}

func SortAndIndex(snap *Snapshot) {
	if snap == nil {
		return
	}
	snap.ByID = make(map[id.RoomID]*Entry)
	snap.BySlug = make(map[string]*Entry)
	var index func(*Entry)
	index = func(e *Entry) {
		Enrich(e)
		e.ChannelCount = 0
		for _, child := range e.Children {
			index(child)
			if child.Listed {
				e.ChannelCount++
			}
		}
		snap.ByID[e.RoomID] = e
		snap.BySlug[e.Slug] = e
	}
	for _, space := range snap.Spaces {
		index(space)
		sort.Slice(space.Children, func(i, j int) bool {
			if space.Children[i].Kind != space.Children[j].Kind {
				return space.Children[i].Kind < space.Children[j].Kind
			}
			return strings.ToLower(space.Children[i].Name) < strings.ToLower(space.Children[j].Name)
		})
	}
	sort.Slice(snap.Spaces, func(i, j int) bool {
		return strings.ToLower(snap.Spaces[i].Name) < strings.ToLower(snap.Spaces[j].Name)
	})
	snap.Total = len(snap.ByID)
}

func Lookup(snap *Snapshot, slug string) (*Entry, bool) {
	if snap == nil || !snap.Available {
		return nil, false
	}
	e, ok := snap.BySlug[slug]
	return e, ok && e.Listed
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
