// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	warningTTL   = 10 * time.Minute
	banDuration  = 24 * time.Hour
	purgeWindow  = 24 * time.Hour
	maxRecent    = 48
	maxUsers     = 512
	maxRedaction = 2048
	obligationNS = "ban-obligations"
)

type communityKey struct {
	Kind framework.Kind
	ID   id.RoomID
}

type binding struct {
	Key    communityKey
	Policy Policy
}

type warningState struct {
	Token       string
	Room        id.RoomID
	Pending     bool
	DeliveredAt time.Time
	ExpiresAt   time.Time
}

type userState struct {
	recent          []recentMessage
	warning         *warningState
	banPending      bool
	banTaskAt       time.Time
	obligationUntil time.Time
	exemptUntil     map[id.RoomID]time.Time
	lastSeen        time.Time
}

type communityState struct {
	policy Policy
	users  map[id.UserID]*userState
}

type taskKind string

const (
	taskRedact taskKind = "redact"
	taskWarn   taskKind = "warn"
	taskBan    taskKind = "ban"
)

type taskKey struct {
	Kind      taskKind
	Community communityKey
	User      id.UserID
}

type redactionTarget struct {
	Room  id.RoomID
	Event id.EventID
}

type actionTask struct {
	Key         taskKey
	Violation   violation
	Redactions  []redactionTarget
	TriggerRoom id.RoomID
	CreatedAt   time.Time
}

// Feature is the opt-in automatic moderation feature. All observational
// state is bounded process-local memory. Durable records exist only for
// explicit settings and for bans/purges/lifts Butler has committed to Matrix.
type Feature struct {
	host *framework.Host
	log  zerolog.Logger
	now  func() time.Time
	wake chan struct{}

	mu           sync.Mutex
	bindings     map[communityKey]binding
	states       map[communityKey]*communityState
	tasks        map[taskKey]*actionTask
	roomBindings map[id.RoomID]bindingLookup
	lastPolicy   time.Time
}

type bindingLookup struct {
	binding binding
	ok      bool
}

