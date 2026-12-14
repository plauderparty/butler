// SPDX-License-Identifier: GPL-3.0-or-later

// Package tools contains the tool registry and the built-in tool set.
//
// A tool is a self-contained unit with metadata, one or more commands and an
// Execute method. Everything about a tool's availability is data in PocketBase
// (enabled flag, default policy, required groups, scopes, rate limits); the Go
// code only defines behaviour and defaults.
package tools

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
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/perms"
)

// Command is one user-facing entry point of a tool.
type Command struct {
	Name        string `json:"name"`
	Usage       string `json:"usage"`
	Description string `json:"description"`
}

// Meta describes a tool to the registry and the admin UI.
type Meta struct {
	Key             string
	Name            string
	Description     string
	Category        string
	Plugin          string
	Builtin         bool
	DMAllowed       bool
	RoomAllowed     bool
	SpaceAllowed    bool
	ThreadAllowed   bool
	CallAllowed     bool
	MinPowerLevel   int
	DefaultPolicy   string
	RequiredGroups  []string
	CooldownSeconds int
	Commands        []Command
	Version         string
}

// Result is what a tool returns to be sent back to Matrix.
type Result struct {
	Text     string
	HTML     string
	Notice   bool
	Mentions []id.UserID
	NoReply  bool
}

// Tool is the interface every tool implements.
type Tool interface {
	Key() string
	Meta() Meta
	Commands() []Command
	Execute(ctx context.Context, inv *Invocation) (*Result, error)
}

// Invocation carries the resolved environment of a command.
type Invocation struct {
	Bot       *matrix.Bot
	Registry  *Registry
	Directory *directory.Service
	Actor     id.UserID
	RoomID    id.RoomID
	Event     *event.Event
	Env       *matrix.Context
	Command   string
	Args      []string
	Raw       string
	Spec      perms.ToolSpec
	Decision  perms.Decision
}

// ArgsText joins the remaining arguments.
func (i *Invocation) ArgsText() string { return strings.Join(i.Args, " ") }

// Registry maps commands to tools and enforces permission, rate limits and
// auditing around execution.
type Registry struct {
	bot       *matrix.Bot
	resolver  *perms.Resolver
	directory *directory.Service
	log       zerolog.Logger

	mu        sync.RWMutex
	tools     map[string]Tool
	byCommand map[string]Tool

	pluginGate func(string) bool

	scopesMu sync.Mutex
	scopesAt time.Time
	scopes   []*core.Record

	limiter *Limiter
}

// NewRegistry creates an empty registry bound to the bot.
func NewRegistry(bot *matrix.Bot, resolver *perms.Resolver, log zerolog.Logger) *Registry {
	return &Registry{
		bot:       bot,
		resolver:  resolver,
		log:       log.With().Str("component", "tools").Logger(),
		tools:     make(map[string]Tool),
		byCommand: make(map[string]Tool),
		limiter:   NewLimiter(),
	}
}

// SetDirectory wires the public directory service for directory tools.
func (r *Registry) SetDirectory(d *directory.Service) { r.directory = d }

// SetPluginGate disables tools whose owning plugin is disabled.
func (r *Registry) SetPluginGate(fn func(string) bool) { r.pluginGate = fn }

// Register adds a tool. Registering two tools with the same command panics at
// startup, which is a programming error, not a runtime condition.
func (r *Registry) Register(tool Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := tool.Key()
	if _, exists := r.tools[key]; exists {
		panic("tool registered twice: " + key)
	}
	r.tools[key] = tool
	for _, cmd := range tool.Commands() {
		name := strings.ToLower(cmd.Name)
		if _, exists := r.byCommand[name]; exists {
			panic("command registered twice: " + name)
		}
		r.byCommand[name] = tool
	}
}

