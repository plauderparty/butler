// SPDX-License-Identifier: GPL-3.0-or-later

package engagement

import (
	"context"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework"
)

const Key = "engagement"

type Feature struct {
	host *framework.Host
	log  zerolog.Logger

	cacheMu sync.Mutex
	caches  map[string]*scopeCache
}

type scopeCache struct {
	mu       sync.Mutex
	loadedAt time.Time
	facts    timelineFacts
}

const scopeCacheTTL = 5 * time.Minute

func New() *Feature { return &Feature{caches: make(map[string]*scopeCache)} }

func (f *Feature) Manifest() framework.Manifest {
	return framework.Manifest{
		Key:         Key,
		Name:        "Engagement",
		Description: "Community leaderboards and milestone celebrations derived from current room history.",
		Role:        framework.Member,
		Chat:        false,
	}
}

func (f *Feature) Register(host *framework.Host) error {
	f.host = host
	f.log = host.Log()
	host.Subscribe(framework.Subscription{Name: Key, Kinds: []events.Kind{events.KindMessage}, Handler: f.observe})
	if err := host.Command(framework.CommandSpec{
		Name: "enable", DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
		Summary: "Enable engagement leaderboards for a Space or standalone room",
		Effect:  framework.EffectChange, Handler: f.cmdEnable,
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Name: "disable", DirectOnly: true, Targets: []framework.Kind{framework.KindSpace, framework.KindRoom},
		Summary: "Pause engagement leaderboards for a Space or standalone room",
		Effect:  framework.EffectChange, Handler: f.cmdDisable,
	}); err != nil {
		return err
	}
	metricParam := []framework.Parameter{{
		Name: "metric", Summary: "ranking: " + strings.Join(metricIDs(), ", "),
		Type: framework.ParameterEnum, Values: metricIDs(), Required: false,
	}}
	if err := host.Command(framework.CommandSpec{
		Name: "top10", Aliases: []string{"top10"}, ContextOnly: true,
		Summary: "Show this community's top 10 for a ranking", Parameters: metricParam,
		Effect: framework.EffectReadOnly, Handler: func(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
			return f.cmdTop(ctx, c, 10)
		},
	}); err != nil {
		return err
	}
	if err := host.Command(framework.CommandSpec{
		Name: "top20", Aliases: []string{"top20"}, ContextOnly: true,
		Summary: "Show this community's top 20 for a ranking", Parameters: metricParam,
		Effect: framework.EffectReadOnly, Handler: func(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
			return f.cmdTop(ctx, c, 20)
		},
	}); err != nil {
		return err
	}
	return host.Command(framework.CommandSpec{
		Name: "stats", Aliases: []string{"stats"}, ContextOnly: true,
		Summary: "Show your own engagement stats in this community",
		Effect:  framework.EffectReadOnly, Handler: f.cmdStats,
	})
}

func (f *Feature) cmdEnable(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	if c.Target.Kind == framework.KindRoom {
		if spaces := f.verifiedAncestors(c.Target.ID); len(spaces) > 0 || len(f.host.Spaces().Parents(c.Target.ID)) > 0 {
			return framework.Response{}, fmt.Errorf("this room belongs to a Space; enable engagement on that Space instead")
		}
		if info, ok := f.host.Rooms().Info(c.Target.ID); !ok || info.IsSpace() || info.IsDM() {
			return framework.Response{}, fmt.Errorf("engagement can only be enabled in a standalone group room")
		}
	}
	scope := scoreScope{kind: c.Target.Kind, id: c.Target.ID}
	if enabled, err := f.host.Enabled(scope.kind, scope.id); err == nil && enabled {
		return framework.Response{Text: "Engagement is already enabled for " + f.host.TargetLabel(c.Target) + "."}, nil
	}
	if err := f.host.SetEnabled(scope.kind, scope.id, true, f.enableConfig(scope), c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: "Engagement enabled for " + f.host.TargetLabel(c.Target) + ". Activity from now on is included; use !top10 or !stats in a participating room."}, nil
}

