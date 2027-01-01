// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/framework/work"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
)

// Host is a feature's scoped access to framework services. It intentionally
// exposes no Matrix client, PocketBase app or raw transport methods.
type Host struct {
	key         string
	log         zerolog.Logger
	bot         *matrix.Bot
	spacesSvc   *spaces.Service
	store       *store.Store
	registry    *Registry
	bus         *events.Bus
	rooms       *RoomsAPI
	spaceAPI    *SpaceAPI
	spaceLinks  *SpaceLinksAPI
	actions     *ActionsAPI
	members     *MembersAPI
	moderation  *ModerationAPI
	mu          sync.Mutex
	commands    map[string]CommandSpec
	groups      []CommandGroupSpec
	triggers    []ChatTrigger
	chatContext ChatContextProvider
	starters    []func(context.Context)
}

func newHost(key string, bot *matrix.Bot, sp *spaces.Service, fj *forcedjoin.Service, bus *events.Bus, st *store.Store, registry *Registry) *Host {
	h := &Host{
		key: key, bot: bot, spacesSvc: sp, store: st, registry: registry, bus: bus,
		log:      bot.Log().With().Str("component", "feature."+strings.ReplaceAll(key, "-", "_")).Logger(),
		commands: make(map[string]CommandSpec),
	}
	h.rooms = &RoomsAPI{bot: bot}
	h.spaceAPI = &SpaceAPI{service: sp}
	h.spaceLinks = &SpaceLinksAPI{bot: bot, spaces: sp}
	h.actions = &ActionsAPI{bot: bot}
	h.members = &MembersAPI{bot: bot, forced: fj}
	h.moderation = newModerationAPI(bot, sp, st)
	return h
}

func (h *Host) Log() zerolog.Logger        { return h.log }
func (h *Host) UserID() id.UserID          { return h.bot.UserID() }
func (h *Host) Rooms() *RoomsAPI           { return h.rooms }
func (h *Host) Spaces() *SpaceAPI          { return h.spaceAPI }
func (h *Host) SpaceLinks() *SpaceLinksAPI { return h.spaceLinks }
func (h *Host) Actions() *ActionsAPI       { return h.actions }
func (h *Host) Members() *MembersAPI       { return h.members }
func (h *Host) Moderation() *ModerationAPI { return h.moderation }
func (h *Host) Ready() bool                { return h.bot.Ready() }

// Label returns the user-facing name for a room or Space of the given kind.
// It never exposes the opaque Matrix room ID.
func (h *Host) Label(kind Kind, roomID id.RoomID) string {
	if info, ok := h.rooms.Info(roomID); ok {
		return RoomLabel(info)
	}
	return KindLabel(kind)
}

// TargetLabel returns the user-facing label of a command target.
func (h *Host) TargetLabel(target Target) string {
	return h.Label(target.Kind, target.ID)
}

func (h *Host) DirectoryEnabled() bool { return h.bot.Settings().DirectoryEnabled }

func (h *Host) OnReady(fn func(context.Context) error) {
	if fn != nil {
		h.bot.OnReady(fn)
	}
}

// Authorize refreshes current Matrix state and checks the actor's role for a
// target scope. Warm projections never authorize a feature mutation.
func (h *Host) Authorize(ctx context.Context, actor id.UserID, kind Kind, roomID id.RoomID, required access.Role) bool {
	if h.bot.IsProtectedRoom(roomID) || h.bot.IsProtectedUser(actor) {
		return false
	}
	role, err := h.spacesSvc.LiveRole(ctx, spaces.Target{Kind: kind, ID: roomID}, actor)
	return err == nil && role.AtLeast(required)
}

// IsProtectedUser reports whether a Matrix account is one of the sealed
// protected accounts. Features use this to avoid enrolling or inviting them.
func (h *Host) IsProtectedUser(userID id.UserID) bool { return h.bot.IsProtectedUser(userID) }