// Keys returns all registered tool keys.
func (r *Registry) Keys() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.tools))
	for key := range r.tools {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Tool returns a registered tool by key.
func (r *Registry) Tool(key string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[key]
	return t, ok
}

// SyncBuiltins creates missing tool rows and refreshes descriptive metadata.
// Administrative fields (enabled, policy, scopes, limits) are never overwritten.
func (r *Registry) SyncBuiltins() error {
	collection, err := r.bot.App().FindCollectionByNameOrId(pb.CollectionTools)
	if err != nil {
		return err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, tool := range r.tools {
		meta := tool.Meta()
		rec, err := r.bot.App().FindFirstRecordByFilter(pb.CollectionTools,
			"key = {:key}", map[string]any{"key": meta.Key})
		created := false
		if err != nil {
			rec = core.NewRecord(collection)
			rec.Set(pb.FieldKey, meta.Key)
			created = true
		}
		rec.Set(pb.FieldName, meta.Name)
		rec.Set(pb.FieldDescription, meta.Description)
		rec.Set(pb.FieldCategory, meta.Category)
		rec.Set(pb.FieldCommands, meta.Commands)
		rec.Set(pb.FieldVersion, meta.Version)
		rec.Set(pb.FieldBuiltin, meta.Builtin)
		rec.Set(pb.FieldPlugin, meta.Plugin)
		if created {
			rec.Set(pb.FieldEnabled, true)
			rec.Set(pb.FieldDMAllowed, meta.DMAllowed)
			rec.Set(pb.FieldRoomAllowed, meta.RoomAllowed)
			rec.Set(pb.FieldSpaceAllowed, meta.SpaceAllowed)
			rec.Set(pb.FieldThreadAllowed, meta.ThreadAllowed)
			rec.Set(pb.FieldCallAllowed, meta.CallAllowed)
			rec.Set(pb.FieldMinPowerLevel, meta.MinPowerLevel)
			rec.Set(pb.FieldDefaultPolicy, meta.DefaultPolicy)
			rec.Set(pb.FieldRequiredGroups, meta.RequiredGroups)
			rec.Set(pb.FieldCooldownSeconds, meta.CooldownSeconds)
			rec.Set(pb.FieldRateLimit, map[string]any{})
			rec.Set(pb.FieldConfig, map[string]any{})
		}
		if err := r.bot.App().Save(rec); err != nil {
			return fmt.Errorf("sync tool %s: %w", meta.Key, err)
		}
	}
	r.resolver.Invalidate()
	return nil
}

// HandleMatrixEvent parses a message and dispatches it to a tool.
func (r *Registry) HandleMatrixEvent(ctx context.Context, evt *event.Event) {
	if evt == nil || evt.RoomID == "" {
		return
	}
	content := evt.Content.AsMessage()
	if content.NewContent != nil {
		return // edit
	}
	switch content.MsgType {
	case event.MsgText, event.MsgNotice, event.MsgEmote:
	default:
		return
	}
	body := strings.TrimSpace(content.Body)
	if body == "" {
		return
	}

	settings := r.bot.Settings()
	prefix, rest, ok := splitPrefix(body, settings.CommandPrefixes)
	if !ok {
		return
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return
	}
	command := strings.ToLower(fields[0])
	args := fields[1:]

	r.mu.RLock()
	tool, exists := r.byCommand[command]
	r.mu.RUnlock()
	if !exists {
		if ok, _ := r.limiter.Allow("__unknown", string(evt.Sender), string(evt.RoomID),
			perms.ToolSpec{CooldownSeconds: 2}); ok {
			r.reply(ctx, evt, fmt.Sprintf("Unknown command %q. Try %shelp.", command, prefix))
		}
		return
	}
	if plugin := tool.Meta().Plugin; plugin != "" && r.pluginGate != nil && !r.pluginGate(plugin) {
		return
	}

	// Global abuse guard before any per-tool database work. The values are
	// configurable in PocketBase, but remain a hard ceiling shared by plugins.
	globalLimit := perms.ToolSpec{RateLimit: []byte(fmt.Sprintf(
		`{"per_user_per_minute":%d,"per_room_per_minute":%d}`,
		settings.CommandUserPerMinute, settings.CommandRoomPerMinute))}
	if ok, _ := r.limiter.Allow("__commands", string(evt.Sender), string(evt.RoomID), globalLimit); !ok {
		return
	}

	env := r.bot.ContextFor(evt.Sender, evt)
	req := perms.Request{
		Actor:       string(evt.Sender),
		RoomID:      string(evt.RoomID),
		Spaces:      roomIDsToStrings(env.Spaces),
		RoomType:    env.Kind,
		IsDM:        env.IsDM,
		IsCall:      env.IsCall,
		IsThread:    env.IsThread,
		Encrypted:   env.Encrypted,
		ActorPL:     env.ActorPL,
		ActorJoined: env.ActorJoined,
		BotPL:       env.BotPL,
	}
	spec, err := r.ToolSpecFor(tool.Key(), req)
	if err != nil {
		r.log.Warn().Err(err).Str("tool", tool.Key()).Msg("failed to load tool spec")
		r.reply(ctx, evt, "This tool is not configured correctly. An administrator has been notified.")
		r.Audit(AuditEntry{Actor: string(evt.Sender), Tool: tool.Key(), Action: command, RoomID: string(evt.RoomID), EventID: string(evt.ID), Result: pb.ResultError, Detail: err.Error()})
		return
	}

	decision := r.resolver.Resolve(ctx, req, spec)
	if !decision.Allowed {
		// Rate limit denial replies and audit rows too, otherwise any user can
		// flood the database by repeating a forbidden command.
		if ok, _ := r.limiter.Allow("deny|"+tool.Key(), string(evt.Sender), string(evt.RoomID),
			perms.ToolSpec{CooldownSeconds: 2}); !ok {
			return
		}
		r.Audit(AuditEntry{
			Actor:   string(evt.Sender),
			Role:    strings.Join(decision.Roles, ","),
			Tool:    tool.Key(),
			Action:  command,
			RoomID:  string(evt.RoomID),
			SpaceID: firstSpace(env.Spaces),
			EventID: string(evt.ID),
			Args:    args,
			Result:  pb.ResultDeny,
			Detail:  decision.Reason,
		})
		r.reply(ctx, evt, "Permission denied: "+decision.Reason)
		return
	}

	if ok, retry := r.limiter.Allow(tool.Key(), string(evt.Sender), string(evt.RoomID), spec); !ok {
		r.reply(ctx, evt, fmt.Sprintf("Slow down. Try again in %s.", retry.Round(time.Second)))
		return
	}

	inv := &Invocation{
		Bot:       r.bot,
		Registry:  r,
		Directory: r.directory,
		Actor:     evt.Sender,
		RoomID:    evt.RoomID,
		Event:     evt,
		Env:       env,
		Command:   command,
		Args:      args,
		Raw:       rest,
		Spec:      spec,
		Decision:  decision,
	}

	spaces := make([]id.RoomID, len(env.Spaces))
	copy(spaces, env.Spaces)
	r.bot.Publish(ctx, events.Event{
		ID:        string(evt.ID),
		Kind:      events.KindCommand,
		RoomID:    evt.RoomID,
		SpaceIDs:  spaces,
		Actor:     evt.Sender,
		Type:      evt.Type,
		Timestamp: time.UnixMilli(evt.Timestamp),
		RoomType:  env.Kind,
		IsDM:      env.IsDM,
		IsCall:    env.IsCall,
		IsThread:  env.IsThread,
		Encrypted: env.Encrypted,
		Command:   command,
	})

	start := time.Now()
	result, err := r.execute(ctx, tool, inv)
	elapsed := time.Since(start)

	entry := AuditEntry{
		Actor:    string(evt.Sender),
		Role:     strings.Join(decision.Roles, ","),
		Tool:     tool.Key(),
		Action:   command,
		RoomID:   string(evt.RoomID),
		SpaceID:  firstSpace(env.Spaces),
		EventID:  string(evt.ID),
		Args:     args,
		Duration: elapsed,
		Result:   pb.ResultOK,
	}
	if err != nil {
		entry.Result = pb.ResultError
		entry.Detail = err.Error()
		r.log.Warn().Err(err).Str("tool", tool.Key()).Str("actor", string(evt.Sender)).Msg("tool execution failed")
		r.reply(ctx, evt, "Error: "+err.Error())
	} else if result != nil && !result.NoReply && result.Text != "" {
		if result.HTML != "" {
			r.send(ctx, evt.RoomID, result.Text, result.HTML, result.Notice, result.Mentions, env.ThreadRoot)
		} else {
			r.send(ctx, evt.RoomID, result.Text, "", result.Notice, result.Mentions, env.ThreadRoot)
		}
	}
	r.Audit(entry)
}

func (r *Registry) execute(ctx context.Context, tool Tool, inv *Invocation) (result *Result, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("tool panicked: %v", rec)
		}
	}()
	execCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return tool.Execute(execCtx, inv)
}

