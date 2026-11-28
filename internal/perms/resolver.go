// SPDX-License-Identifier: GPL-3.0-or-later

// Package perms resolves whether an actor may use a tool in a given room.
//
// The model is intentionally explicit:
//
//   - System roles (owner, admin, moderator, everyone) are implicit and derived
//     from OWNER_MXIDS and the room power levels, so a room admin does not need
//     a manual database entry.
//   - Custom groups bundle subjects (user, room, space, everyone).
//   - Grants attach a tool + action + scope + conditions to a group.
//   - A tool may restrict itself to a set of group slugs via required_groups.
//   - The most specific scope wins; a deny at that specificity wins over allow.
package perms

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

// ActionInvoke is the default action checked before a tool runs.
const ActionInvoke = "invoke"

// ActionConfigure covers changing tool configuration.
const ActionConfigure = "configure"

// Request describes the environment of a single permission check.
type Request struct {
	Actor       string
	RoomID      string
	Spaces      []string
	RoomType    string
	IsDM        bool
	IsCall      bool
	IsThread    bool
	Encrypted   bool
	ActorPL     int
	ActorJoined bool
	BotPL       int
}

// ToolSpec is the subset of a tools record that affects authorisation.
type ToolSpec struct {
	Key             string
	Enabled         bool
	DMAllowed       bool
	RoomAllowed     bool
	SpaceAllowed    bool
	ThreadAllowed   bool
	CallAllowed     bool
	MinPowerLevel   int
	DefaultPolicy   string
	RequiredGroups  []string
	CooldownSeconds int
	RateLimit       json.RawMessage
}

// Decision is the resolver's verdict plus enough detail to audit it.
type Decision struct {
	Allowed     bool     `json:"allowed"`
	Reason      string   `json:"reason"`
	Roles       []string `json:"roles"`
	Groups      []string `json:"groups"`
	Rule        string   `json:"rule"`
	Scope       string   `json:"scope"`
	Specificity int      `json:"specificity"`
}

type group struct {
	ID       string
	Slug     string
	Name     string
	Priority int
	Enabled  bool
	IsSystem bool
}

type member struct {
	GroupID     string
	SubjectType string
	SubjectID   string
	ExpiresAt   time.Time
}

type grant struct {
	GroupID    string
	Tool       string
	Actions    []string
	Effect     string
	ScopeType  string
	ScopeID    string
	Conditions conditions
	Priority   int
	Enabled    bool
}

type conditions struct {
	MinPowerLevel    *int        `json:"min_power_level,omitempty"`
	RequireDM        bool        `json:"require_dm,omitempty"`
	RequireCall      bool        `json:"require_call,omitempty"`
	RequireJoined    *bool       `json:"require_joined,omitempty"`
	RequireEncrypted bool        `json:"require_encrypted,omitempty"`
	RoomTypes        []string    `json:"room_types,omitempty"`
	Spaces           []string    `json:"spaces,omitempty"`
	Time             *timeWindow `json:"time,omitempty"`
}

type timeWindow struct {
	Start string   `json:"start"`
	End   string   `json:"end"`
	Days  []string `json:"days,omitempty"`
	TZ    string   `json:"tz,omitempty"`
}

type snapshot struct {
	groups  map[string]*group
	bySlug  map[string]*group
	members []member
	grants  map[string][]grant // keyed by tool, "*" for wildcard
	loaded  time.Time
}

// Resolver evaluates permissions against a periodically refreshed snapshot.
type Resolver struct {
	app       core.App
	log       zerolog.Logger
	cfg       *config.Config
	resolveMu sync.Mutex
	snap      *snapshot
	ttl       time.Duration

	settingsMu  sync.Mutex
	settingsVal pb.Settings
	settingsAt  time.Time
}