func (f *Feature) cmdDisable(_ context.Context, c *framework.CommandContext) (framework.Response, error) {
	scope := scoreScope{kind: c.Target.Kind, id: c.Target.ID}
	if enabled, err := f.host.Enabled(scope.kind, scope.id); err == nil && !enabled {
		return framework.Response{Text: "Engagement is already disabled for " + f.host.TargetLabel(c.Target) + "."}, nil
	}
	if err := f.host.SetEnabled(scope.kind, scope.id, false, nil, c.Actor); err != nil {
		return framework.Response{}, err
	}
	return framework.Response{Text: "Engagement paused for " + f.host.TargetLabel(c.Target) + ". Its start time is retained for a later re-enable."}, nil
}

func (f *Feature) readableScopes(actor id.UserID, roomID id.RoomID) []scoreScope {
	out := make([]scoreScope, 0)
	for _, scope := range f.scopesForRoom(roomID) {
		if f.scopeReadable(scope, actor) {
			out = append(out, scope)
		}
	}
	return out
}

func (f *Feature) cmdTop(ctx context.Context, c *framework.CommandContext, limit int) (framework.Response, error) {
	roomID := c.SourceRoom
	if roomID == "" {
		roomID = c.Target.ID
	}
	scopes := f.readableScopes(c.Actor, roomID)
	if len(scopes) == 0 {
		return framework.Response{Text: "Engagement is not enabled for this community, or you are not a member of its Space."}, nil
	}
	metricID := c.Arguments.String("metric")
	if metricID == "" {
		metricID = MetricMessages
	}
	def, ok := metricDef(metricID)
	if !ok {
		return framework.Response{Text: "Unknown ranking. Use one of: " + strings.Join(metricIDs(), ", ") + "."}, nil
	}
	sections := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scores, complete := f.scanScope(ctx, scope)
		type entry struct {
			user  id.UserID
			value int64
		}
		ranked := make([]entry, 0)
		for user, row := range scores {
			if value := row[metricID]; value > 0 {
				ranked = append(ranked, entry{user: user, value: value})
			}
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].value != ranked[j].value {
				return ranked[i].value > ranked[j].value
			}
			return ranked[i].user < ranked[j].user
		})
		if len(ranked) > limit {
			ranked = ranked[:limit]
		}
		label := f.host.Label(scope.kind, scope.id)
		var b strings.Builder
		fmt.Fprintf(&b, "Top %d · %s · %s", limit, def.Label, label)
		if len(ranked) == 0 {
			b.WriteString("\nNo qualifying activity yet.")
		}
		for i, item := range ranked {
			fmt.Fprintf(&b, "\n%d. %s — %d", i+1, displayName(f.host, roomID, item.user), item.value)
		}
		if !complete {
			b.WriteString("\nBased on a partial history scan; some rooms or older events were unavailable.")
		}
		sections = append(sections, b.String())
	}
	return framework.Response{Text: strings.Join(sections, "\n\n")}, nil
}

func (f *Feature) cmdStats(ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	roomID := c.SourceRoom
	if roomID == "" {
		roomID = c.Target.ID
	}
	scopes := f.readableScopes(c.Actor, roomID)
	if len(scopes) == 0 {
		return framework.Response{Text: "Engagement is not enabled for this community, or you are not a member of its Space."}, nil
	}
	sections := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scores, complete := f.scanScope(ctx, scope)
		row := scores[c.Actor]
		var b strings.Builder
		fmt.Fprintf(&b, "Your engagement · %s", f.host.Label(scope.kind, scope.id))
		for _, def := range Metrics {
			value := row[def.ID]
			fmt.Fprintf(&b, "\n%s: %d", def.Label, value)
			if next := nextMilestone(def, value); next > 0 {
				fmt.Fprintf(&b, " (next milestone: %d)", next)
			}
		}
		if !complete {
			b.WriteString("\nBased on a partial history scan; some rooms or older events were unavailable.")
		}
		sections = append(sections, b.String())
	}
	return framework.Response{Text: strings.Join(sections, "\n\n")}, nil
}