// ToolSpec loads the authoritative authorisation data for a tool.
func (r *Registry) ToolSpec(key string) (perms.ToolSpec, error) {
	rec, err := r.bot.App().FindFirstRecordByFilter(pb.CollectionTools,
		"key = {:key}", map[string]any{"key": key})
	if err != nil {
		tool, ok := r.Tool(key)
		if !ok {
			return perms.ToolSpec{}, fmt.Errorf("unknown tool %q", key)
		}
		meta := tool.Meta()
		return perms.ToolSpec{
			Key:            meta.Key,
			Enabled:        true,
			DMAllowed:      meta.DMAllowed,
			RoomAllowed:    meta.RoomAllowed,
			SpaceAllowed:   meta.SpaceAllowed,
			ThreadAllowed:  meta.ThreadAllowed,
			CallAllowed:    meta.CallAllowed,
			MinPowerLevel:  meta.MinPowerLevel,
			DefaultPolicy:  meta.DefaultPolicy,
			RequiredGroups: meta.RequiredGroups,
		}, nil
	}

	spec := perms.ToolSpec{
		Key:             rec.GetString(pb.FieldKey),
		Enabled:         rec.GetBool(pb.FieldEnabled),
		DMAllowed:       rec.GetBool(pb.FieldDMAllowed),
		RoomAllowed:     rec.GetBool(pb.FieldRoomAllowed),
		SpaceAllowed:    rec.GetBool(pb.FieldSpaceAllowed),
		ThreadAllowed:   rec.GetBool(pb.FieldThreadAllowed),
		CallAllowed:     rec.GetBool(pb.FieldCallAllowed),
		MinPowerLevel:   rec.GetInt(pb.FieldMinPowerLevel),
		DefaultPolicy:   rec.GetString(pb.FieldDefaultPolicy),
		CooldownSeconds: rec.GetInt(pb.FieldCooldownSeconds),
	}
	if raw := rec.Get(pb.FieldRequiredGroups); raw != nil {
		if data, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(data, &spec.RequiredGroups)
		}
	}
	if raw := rec.Get(pb.FieldRateLimit); raw != nil {
		if data, err := json.Marshal(raw); err == nil {
			spec.RateLimit = data
		}
	}
	if spec.DefaultPolicy == "" {
		spec.DefaultPolicy = pb.PolicyDeny
	}
	return spec, nil
}