// New creates a resolver.
func New(app core.App, cfg *config.Config, log zerolog.Logger) *Resolver {
	return &Resolver{
		app: app,
		cfg: cfg,
		log: log.With().Str("component", "perms").Logger(),
		ttl: 20 * time.Second,
	}
}

// Invalidate forces the next check to reload groups and grants.
func (r *Resolver) Invalidate() {
	r.resolveMu.Lock()
	r.snap = nil
	r.resolveMu.Unlock()
	r.settingsMu.Lock()
	r.settingsAt = time.Time{}
	r.settingsMu.Unlock()
}

// Resolve answers a permission question.
func (r *Resolver) Resolve(ctx context.Context, req Request, spec ToolSpec) Decision {
	snap, err := r.snapshot()
	if err != nil {
		return Decision{Allowed: false, Reason: "permission data unavailable: " + err.Error()}
	}

	if !spec.Enabled {
		return Decision{Allowed: false, Reason: "tool is disabled"}
	}
	if reason := contextGate(req, spec); reason != "" {
		return Decision{Allowed: false, Reason: reason}
	}
	if req.ActorPL < spec.MinPowerLevel && spec.MinPowerLevel > 0 {
		return Decision{Allowed: false, Reason: fmt.Sprintf("requires room power level %d (you have %d)", spec.MinPowerLevel, req.ActorPL)}
	}

	roles := r.roles(req, snap)
	matchedGroups := r.groupMemberships(req, snap, spec.RequiredGroups, roles)
	if len(spec.RequiredGroups) > 0 && len(matchedGroups) == 0 {
		return Decision{
			Allowed: false,
			Reason:  "no membership in the groups required by this tool",
			Roles:   roles,
			Groups:  matchedGroups,
		}
	}

	// matchedGroups holds slugs for reporting and required_groups filtering;
	// grants reference group record IDs.
	groupSet := make(map[string]struct{}, len(matchedGroups))
	for _, slug := range matchedGroups {
		if g := snap.bySlug[slug]; g != nil {
			groupSet[g.ID] = struct{}{}
		}
	}

	candidates := make([]grant, 0, 8)
	for _, g := range snap.grants[spec.Key] {
		if _, ok := groupSet[g.GroupID]; !ok {
			continue
		}
		if !g.Enabled || !hasAction(g.Actions, ActionInvoke) {
			continue
		}
		if !scopeMatches(g, req) {
			continue
		}
		if !conditionsMatch(g.Conditions, req) {
			continue
		}
		candidates = append(candidates, g)
	}

	if len(candidates) == 0 {
		// Wildcard grants apply to every tool.
		for _, g := range snap.grants["*"] {
			if _, ok := groupSet[g.GroupID]; !ok {
				continue
			}
			if !g.Enabled || !hasAction(g.Actions, ActionInvoke) {
				continue
			}
			if !scopeMatches(g, req) || !conditionsMatch(g.Conditions, req) {
				continue
			}
			candidates = append(candidates, g)
		}
	}

	if len(candidates) == 0 {
		allowed := spec.DefaultPolicy == pb.PolicyAllow
		reason := "no matching grant; default policy is " + spec.DefaultPolicy
		if allowed {
			return Decision{Allowed: true, Reason: reason, Roles: roles, Groups: matchedGroups, Rule: "default", Scope: "global"}
		}
		return Decision{Allowed: false, Reason: reason, Roles: roles, Groups: matchedGroups, Rule: "default", Scope: "global"}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		si, sj := specificity(candidates[i]), specificity(candidates[j])
		if si != sj {
			return si > sj
		}
		if candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority > candidates[j].Priority
		}
		return candidates[i].Effect == pb.EffectDeny && candidates[j].Effect != pb.EffectDeny
	})

	best := candidates[0]
	bestSpec := specificity(best)
	sameLevel := candidates[:0]
	for _, c := range candidates {
		if specificity(c) == bestSpec {
			sameLevel = append(sameLevel, c)
		}
	}
	for _, c := range sameLevel {
		if c.Effect == pb.EffectDeny {
			groupSlug := ""
			if g := snap.groups[c.GroupID]; g != nil {
				groupSlug = g.Slug
			}
			return Decision{
				Allowed:     false,
				Reason:      fmt.Sprintf("denied by group %s in %s scope", groupSlug, c.ScopeType),
				Roles:       roles,
				Groups:      matchedGroups,
				Rule:        groupSlug,
				Scope:       c.ScopeType,
				Specificity: bestSpec,
			}
		}
	}

	groupSlug := ""
	if g := snap.groups[best.GroupID]; g != nil {
		groupSlug = g.Slug
	}
	return Decision{
		Allowed:     true,
		Reason:      fmt.Sprintf("allowed by group %s in %s scope", groupSlug, best.ScopeType),
		Roles:       roles,
		Groups:      matchedGroups,
		Rule:        groupSlug,
		Scope:       best.ScopeType,
		Specificity: bestSpec,
	}
}