// Subscribe registers a normalised event handler.
func (h *Host) Subscribe(sub events.Subscription) {
	if sub.Name == "" {
		sub.Name = h.key
	}
	h.bus.Subscribe(sub)
}

// Notify queues a feature-owned plain-text message through the durable outbox.
// It is intended for an answer to a question the feature has just asked; the
// message never bypasses encryption or delivery rules.
func (h *Host) Notify(ctx context.Context, roomID id.RoomID, text string) error {
	if h.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	_, err := h.bot.SendText(ctx, roomID, text, matrix.SendOptions{Origin: h.key, Notice: true})
	return err
}

// NotifyResult is the terminal outcome of one outbox delivery. This callback
// is deliberately in-memory and is lost on restart.
type NotifyResult struct {
	EventID   id.EventID
	Err       error
	Permanent bool
}

// NotifyMention queues one encrypted-room-safe message that mentions exactly
// one recipient. The optional callback runs when the homeserver accepts the
// message or when outbox delivery permanently fails.
func (h *Host) NotifyMention(
	ctx context.Context,
	roomID id.RoomID,
	recipient id.UserID,
	lead, text string,
	onResult func(NotifyResult),
) (string, error) {
	if h.bot.IsProtectedRoom(roomID) {
		return "", ErrProtectedRoom
	}
	if recipient == "" || h.bot.IsProtectedUser(recipient) {
		return "", ErrProtectedUser
	}
	var callback func(matrix.DeliveryOutcome)
	if onResult != nil {
		callback = func(outcome matrix.DeliveryOutcome) {
			onResult(NotifyResult{EventID: outcome.EventID, Err: outcome.Err, Permanent: outcome.Permanent})
		}
	}
	return h.bot.SendMention(ctx, roomID, recipient, lead, text, callback)
}

// RegisterFollowUp installs a feature-owned, in-memory reply handler. It is
// for short-lived choices such as the cleanup question after a moderation
// action. The router runs registered handlers before assistant admission, and
// the feature remains responsible for binding each answer to its actor/room.
func (h *Host) RegisterFollowUp(handler FollowUpHandler) {
	if h.registry != nil && handler != nil {
		h.registry.AddFollowUp(h.key, handler)
	}
}

// IsCommandText reports whether text is a canonical command or a registered
// shorthand. Features use it to avoid counting commands as conversation.
func (h *Host) IsCommandText(text string) bool {
	return h.registry != nil && h.registry.IsCommandText(text)
}