// ToolRow returns the raw tools record for admin commands.
func (r *Registry) ToolRow(key string) (*core.Record, error) {
	return r.bot.App().FindFirstRecordByFilter(pb.CollectionTools,
		"key = {:key}", map[string]any{"key": key})
}

// InvalidateScopes drops the cached tool_scopes rows.
func (r *Registry) InvalidateScopes() {
	r.scopesMu.Lock()
	r.scopes = nil
	r.scopesAt = time.Time{}
	r.scopesMu.Unlock()
}

// ToolSpecFor returns the base tool spec with the most specific enabled
// tool_scopes override applied. This is what gives rooms and spaces their own
// rate limits and enable/disable switches.
func (r *Registry) ToolSpecFor(key string, req perms.Request) (perms.ToolSpec, error) {
	spec, err := r.ToolSpec(key)
	if err != nil {
		return spec, err
	}
	if tool, ok := r.Tool(key); ok {
		if plugin := tool.Meta().Plugin; plugin != "" && r.pluginGate != nil && !r.pluginGate(plugin) {
			spec.Enabled = false
			return spec, nil
		}
	}
	records := r.scopeRecords()
	type scoped struct {
		rec         *core.Record
		specificity int
	}
	matches := make([]scoped, 0, 4)
	for _, rec := range records {
		if rec.GetString(pb.FieldTool) != key || !rec.GetBool(pb.FieldScopeEnabled) {
			continue
		}
		if !toolScopeMatches(rec, req) {
			continue
		}
		matches = append(matches, scoped{rec: rec, specificity: toolScopeSpecificity(rec.GetString(pb.FieldScopeType))})
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].specificity < matches[j].specificity })
	for _, match := range matches {
		applyToolScope(&spec, match.rec)
	}
	return spec, nil
}