// roles derives the implicit roles of the actor. Roles are hierarchical:
// owner implies admin implies moderator implies everyone.
func (r *Resolver) roles(req Request, snap *snapshot) []string {
	settings := r.settings()
	owners := make(map[string]struct{}, len(r.cfg.Bot.OwnerMXIDs))
	for _, o := range r.cfg.Bot.OwnerMXIDs {
		owners[o] = struct{}{}
	}
	_, isEnvOwner := owners[req.Actor]

	isOwner := isEnvOwner || r.inGroup(req, snap, pb.GroupOwner)
	isAdmin := isOwner || req.ActorPL >= settings.AdminPowerLevel || r.inGroup(req, snap, pb.GroupAdmin)
	isModerator := isAdmin || req.ActorPL >= settings.ModeratorPowerLevel || r.inGroup(req, snap, pb.GroupModerator)

	roles := []string{pb.GroupEveryone}
	if isModerator {
		roles = append(roles, pb.GroupModerator)
	}
	if isAdmin {
		roles = append(roles, pb.GroupAdmin)
	}
	if isOwner {
		roles = append(roles, pb.GroupOwner)
	}
	return roles
}

func (r *Resolver) inGroup(req Request, snap *snapshot, slug string) bool {
	g := snap.bySlug[slug]
	if g == nil {
		return false
	}
	for _, m := range snap.members {
		if m.GroupID != g.ID {
			continue
		}
		if m.SubjectType == pb.SubjectUser && m.SubjectID == req.Actor && !expired(m.ExpiresAt) {
			return true
		}
	}
	return false
}

// groupMemberships returns the slugs of every group that applies to the actor,
// room or one of its spaces. Implicit system roles count as membership so that
// grants attached to the admin/moderator/owner groups work without a manual row.
func (r *Resolver) groupMemberships(req Request, snap *snapshot, required, roles []string) []string {
	requiredSet := make(map[string]struct{}, len(required))
	for _, s := range required {
		requiredSet[s] = struct{}{}
	}
	spaceSet := make(map[string]struct{}, len(req.Spaces))
	for _, s := range req.Spaces {
		spaceSet[s] = struct{}{}
	}

	out := make([]string, 0, 8)
	add := func(g *group) {
		if g == nil || !g.Enabled {
			return
		}
		if len(requiredSet) > 0 {
			if _, ok := requiredSet[g.Slug]; !ok {
				return
			}
		}
		out = append(out, g.Slug)
	}

	for _, role := range roles {
		add(snap.bySlug[role])
	}

	for _, m := range snap.members {
		if expired(m.ExpiresAt) {
			continue
		}
		g := snap.groups[m.GroupID]
		switch m.SubjectType {
		case pb.SubjectEveryone:
			add(g)
		case pb.SubjectUser:
			if m.SubjectID == req.Actor {
				add(g)
			}
		case pb.SubjectRoom:
			if m.SubjectID == req.RoomID {
				add(g)
			}
		case pb.SubjectSpace:
			if _, ok := spaceSet[m.SubjectID]; ok {
				add(g)
			}
		}
	}

	// Everyone applies even without an explicit membership row.
	add(snap.bySlug[pb.GroupEveryone])
	return dedupe(out)
}