// ChatContext registers this feature's read-only assistant context provider.
// Providers run per candidate message and must only read live, already
// authorized state without mutating Matrix, storage or discovery metadata.
func (h *Host) ChatContext(provider ChatContextProvider) error {
	if provider == nil {
		return fmt.Errorf("feature %s: chat context provider is required", h.key)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chatContext != nil {
		return fmt.Errorf("feature %s: chat context provider already registered", h.key)
	}
	h.chatContext = provider
	return nil
}

// ChatTrigger registers an additional assistant address trigger for this
// feature. Names are unique across compiled features.
func (h *Host) ChatTrigger(trigger ChatTrigger) error {
	if !validIdentifier(trigger.Name) || trigger.Match == nil {
		return fmt.Errorf("feature %s: chat trigger requires lowercase name and match function", h.key)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.triggers {
		if existing.Name == trigger.Name {
			return fmt.Errorf("feature %s: duplicate chat trigger %s", h.key, trigger.Name)
		}
	}
	h.triggers = append(h.triggers, trigger)
	return nil
}

// Setting returns this feature's setting for one target.
func (h *Host) Setting(targetType Kind, targetID id.RoomID) (Setting, bool, error) {
	if h.bot.IsProtectedRoom(targetID) {
		return Setting{}, false, ErrProtectedRoom
	}
	return h.store.Get(h.key, targetType, targetID)
}

// SetEnabled persists this feature's enabled flag and optional config.
func (h *Host) SetEnabled(targetType Kind, targetID id.RoomID, enabled bool, cfg any, actor id.UserID) error {
	if h.bot.IsProtectedRoom(targetID) {
		return ErrProtectedRoom
	}
	return h.store.Set(h.key, targetType, targetID, enabled, cfg, actor)
}

// EnabledForRoom applies the shared room activation rule: an explicit setting
// on the room itself wins, otherwise a governing verified Space may enable the
// feature. Missing settings mean disabled.
func (h *Host) EnabledForRoom(ctx context.Context, roomID id.RoomID) (bool, error) {
	return FeatureEnabledForRoom(ctx, h.bot, h.spacesSvc, h.store, h.key, roomID)
}

// Enabled reports whether this feature is enabled for one target.
func (h *Host) Enabled(targetType Kind, targetID id.RoomID) (bool, error) {
	if h.bot.IsProtectedRoom(targetID) {
		return false, nil
	}
	st, ok, err := h.store.Get(h.key, targetType, targetID)
	if err != nil {
		return false, err
	}
	return ok && st.Enabled, nil
}

// EnabledSpaceApplicability exposes the standard enable/disable discovery
// rule without duplicating settings interpretation in each feature. It is
// advisory: handlers and authorization still run at execution.
func (h *Host) EnabledSpaceApplicability(enabled bool) CommandApplicability {
	return func(_ context.Context, c *CommandContext) bool {
		if c == nil || c.Target.Kind != KindSpace {
			return false
		}
		current, err := h.Enabled(KindSpace, c.Target.ID)
		return err == nil && current == enabled
	}
}

// EnabledTargetApplicability is the Space-or-standalone-room variant of the
// standard enable/disable discovery rule.
func (h *Host) EnabledTargetApplicability(enabled bool) CommandApplicability {
	return func(_ context.Context, c *CommandContext) bool {
		if c == nil || (c.Target.Kind != KindSpace && c.Target.Kind != KindRoom) {
			return false
		}
		current, err := h.Enabled(c.Target.Kind, c.Target.ID)
		return err == nil && current == enabled
	}
}

func (h *Host) EnabledSettings() ([]Setting, error) {
	items, err := h.store.Enabled(h.key)
	return h.visibleSettings(items), err
}

func (h *Host) Settings() ([]Setting, error) {
	items, err := h.store.List(h.key)
	return h.visibleSettings(items), err
}

func (h *Host) visibleSettings(items []Setting) []Setting {
	out := items[:0]
	for _, item := range items {
		if !h.bot.IsProtectedRoom(item.TargetID) {
			out = append(out, item)
		}
	}
	return out
}

// Documents returns a feature-scoped namespace for small durable commitments
// that cannot be represented in Matrix. It must not store observed room state,
// caches or completed history; see docs/data-policy.md.
func (h *Host) Documents(namespace string) *FeatureDocuments {
	return &FeatureDocuments{store: h.store, feature: h.key, namespace: namespace}
}

// ScheduledMessages returns this feature's pending recipient notifications.
// Due rows are dispatched by the framework's PocketBase cron job.
func (h *Host) ScheduledMessages() *ScheduledMessagesAPI {
	return &ScheduledMessagesAPI{bot: h.bot, store: h.store, feature: h.key}
}

type FeatureDocuments struct {
	store     *store.Store
	feature   string
	namespace string
}

func (d *FeatureDocuments) GetRaw(ctx context.Context, key string) (json.RawMessage, bool, error) {
	return d.store.GetDocument(ctx, d.feature, d.namespace, key)
}

func (d *FeatureDocuments) Get(ctx context.Context, key string, out any) (bool, error) {
	raw, ok, err := d.store.GetDocument(ctx, d.feature, d.namespace, key)
	if err != nil || !ok {
		return ok, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (d *FeatureDocuments) Put(ctx context.Context, key string, value any) error {
	return d.store.PutDocument(ctx, d.feature, d.namespace, key, value)
}

// Update atomically reads, mutates and writes one document. Callback work runs
// inside a database transaction and must not perform external I/O.
func (d *FeatureDocuments) Update(ctx context.Context, key string, update store.DocumentUpdate) error {
	return d.store.UpdateDocument(ctx, d.feature, d.namespace, key, update)
}

func (d *FeatureDocuments) Delete(ctx context.Context, key string) error {
	return d.store.DeleteDocument(ctx, d.feature, d.namespace, key)
}

// DeleteIf atomically deletes one document only when match accepts its current
// value. It returns whether a row was removed.
func (d *FeatureDocuments) DeleteIf(ctx context.Context, key string, match store.DocumentMatch) (bool, error) {
	return d.store.DeleteDocumentIf(ctx, d.feature, d.namespace, key, match)
}

func (d *FeatureDocuments) List(ctx context.Context) ([]Document, error) {
	return d.store.ListDocuments(ctx, d.feature, d.namespace)
}

// GetChannelPolicy reads the optional narrowing policy for a feature in a
// channel. It returns false when the default policy applies.
func (h *Host) GetChannelPolicy(ctx context.Context, feature string, roomID id.RoomID) (Policy, bool, error) {
	if h.bot.IsProtectedRoom(roomID) {
		return Policy{}, false, ErrProtectedRoom
	}
	return h.store.GetPolicy(ctx, feature, roomID)
}

// UpdateChannelPolicy atomically applies a mutation to one channel policy.
// The initial policy is used only when no override exists yet.
func (h *Host) UpdateChannelPolicy(
	ctx context.Context,
	feature string,
	roomID id.RoomID,
	initial Policy,
	update func(*Policy) error,
) (Policy, error) {
	if h.bot.IsProtectedRoom(roomID) {
		return Policy{}, ErrProtectedRoom
	}
	return h.store.UpdatePolicy(ctx, feature, roomID, initial, update)
}

func (h *Host) DeleteChannelPolicy(ctx context.Context, feature string, roomID id.RoomID) error {
	if h.bot.IsProtectedRoom(roomID) {
		return ErrProtectedRoom
	}
	return h.store.DeletePolicy(ctx, feature, roomID)
}

// FeatureManifest and FeatureCommands let a management feature validate
// policy targets without exposing the whole registry.
func (h *Host) FeatureManifest(key string) (Manifest, bool) {
	if h.registry == nil {
		return Manifest{}, false
	}
	return h.registry.Manifest(key)
}

func (h *Host) FeatureKeys() []string {
	if h.registry == nil {
		return nil
	}
	manifests := h.registry.Features()
	out := make([]string, 0, len(manifests))
	for _, m := range manifests {
		out = append(out, m.Key)
	}
	return out
}

// FeatureCommandNames returns canonical command IDs accepted by channel
// command allowlists for a feature.
func (h *Host) FeatureCommandNames(key string) []string {
	if h.registry == nil {
		return nil
	}
	commands := h.registry.Commands(key)
	out := make([]string, 0, len(commands))
	for _, spec := range commands {
		out = append(out, spec.ID())
	}
	return out
}

// Jobs returns a feature-scoped durable job queue. Deduplication, retry timing
// and lifecycle fields are owned by the framework store.
func (h *Host) Jobs(queue string) *JobQueue {
	return h.store.Jobs(h.key, queue)
}

// OnStart registers a background worker invoked once after framework services
// are ready. Workers must return when ctx is cancelled.
func (h *Host) OnStart(fn func(context.Context)) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.starters = append(h.starters, fn)
	h.mu.Unlock()
}

// WatcherOptions and RunWatcher are the shared bounded worker loop.
type WatcherOptions = work.WatcherOptions

func RunWatcher(ctx context.Context, wake <-chan struct{}, opts work.WatcherOptions, fn func(context.Context)) {
	work.RunWatcher(ctx, wake, opts, fn)
}