type toolScopeConfig struct {
	Enabled         *bool           `json:"enabled"`
	CooldownSeconds *int            `json:"cooldown_seconds"`
	RateLimit       json.RawMessage `json:"rate_limit"`
	DefaultPolicy   string          `json:"default_policy"`
	MinPowerLevel   *int            `json:"min_power_level"`
}

func applyToolScope(spec *perms.ToolSpec, rec *core.Record) {
	var cfg toolScopeConfig
	if raw := rec.Get(pb.FieldConfig); raw != nil {
		data, err := json.Marshal(raw)
		if err != nil {
			return
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return
		}
	}
	if cfg.Enabled != nil {
		spec.Enabled = *cfg.Enabled
	}
	if cfg.CooldownSeconds != nil {
		spec.CooldownSeconds = *cfg.CooldownSeconds
	}
	if len(cfg.RateLimit) > 0 {
		spec.RateLimit = cfg.RateLimit
	}
	if cfg.DefaultPolicy != "" {
		spec.DefaultPolicy = cfg.DefaultPolicy
	}
	if cfg.MinPowerLevel != nil {
		spec.MinPowerLevel = *cfg.MinPowerLevel
	}
}

func toolScopeMatches(rec *core.Record, req perms.Request) bool {
	switch rec.GetString(pb.FieldScopeType) {
	case "", pb.ScopeGlobal:
		return true
	case pb.ScopeUser:
		return rec.GetString(pb.FieldScopeID) == req.Actor
	case pb.ScopeRoom:
		return rec.GetString(pb.FieldScopeID) == req.RoomID
	case pb.ScopeSpace:
		for _, space := range req.Spaces {
			if rec.GetString(pb.FieldScopeID) == space {
				return true
			}
		}
	}
	return false
}