func contextGate(req Request, spec ToolSpec) string {
	switch {
	case req.IsCall && !spec.CallAllowed:
		return "tool is not available in call rooms"
	case req.IsDM && !spec.DMAllowed:
		return "tool is not available in direct messages"
	case req.RoomType == pb.RoomTypeSpace && !spec.SpaceAllowed:
		return "tool is not available in spaces"
	case req.IsThread && !spec.ThreadAllowed:
		return "tool is not available in threads"
	case !req.IsDM && req.RoomType != pb.RoomTypeSpace && !spec.RoomAllowed:
		return "tool is not available in rooms"
	}
	return ""
}

func scopeMatches(g grant, req Request) bool {
	switch g.ScopeType {
	case "", pb.ScopeGlobal:
		return true
	case pb.ScopeUser:
		return g.ScopeID == req.Actor
	case pb.ScopeRoom:
		return g.ScopeID == req.RoomID
	case pb.ScopeSpace:
		for _, s := range req.Spaces {
			if s == g.ScopeID {
				return true
			}
		}
	}
	return false
}

func conditionsMatch(c conditions, req Request) bool {
	if c.MinPowerLevel != nil && req.ActorPL < *c.MinPowerLevel {
		return false
	}
	if c.RequireDM && !req.IsDM {
		return false
	}
	if c.RequireCall && !req.IsCall {
		return false
	}
	if c.RequireJoined != nil && *c.RequireJoined && !req.ActorJoined {
		return false
	}
	if c.RequireEncrypted && !req.Encrypted {
		return false
	}
	if len(c.RoomTypes) > 0 && !contains(c.RoomTypes, req.RoomType) {
		return false
	}
	if len(c.Spaces) > 0 {
		found := false
		for _, s := range req.Spaces {
			if contains(c.Spaces, s) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if c.Time != nil && !inTimeWindow(*c.Time, time.Now()) {
		return false
	}
	return true
}

func inTimeWindow(w timeWindow, now time.Time) bool {
	loc := now.Location()
	if w.TZ != "" {
		if parsed, err := time.LoadLocation(w.TZ); err == nil {
			loc = parsed
		}
	}
	local := now.In(loc)
	if len(w.Days) > 0 {
		day := strings.ToLower(local.Format("Mon"))
		day3 := day[:3]
		ok := false
		for _, d := range w.Days {
			d = strings.ToLower(strings.TrimSpace(d))
			if d == day || d == day3 || d == strings.ToLower(local.Format("Monday")) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if w.Start == "" || w.End == "" {
		return true
	}
	start, err1 := time.Parse("15:04", w.Start)
	end, err2 := time.Parse("15:04", w.End)
	if err1 != nil || err2 != nil {
		return true
	}
	minutes := local.Hour()*60 + local.Minute()
	startMin := start.Hour()*60 + start.Minute()
	endMin := end.Hour()*60 + end.Minute()
	if startMin <= endMin {
		return minutes >= startMin && minutes <= endMin
	}
	// Window crosses midnight.
	return minutes >= startMin || minutes <= endMin
}

func specificity(g grant) int {
	switch g.ScopeType {
	case pb.ScopeUser:
		return 4
	case pb.ScopeRoom:
		return 3
	case pb.ScopeSpace:
		return 2
	default:
		return 1
	}
}

func hasAction(actions []string, action string) bool {
	if len(actions) == 0 {
		return action == ActionInvoke
	}
	for _, a := range actions {
		if a == action || a == "*" {
			return true
		}
	}
	return false
}

func expired(t time.Time) bool {
	return !t.IsZero() && t.Before(time.Now())
}

func contains(list []string, value string) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}

func dedupe(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := list[:0]
	for _, v := range list {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func (r *Resolver) settings() pb.Settings {
	r.settingsMu.Lock()
	defer r.settingsMu.Unlock()
	if !r.settingsAt.IsZero() && time.Since(r.settingsAt) < 5*time.Second {
		return r.settingsVal
	}
	s, err := pb.LoadSettings(r.app, r.cfg.Matrix)
	if err != nil {
		s = pb.DefaultSettings(r.cfg.Matrix)
	}
	r.settingsVal = s
	r.settingsAt = time.Now()
	return s
}

func (r *Resolver) snapshot() (*snapshot, error) {
	r.resolveMu.Lock()
	defer r.resolveMu.Unlock()
	if r.snap != nil && time.Since(r.snap.loaded) < r.ttl {
		return r.snap, nil
	}
	snap, err := r.load()
	if err != nil {
		if r.snap != nil {
			r.log.Warn().Err(err).Msg("permission reload failed, using stale snapshot")
			return r.snap, nil
		}
		return nil, err
	}
	r.snap = snap
	return snap, nil
}

func (r *Resolver) load() (*snapshot, error) {
	snap := &snapshot{
		groups: make(map[string]*group),
		bySlug: make(map[string]*group),
		grants: make(map[string][]grant),
		loaded: time.Now(),
	}

	groupsCol, err := r.app.FindCollectionByNameOrId(pb.CollectionGroups)
	if err != nil {
		return nil, err
	}
	groupRecords, err := r.app.FindAllRecords(groupsCol)
	if err != nil {
		return nil, err
	}
	for _, rec := range groupRecords {
		g := &group{
			ID:       rec.Id,
			Slug:     rec.GetString(pb.FieldSlug),
			Name:     rec.GetString(pb.FieldName),
			Priority: rec.GetInt(pb.FieldPriority),
			Enabled:  rec.GetBool(pb.FieldEnabled),
			IsSystem: rec.GetBool(pb.FieldIsSystem),
		}
		snap.groups[g.ID] = g
		snap.bySlug[g.Slug] = g
	}

	memberRecords, err := r.app.FindAllRecords(pb.CollectionGroupMembers)
	if err != nil {
		return nil, err
	}
	for _, rec := range memberRecords {
		snap.members = append(snap.members, member{
			GroupID:     rec.GetString(pb.FieldGroup),
			SubjectType: rec.GetString(pb.FieldSubjectType),
			SubjectID:   rec.GetString(pb.FieldSubjectID),
			ExpiresAt:   pb.TimeOf(rec, pb.FieldExpiresAt),
		})
	}

	grantRecords, err := r.app.FindAllRecords(pb.CollectionGrants)
	if err != nil {
		return nil, err
	}
	for _, rec := range grantRecords {
		g := grant{
			GroupID:   rec.GetString(pb.FieldGroup),
			Tool:      rec.GetString(pb.FieldTool),
			Effect:    rec.GetString(pb.FieldEffect),
			ScopeType: rec.GetString(pb.FieldScopeType),
			ScopeID:   rec.GetString(pb.FieldScopeID),
			Priority:  rec.GetInt(pb.FieldPriority),
			Enabled:   rec.GetBool(pb.FieldEnabled),
		}
		_ = decodeInto(rec.Get(pb.FieldActions), &g.Actions)
		_ = decodeInto(rec.Get(pb.FieldConditions), &g.Conditions)
		snap.grants[g.Tool] = append(snap.grants[g.Tool], g)
	}

	// Deterministic ordering for stable decisions.
	for key := range snap.grants {
		sort.SliceStable(snap.grants[key], func(i, j int) bool {
			return snap.grants[key][i].Priority > snap.grants[key][j].Priority
		})
	}
	return snap, nil
}

func decodeInto(raw any, out any) error {
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