func nextMilestone(def MetricDef, current int64) int64 {
	for _, threshold := range def.Milestones {
		if threshold > current {
			return threshold
		}
	}
	return 0
}

// observe reacts to live activity only to find thresholds that were actually
// crossed by this event. It keeps no durable or in-memory totals: both sides
// of the crossing are computed from current Matrix history.
func (f *Feature) observe(ctx context.Context, evt framework.Event) error {
	roomID := evt.RoomID
	if roomID == "" || f.host.Rooms().Protected(roomID) {
		return nil
	}
	info, ok := f.host.Rooms().Info(roomID)
	if !ok || info.IsDM() {
		return nil
	}
	scopes := f.scopesForRoom(roomID)
	if len(scopes) == 0 {
		return nil
	}
	type delta struct {
		user   id.UserID
		values map[string]int64
	}
	var deltas []delta
	switch evt.Type.Type {
	case event.EventMessage.Type:
		fact, ok := f.messageScores(framework.TimelineEvent{
			ID: id.EventID(evt.ID), Sender: evt.Actor, Type: evt.Type.Type, Timestamp: evt.Timestamp, Content: evt.Content,
		})
		if !ok {
			return nil
		}
		deltas = append(deltas, delta{user: fact.user, values: fact.metric})
	case event.EventReaction.Type:
		reaction, ok := reactionFromEvent(framework.TimelineEvent{
			ID: id.EventID(evt.ID), Sender: evt.Actor, Type: evt.Type.Type, Timestamp: evt.Timestamp, Content: evt.Content,
		})
		if !ok {
			return nil
		}
		author, ok := f.cachedTargetAuthor(ctx, roomID, reaction.target, scopes)
		if !ok || author == reaction.user {
			return nil
		}
		deltas = append(deltas, delta{user: reaction.user, values: map[string]int64{MetricReactionsGiven: 1}})
		deltas = append(deltas, delta{user: author, values: map[string]int64{MetricReactionsReceived: 1}})
	default:
		return nil
	}
	for _, change := range deltas {
		awards := make(map[string]string)
		for _, scope := range scopes {
			cache := f.scopeCache(scope)
			cache.mu.Lock()
			if cache.loadedAt.IsZero() || time.Now().Sub(cache.loadedAt) >= scopeCacheTTL {
				facts, _ := f.scanScopeFacts(ctx, scope)
				cache.facts = facts
				cache.loadedAt = time.Now()
			}
			facts := cache.facts
			if facts.seen == nil {
				facts.seen = make(map[id.EventID]bool)
			}
			if facts.authors == nil {
				facts.authors = make(map[id.EventID]id.UserID)
			}
			eventKey := id.EventID(evt.ID)
			alreadySeen := facts.seen[eventKey]
			if evt.Type.Type == event.EventMessage.Type {
				facts.authors[eventKey] = change.user
			}
			label := f.host.Label(scope.kind, scope.id)
			for metricID, inc := range change.values {
				def, ok := metricDef(metricID)
				if !ok || inc <= 0 {
					continue
				}
				if !alreadySeen {
					facts.scores.add(change.user, metricID, inc)
				}
				value := facts.scores.value(change.user, metricID)
				before := value - inc
				if before < 0 {
					before = 0
				}
				highest := crossedMilestone(def, before, value)
				if highest > 0 {
					awards[metricID+"\x00"+label] = fmt.Sprintf("%d %s in %s", highest, strings.ToLower(def.Label), label)
				}
			}
			facts.seen[eventKey] = true
			cache.facts = facts
			cache.mu.Unlock()
		}
		if len(awards) == 0 {
			continue
		}
		keys := make([]string, 0, len(awards))
		for key := range awards {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		lines := make([]string, 0, len(keys))
		for _, key := range keys {
			lines = append(lines, awards[key])
		}
		lead := "new milestone: " + strings.Join(lines, ", ") + "!"
		line := funLine(change.user, lines[0], len(lines))
		if _, err := f.host.NotifyMention(ctx, roomID, change.user, lead, line, nil); err != nil {
			f.log.Warn().Err(err).Msg("failed to queue engagement milestone")
		}
	}
	return nil
}

func crossedMilestone(def MetricDef, before, after int64) int64 {
	var highest int64
	for _, threshold := range def.Milestones {
		if before < threshold && threshold <= after && threshold > highest {
			highest = threshold
		}
	}
	return highest
}

func funLine(user id.UserID, subject string, extra int) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(string(user)))
	_, _ = h.Write([]byte(subject))
	if extra > 0 {
		_, _ = h.Write([]byte{byte(extra)})
	}
	return milestoneLines[int(h.Sum32())%len(milestoneLines)]
}