func toolScopeSpecificity(scope string) int {
	switch scope {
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

func (r *Registry) scopeRecords() []*core.Record {
	r.scopesMu.Lock()
	defer r.scopesMu.Unlock()
	if !r.scopesAt.IsZero() && time.Since(r.scopesAt) < 20*time.Second {
		return append([]*core.Record(nil), r.scopes...)
	}
	records, err := r.bot.App().FindAllRecords(pb.CollectionToolScopes)
	if err != nil {
		return nil
	}
	r.scopes = records
	r.scopesAt = time.Now()
	return append([]*core.Record(nil), records...)
}

func (r *Registry) reply(ctx context.Context, evt *event.Event, text string) {
	_, _ = r.bot.Reply(ctx, evt, text, matrix.SendOptions{ThreadRoot: matrix.ThreadRootOf(evt)})
}

func (r *Registry) send(ctx context.Context, roomID id.RoomID, text, htmlBody string, notice bool, mentions []id.UserID, threadRoot id.EventID) {
	opts := matrix.SendOptions{Notice: notice, Mentions: mentions, ThreadRoot: threadRoot}
	if htmlBody != "" {
		opts.HTML = htmlBody
	}
	_, _ = r.bot.SendText(ctx, roomID, text, opts)
}

// AuditEntry is one audit_log row.
type AuditEntry struct {
	Actor    string
	Role     string
	Tool     string
	Action   string
	RoomID   string
	SpaceID  string
	EventID  string
	Args     []string
	Result   string
	Detail   string
	Duration time.Duration
}

// Audit persists an audit entry. Arguments are redacted by default because
// they frequently contain user content.
func (r *Registry) Audit(e AuditEntry) {
	collection, err := r.bot.App().FindCollectionByNameOrId(pb.CollectionAudit)
	if err != nil {
		return
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldActor, e.Actor)
	rec.Set(pb.FieldActorRole, e.Role)
	rec.Set(pb.FieldTool, e.Tool)
	rec.Set(pb.FieldAction, e.Action)
	rec.Set(pb.FieldRoomID, e.RoomID)
	rec.Set(pb.FieldSpaceID, e.SpaceID)
	rec.Set(pb.FieldEventID, e.EventID)
	rec.Set(pb.FieldResult, e.Result)
	rec.Set(pb.FieldDetail, e.Detail)
	rec.Set(pb.FieldDurationMS, e.Duration.Milliseconds())
	if !r.bot.Settings().AuditRedactArgs && len(e.Args) > 0 {
		rec.Set(pb.FieldArgs, e.Args)
	} else if len(e.Args) > 0 {
		rec.Set(pb.FieldArgs, map[string]any{"redacted": true, "count": len(e.Args)})
	}
	if err := r.bot.App().Save(rec); err != nil {
		r.log.Debug().Err(err).Msg("failed to write audit entry")
	}
}

func splitPrefix(body string, prefixes []string) (string, string, bool) {
	for _, prefix := range prefixes {
		if prefix == "" {
			continue
		}
		if strings.HasPrefix(body, prefix) {
			return prefix, strings.TrimSpace(strings.TrimPrefix(body, prefix)), true
		}
	}
	return "", "", false
}

func roomIDsToStrings(ids []id.RoomID) []string {
	out := make([]string, len(ids))
	for i, r := range ids {
		out[i] = string(r)
	}
	return out
}

func firstSpace(spaces []id.RoomID) string {
	if len(spaces) == 0 {
		return ""
	}
	return string(spaces[0])
}

// ErrUsage is returned by tools for malformed input; the registry shows it
// verbatim, so it should be user friendly.
type ErrUsage string

func (e ErrUsage) Error() string { return string(e) }

// UsageError builds a usage error.
func UsageError(format string, args ...any) error {
	return ErrUsage(fmt.Sprintf(format, args...))
}

// EnsureUsage is a small helper for tools that require at least n arguments.
func EnsureUsage(inv *Invocation, n int, usage string) error {
	if len(inv.Args) < n {
		return UsageError("usage: %s", usage)
	}
	return nil
}

// AllowedTools returns the tools the actor may invoke in this context. It is
// used by !help and the permission simulator.
func (r *Registry) AllowedTools(ctx context.Context, env *matrix.Context) []Tool {
	req := perms.Request{
		Actor:       string(env.Actor),
		RoomID:      string(env.RoomID),
		Spaces:      roomIDsToStrings(env.Spaces),
		RoomType:    env.Kind,
		IsDM:        env.IsDM,
		IsCall:      env.IsCall,
		IsThread:    env.IsThread,
		Encrypted:   env.Encrypted,
		ActorPL:     env.ActorPL,
		ActorJoined: env.ActorJoined,
		BotPL:       env.BotPL,
	}
	r.mu.RLock()
	tools := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}
	r.mu.RUnlock()

	out := make([]Tool, 0, len(tools))
	for _, tool := range tools {
		if plugin := tool.Meta().Plugin; plugin != "" && r.pluginGate != nil && !r.pluginGate(plugin) {
			continue
		}
		spec, err := r.ToolSpecFor(tool.Key(), req)
		if err != nil {
			continue
		}
		if r.resolver.Resolve(ctx, req, spec).Allowed {
			out = append(out, tool)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}