func New() *Feature {
	return &Feature{
		now:          time.Now,
		bindings:     make(map[communityKey]binding),
		states:       make(map[communityKey]*communityState),
		tasks:        make(map[taskKey]*actionTask),
		roomBindings: make(map[id.RoomID]bindingLookup),
	}
}

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Automatic moderation",
		Description: "Detect duplicate spam, emoji floods and upload floods, warn once, then ban for 24 hours and remove recent messages.",
		Role:        framework.Admin,
		Chat:        false,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	if host == nil {
		return nil
	}
	f.host = host
	f.log = host.Log()
	f.wake = make(chan struct{}, 1)
	if err := f.refreshPolicies(context.Background()); err != nil {
		f.log.Warn().Err(err).Msg("failed to load automod settings")
	}
	if err := f.registerCommands(); err != nil {
		return err
	}
	host.ObserveMessages(f.observe)
	host.Subscribe(framework.Subscription{
		Name:    Key + "-topology",
		Kinds:   framework.RoomChangeKinds(),
		Handler: func(context.Context, framework.Event) error { f.invalidateRoomBindings(); f.Wake(); return nil },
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
	framework.RunWatcher(ctx, f.wake, framework.WatcherOptions{
		Interval: 5 * time.Second, Initial: time.Second, Debounce: 150 * time.Millisecond,
	}, f.cycle)
}

func (f *Feature) cycle(ctx context.Context) {
	if f.host == nil || !f.host.Ready() {
		return
	}
	f.mu.Lock()
	lastPolicy := f.lastPolicy
	f.mu.Unlock()
	if f.now().Sub(lastPolicy) > 30*time.Second {
		if err := f.refreshPolicies(ctx); err != nil {
			f.log.Warn().Err(err).Msg("failed to refresh automod settings")
		}
	}
	f.prune()
	f.processTasks(ctx)
	f.processJobs(ctx)
}

// refreshPolicies rebuilds the explicit policy bindings. Settings are the only
// durable input; room hierarchy and roles are always resolved from Matrix.
func (f *Feature) refreshPolicies(ctx context.Context) error {
	if f.host == nil {
		return nil
	}
	settings, err := f.host.Settings()
	if err != nil {
		return err
	}
	next := make(map[communityKey]binding)
	for _, setting := range settings {
		if !setting.Enabled {
			continue
		}
		if setting.TargetType != framework.KindSpace && setting.TargetType != framework.KindRoom {
			continue
		}
		policy, err := decodePolicy(setting.Config)
		if err != nil {
			f.log.Warn().Err(err).Str("target", string(setting.TargetID)).Msg("ignoring invalid automod setting")
			continue
		}
		key := communityKey{Kind: setting.TargetType, ID: setting.TargetID}
		next[key] = binding{Key: key, Policy: policy}
	}
	f.mu.Lock()
	oldStates := f.states
	f.bindings = next
	f.roomBindings = make(map[id.RoomID]bindingLookup)
	f.states = make(map[communityKey]*communityState, len(next))
	for key, item := range next {
		if old, ok := oldStates[key]; ok {
			old.policy = item.Policy
			f.states[key] = old
		} else {
			f.states[key] = &communityState{policy: item.Policy, users: make(map[id.UserID]*userState)}
		}
	}
	for key := range f.tasks {
		if _, ok := next[key.Community]; !ok {
			delete(f.tasks, key)
		}
	}
	f.lastPolicy = f.now()
	f.mu.Unlock()
	return nil
}

func (f *Feature) invalidateRoomBindings() {
	f.mu.Lock()
	f.roomBindings = make(map[id.RoomID]bindingLookup)
	f.mu.Unlock()
}

func (f *Feature) roomBindingLocked(roomID id.RoomID) (binding, bool) {
	if cached, ok := f.roomBindings[roomID]; ok {
		return cached.binding, cached.ok
	}
	binding, ok := f.bindingForRoomLocked(roomID)
	f.roomBindings[roomID] = bindingLookup{binding: binding, ok: ok}
	return binding, ok
}

func (f *Feature) prune() {
	now := f.now()
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, state := range f.states {
		maxAge := state.policy.maxWindow()
		for userID, user := range state.users {
			kept := user.recent[:0]
			for _, message := range user.recent {
				if now.Sub(message.At) <= maxAge {
					kept = append(kept, message)
				}
			}
			user.recent = kept
			if user.warning != nil && !user.banPending && !user.warning.Pending && !now.Before(user.warning.ExpiresAt) {
				user.warning = nil
			}
			idle := now.Sub(user.lastSeen) > 2*maxAge+warningTTL
			if len(user.recent) == 0 && user.warning == nil && !user.banPending && !now.Before(user.obligationUntil) && idle {
				delete(state.users, userID)
			}
		}
		if len(state.users) == 0 {
			delete(f.states, key)
		}
	}
}

// bindingForRoomLocked finds the community policy covering roomID. Nested
// policies cannot normally coexist; if hierarchy changes create an overlap,
// the outermost enabled Space wins deterministically.
func (f *Feature) bindingForRoomLocked(roomID id.RoomID) (binding, bool) {
	var candidates []binding
	for key, item := range f.bindings {
		switch key.Kind {
		case framework.KindRoom:
			if key.ID != roomID || len(f.host.Moderation().Parents(roomID)) > 0 {
				continue
			}
			candidates = append(candidates, item)
		case framework.KindSpace:
			if f.host.Moderation().Covers(key.ID, roomID) {
				candidates = append(candidates, item)
			}
		}
	}
	if len(candidates) == 0 {
		return binding{}, false
	}
	chosen := candidates[0]
	for _, candidate := range candidates[1:] {
		if candidate.Key.ID != chosen.Key.ID && f.host.Moderation().Covers(candidate.Key.ID, chosen.Key.ID) {
			chosen = candidate
		} else if candidate.Key.ID < chosen.Key.ID && !f.host.Moderation().Covers(chosen.Key.ID, candidate.Key.ID) {
			chosen = candidate
		}
	}
	return chosen, true
}

func (f *Feature) observe(ctx context.Context, message framework.ObservedMessage) {
	if f.host == nil || message.RoomID == "" || message.Sender == "" || message.EventID == "" {
		return
	}
	if message.Sender == f.host.UserID() || f.host.IsProtectedUser(message.Sender) || f.host.Rooms().Protected(message.RoomID) {
		return
	}
	now := f.now()
	normBody, shingles := normalizeBody(message.Body)
	emoji, other := emojiStats(message.Body)
	current := recentMessage{
		Key: string(message.EventID), EventIDs: []id.EventID{message.EventID},
		Room: message.RoomID, At: now, Norm: normBody, Shingles: shingles, Emoji: emoji, Other: other,
	}
	for _, media := range message.Media {
		current.MediaCount++
		if media.Size > 0 {
			current.MediaSize += media.Size
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	scope, ok := f.roomBindingLocked(message.RoomID)
	if !ok {
		return
	}
	state := f.states[scope.Key]
	if state == nil {
		state = &communityState{policy: scope.Policy, users: make(map[id.UserID]*userState)}
		f.states[scope.Key] = state
	}
	user := state.users[message.Sender]
	if user == nil {
		if len(state.users) >= maxUsers && !f.evictOneLocked(state) {
			// All slots are pinned by pending warnings or bans. Drop new
			// observations rather than growing memory without bound.
			return
		}
		user = &userState{exemptUntil: make(map[id.RoomID]time.Time)}
		state.users[message.Sender] = user
	}
	user.lastSeen = now
	if until := user.exemptUntil[message.RoomID]; until.After(now) {
		return
	}
	if message.EditTarget != "" {
		current.Key = string(message.EditTarget)
		current.EventIDs = []id.EventID{message.EditTarget, message.EventID}
		f.updateEdited(user, current, now, state.policy)
	} else {
		user.recent = append(user.recent, current)
		if len(user.recent) > maxRecent {
			user.recent = append([]recentMessage(nil), user.recent[len(user.recent)-maxRecent:]...)
		}
	}
	violation := detectViolation(user.recent, current, state.policy, now)
	if violation.empty() {
		return
	}
	f.scheduleLocked(scope.Key, message.Sender, message.RoomID, user, violation, now)
}

func (f *Feature) evictOneLocked(state *communityState) bool {
	var oldest id.UserID
	var oldestAt time.Time
	for userID, user := range state.users {
		if user.banPending || user.warning != nil {
			continue
		}
		if oldest == "" || user.lastSeen.Before(oldestAt) {
			oldest, oldestAt = userID, user.lastSeen
		}
	}
	if oldest == "" {
		return false
	}
	delete(state.users, oldest)
	return true
}

func (f *Feature) updateEdited(user *userState, current recentMessage, now time.Time, policy Policy) {
	for i := range user.recent {
		if user.recent[i].Key != current.Key {
			continue
		}
		if now.Sub(user.recent[i].At) > policy.maxWindow() {
			break
		}
		// An edit replaces the classified content without adding a second
		// occurrence. Missing targets are treated as a new message so editing
		// old history into spam still enters the rolling window.
		current.At = user.recent[i].At
		current.EventIDs = append(append([]id.EventID(nil), user.recent[i].EventIDs...), current.EventIDs...)
		user.recent[i] = current
		return
	}
	user.recent = append(user.recent, current)
	if len(user.recent) > maxRecent {
		user.recent = append([]recentMessage(nil), user.recent[len(user.recent)-maxRecent:]...)
	}
}

func (f *Feature) scheduleLocked(community communityKey, actor id.UserID, roomID id.RoomID, user *userState, violation violation, now time.Time) {
	f.addRedactionTaskLocked(community, actor, violation, now)
	if user.banPending || now.Before(user.obligationUntil) {
		return
	}
	if user.warning != nil && !user.warning.Pending && now.Before(user.warning.ExpiresAt) {
		user.banPending = true
		user.banTaskAt = now
		f.tasks[taskKey{Kind: taskBan, Community: community, User: actor}] = &actionTask{
			Key:       taskKey{Kind: taskBan, Community: community, User: actor},
			Violation: violation, TriggerRoom: roomID, CreatedAt: now,
		}
		return
	}
	if user.warning != nil && user.warning.Pending {
		return
	}
	// The previous warning either expired or was cleared. Start a fresh
	// warning window; the old public message is not edited or removed.
	user.warning = &warningState{Token: newID(), Pending: true}
	f.tasks[taskKey{Kind: taskWarn, Community: community, User: actor}] = &actionTask{
		Key:       taskKey{Kind: taskWarn, Community: community, User: actor},
		Violation: violation, TriggerRoom: roomID, CreatedAt: now,
	}
}

func (f *Feature) addRedactionTaskLocked(community communityKey, actor id.UserID, violation violation, now time.Time) {
	key := taskKey{Kind: taskRedact, Community: community, User: actor}
	task := f.tasks[key]
	if task == nil {
		task = &actionTask{Key: key, CreatedAt: now}
		f.tasks[key] = task
	}
	if len(task.Redactions) >= maxRedaction {
		return
	}
	for _, group := range violation.Groups {
		for _, message := range group.Messages {
			for _, eventID := range message.EventIDs {
				task.Redactions = append(task.Redactions, redactionTarget{Room: message.Room, Event: eventID})
				if len(task.Redactions) >= maxRedaction {
					return
				}
			}
		}
	}
}

func (f *Feature) processTasks(ctx context.Context) {
	f.mu.Lock()
	tasks := make([]*actionTask, 0, len(f.tasks))
	for key, task := range f.tasks {
		delete(f.tasks, key)
		tasks = append(tasks, task)
	}
	f.mu.Unlock()
	sort.SliceStable(tasks, func(i, j int) bool {
		return taskPriority(tasks[i].Key.Kind) < taskPriority(tasks[j].Key.Kind)
	})
	for i, task := range tasks {
		if ctx.Err() != nil {
			f.mu.Lock()
			for _, remaining := range tasks[i:] {
				f.tasks[remaining.Key] = remaining
			}
			f.mu.Unlock()
			return
		}
		switch task.Key.Kind {
		case taskRedact:
			f.runRedaction(ctx, task)
		case taskWarn:
			f.runWarning(ctx, task)
		case taskBan:
			f.runBanTrigger(ctx, task)
		}
	}
}

func taskPriority(kind taskKind) int {
	switch kind {
	case taskRedact:
		return 0
	case taskWarn:
		return 1
	default:
		return 2
	}
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

type warningSnapshot struct {
	User      id.UserID
	Room      id.RoomID
	Pending   bool
	ExpiresAt time.Time
}

func (f *Feature) warningSnapshots(community communityKey) []warningSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.states[community]
	if state == nil {
		return nil
	}
	out := make([]warningSnapshot, 0)
	for userID, user := range state.users {
		if user.warning == nil {
			continue
		}
		out = append(out, warningSnapshot{
			User: userID, Room: user.warning.Room, Pending: user.warning.Pending,
			ExpiresAt: user.warning.ExpiresAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User < out[j].User })
	return out
}

func validateScopeInput(ctx context.Context, host *framework.Host, target framework.Target) (communityKey, error) {
	if host.Rooms().Protected(target.ID) {
		return communityKey{}, framework.ErrProtectedRoom
	}
	if target.ID == "" {
		return communityKey{}, errors.New("automatic moderation requires a Space or standalone room target")
	}
	if err := host.Rooms().RefreshMetadata(ctx, target.ID); err != nil {
		return communityKey{}, fmt.Errorf("refresh target hierarchy: %w", err)
	}
	switch target.Kind {
	case framework.KindSpace:
		return communityKey{Kind: framework.KindSpace, ID: target.ID}, nil
	case framework.KindRoom:
		if len(host.Moderation().Parents(target.ID)) > 0 {
			return communityKey{}, errors.New("this room belongs to a Space; configure automatic moderation on that Space instead")
		}
		return communityKey{Kind: framework.KindRoom, ID: target.ID}, nil
	default:
		return communityKey{}, errors.New("automatic moderation requires a Space or a standalone room")
	}
}

func (f *Feature) clearUserSuppression(community communityKey, userID id.UserID) {
	f.mu.Lock()
	if state := f.states[community]; state != nil {
		if user := state.users[userID]; user != nil {
			user.obligationUntil = time.Time{}
			user.banPending = false
		}
	}
	f.mu.Unlock()
}

func (f *Feature) policyFor(community communityKey) (Policy, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.states[community]
	if state == nil {
		return Policy{}, false
	}
	return state.policy, true
}

func (f *Feature) settingsConfig(preset string) (Policy, error) {
	policy, ok := PolicyForPreset(preset)
	if !ok {
		return Policy{}, fmt.Errorf("unknown preset %q", preset)
	}
	return policy, nil
}

func decodeObligation(raw json.RawMessage) (banObligation, error) {
	var obligation banObligation
	if err := json.Unmarshal(raw, &obligation); err != nil {
		return obligation, err
	}
	if obligation.ID == "" || obligation.UserID == "" || obligation.CommunityID == "" {
		return obligation, errors.New("incomplete automod ban obligation")
	}
	return obligation, nil
}