func (f *Feature) scopeCache(scope scoreScope) *scopeCache {
	f.cacheMu.Lock()
	defer f.cacheMu.Unlock()
	if f.caches == nil {
		f.caches = make(map[string]*scopeCache)
	}
	key := scope.key()
	cache := f.caches[key]
	if cache == nil {
		if len(f.caches) >= 256 {
			// Bounded process-local cache; drop entries one at a time rather
			// than growing with Space churn.
			for existing := range f.caches {
				if existing != key {
					delete(f.caches, existing)
					break
				}
			}
		}
		cache = &scopeCache{}
		f.caches[key] = cache
	}
	return cache
}

func (f *Feature) scanScopeFacts(ctx context.Context, scope scoreScope) (timelineFacts, bool) {
	merged := timelineFacts{
		scores: make(scoreTable), authors: make(map[id.EventID]id.UserID),
		redacted: make(map[id.EventID]bool), seen: make(map[id.EventID]bool),
	}
	complete := true
	since := f.scopeSince(scope)
	for _, roomID := range f.scopeRooms(ctx, scope) {
		result, err := f.host.Timeline().Room(ctx, roomID, 10000)
		if err != nil {
			complete = false
			continue
		}
		if !result.Complete {
			complete = false
		}
		facts := f.analyzeTimeline(result.Events, since)
		merged.scores.addTable(facts.scores)
		for key, value := range facts.authors {
			merged.authors[key] = value
		}
		for key, value := range facts.redacted {
			if value {
				merged.redacted[key] = true
			}
		}
		for key, value := range facts.seen {
			if value {
				merged.seen[key] = true
			}
		}
	}
	return merged, complete
}

func (f *Feature) cachedTargetAuthor(ctx context.Context, roomID id.RoomID, target id.EventID, scopes []scoreScope) (id.UserID, bool) {
	for _, scope := range scopes {
		cache := f.scopeCache(scope)
		cache.mu.Lock()
		if cache.loadedAt.IsZero() || time.Now().Sub(cache.loadedAt) >= scopeCacheTTL {
			facts, _ := f.scanScopeFacts(ctx, scope)
			cache.facts = facts
			cache.loadedAt = time.Now()
		}
		author, ok := cache.facts.authors[target]
		redacted := cache.facts.redacted[target]
		cache.mu.Unlock()
		if redacted {
			return "", false
		}
		if ok {
			return author, true
		}
	}
	return f.targetAuthor(ctx, roomID, target)
}

func (f *Feature) targetAuthor(ctx context.Context, roomID id.RoomID, target id.EventID) (id.UserID, bool) {
	result, err := f.host.Timeline().Room(ctx, roomID, 10000)
	if err != nil {
		return "", false
	}
	facts := f.analyzeTimeline(result.Events, time.Time{})
	if facts.redacted[target] {
		return "", false
	}
	author, ok := facts.authors[target]
	return author, ok
}
