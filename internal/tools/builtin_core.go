// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

type baseTool struct {
	meta Meta
}

func (b *baseTool) Key() string         { return b.meta.Key }
func (b *baseTool) Meta() Meta          { return b.meta }
func (b *baseTool) Commands() []Command { return b.meta.Commands }

func newMeta(key, name, description, category string, cmds ...Command) Meta {
	return Meta{
		Key:             key,
		Name:            name,
		Description:     description,
		Category:        category,
		Builtin:         true,
		DMAllowed:       true,
		RoomAllowed:     true,
		SpaceAllowed:    false,
		ThreadAllowed:   true,
		CallAllowed:     false,
		DefaultPolicy:   pb.PolicyDeny,
		CooldownSeconds: 0,
		Commands:        cmds,
		Version:         "1",
	}
}

// Builtins returns every built-in tool.
func Builtins() []Tool {
	return []Tool{
		newHelpTool(),
		newPingTool(),
		newStatusTool(),
		newWhoamiTool(),
		newEchoTool(),
		newReloadTool(),
		newConfigTool(),
		newProfileTool(),
		newModTool(),
		newWarnTool(),
		newInviteTool(),
		newJoinTool(),
		newLeaveTool(),
		newSpaceTool(),
		newNoteTool(),
		newRemindTool(),
		newScheduleTool(),
		newAuditTool(),
		newDirectoryTool(),
	}
}

// ---------------------------------------------------------------------------
// help
// ---------------------------------------------------------------------------

type helpTool struct{ baseTool }

func newHelpTool() *helpTool {
	meta := newMeta("help", "Help", "List the tools you may use in this room.", "core",
		Command{Name: "help", Usage: "!help [tool]", Description: "Show available tools or details for one tool"})
	meta.DefaultPolicy = pb.PolicyAllow
	meta.CooldownSeconds = 2
	return &helpTool{baseTool{meta: meta}}
}

func (t *helpTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) > 0 {
		key := strings.ToLower(inv.Args[0])
		tool, ok := inv.Registry.Tool(key)
		if !ok {
			return nil, UsageError("unknown tool %q", key)
		}
		meta := tool.Meta()
		var b strings.Builder
		fmt.Fprintf(&b, "%s (%s)\n%s\n", meta.Name, meta.Key, meta.Description)
		for _, cmd := range meta.Commands {
			fmt.Fprintf(&b, "\n  %s\n    %s", cmd.Usage, cmd.Description)
		}
		return &Result{Text: b.String()}, nil
	}

	allowed := inv.Registry.AllowedTools(ctx, inv.Env)
	byCategory := make(map[string][]Tool)
	for _, tool := range allowed {
		category := tool.Meta().Category
		if category == "" {
			category = "misc"
		}
		byCategory[category] = append(byCategory[category], tool)
	}
	categories := make([]string, 0, len(byCategory))
	for c := range byCategory {
		categories = append(categories, c)
	}
	sort.Strings(categories)

	var b strings.Builder
	b.WriteString("Available commands in this context:\n")
	for _, category := range categories {
		fmt.Fprintf(&b, "\n%s\n", strings.ToUpper(category))
		for _, tool := range byCategory[category] {
			meta := tool.Meta()
			names := make([]string, 0, len(meta.Commands))
			for _, cmd := range meta.Commands {
				names = append(names, "!"+cmd.Name)
			}
			fmt.Fprintf(&b, "  %-22s %s\n", strings.Join(names, ", "), meta.Description)
		}
	}
	b.WriteString("\nUse !help <tool> for details.")
	return &Result{Text: b.String()}, nil
}

// ---------------------------------------------------------------------------
// ping
// ---------------------------------------------------------------------------

type pingTool struct{ baseTool }

func newPingTool() *pingTool {
	meta := newMeta("ping", "Ping", "Check that the bot is alive.", "core",
		Command{Name: "ping", Usage: "!ping", Description: "Reply with pong"})
	meta.DefaultPolicy = pb.PolicyAllow
	meta.CooldownSeconds = 2
	return &pingTool{baseTool{meta: meta}}
}

func (t *pingTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	age := time.Since(inv.Bot.StartedAt()).Round(time.Second)
	return &Result{Text: fmt.Sprintf("pong (uptime %s, sync %s)", age, syncAge(inv.Bot))}, nil
}

// ---------------------------------------------------------------------------
// status
// ---------------------------------------------------------------------------

type statusTool struct{ baseTool }

func newStatusTool() *statusTool {
	meta := newMeta("status", "Status", "Show bot health, E2EE device and queue state.", "core",
		Command{Name: "status", Usage: "!status", Description: "Show operational status"})
	meta.DefaultPolicy = pb.PolicyAllow
	return &statusTool{baseTool{meta: meta}}
}

func (t *statusTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	b := inv.Bot
	fingerprint := "disabled"
	if b.Crypto() != nil {
		fingerprint = b.Crypto().Machine().Fingerprint()
	}
	authErr := b.AuthError()
	if authErr == "" {
		authErr = "none"
	}
	text := fmt.Sprintf(
		"Butler %s\nUser: %s\nDevice: %s\nUptime: %s\nLast sync: %s\nCrypto ready: %t\nDevice fingerprint: %s\nRooms mirrored: %d\nOutbox pending: %d\nAuth error: %s",
		b.Version(),
		b.UserID(),
		b.DeviceID(),
		time.Since(b.StartedAt()).Round(time.Second),
		syncAge(b),
		b.CryptoReady(),
		fingerprint,
		b.RoomCount(),
		b.OutboxPending(),
		authErr,
	)
	return &Result{Text: text}, nil
}

// ---------------------------------------------------------------------------
// whoami
// ---------------------------------------------------------------------------

type whoamiTool struct{ baseTool }

func newWhoamiTool() *whoamiTool {
	meta := newMeta("whoami", "Who am I", "Explain your role and the current room context.", "core",
		Command{Name: "whoami", Usage: "!whoami", Description: "Show actor, roles, room type and spaces"})
	meta.DefaultPolicy = pb.PolicyAllow
	return &whoamiTool{baseTool{meta: meta}}
}

func (t *whoamiTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	env := inv.Env
	spaces := make([]string, 0, len(env.Spaces))
	for _, s := range env.Spaces {
		spaces = append(spaces, string(s))
	}
	if len(spaces) == 0 {
		spaces = []string{"none"}
	}
	text := fmt.Sprintf(
		"Actor: %s\nRoles: %s\nPower level: %d\nRoom: %s\nRoom type: %s\nDirect message: %t\nCall room: %t\nThread: %t\nEncrypted: %t\nBot power level: %d\nSpaces: %s\nMatched groups: %s",
		inv.Actor,
		strings.Join(inv.Decision.Roles, ", "),
		env.ActorPL,
		env.RoomID,
		env.Kind,
		env.IsDM,
		env.IsCall,
		env.IsThread,
		env.Encrypted,
		env.BotPL,
		strings.Join(spaces, ", "),
		strings.Join(inv.Decision.Groups, ", "),
	)
	return &Result{Text: text}, nil
}

// ---------------------------------------------------------------------------
// echo
// ---------------------------------------------------------------------------

type echoTool struct{ baseTool }

func newEchoTool() *echoTool {
	meta := newMeta("echo", "Echo", "Repeat text. Reference tool for developers.", "core",
		Command{Name: "echo", Usage: "!echo <text>", Description: "Repeat the given text"})
	meta.DefaultPolicy = pb.PolicyAllow
	return &echoTool{baseTool{meta: meta}}
}

func (t *echoTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 {
		return nil, UsageError("usage: !echo <text>")
	}
	return &Result{Text: inv.ArgsText()}, nil
}

// ---------------------------------------------------------------------------
// reload
// ---------------------------------------------------------------------------

type reloadTool struct{ baseTool }

func newReloadTool() *reloadTool {
	return &reloadTool{baseTool{meta: newMeta("reload", "Reload", "Reload settings and tool metadata from PocketBase.", "admin",
		Command{Name: "reload", Usage: "!reload", Description: "Reload configuration"})}}
}

func (t *reloadTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if err := inv.Bot.ReloadSettings(); err != nil {
		return nil, err
	}
	if err := inv.Registry.SyncBuiltins(); err != nil {
		return nil, err
	}
	return &Result{Text: "Configuration reloaded."}, nil
}

// ---------------------------------------------------------------------------
// config
// ---------------------------------------------------------------------------

type configTool struct{ baseTool }

func newConfigTool() *configTool {
	return &configTool{baseTool{meta: newMeta("config", "Configuration", "Show or change runtime policy settings.", "admin",
		Command{Name: "config", Usage: "!config show | !config set <key> <value>", Description: "Inspect or update settings"})}}
}

func (t *configTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	if len(inv.Args) == 0 || inv.Args[0] == "show" {
		s := inv.Bot.Settings()
		data, _ := json.MarshalIndent(s, "", "  ")
		return &Result{Text: "Current settings:\n" + string(data)}, nil
	}
	if inv.Args[0] != "set" {
		return nil, UsageError("usage: !config show | !config set <key> <value>")
	}
	if len(inv.Args) < 3 {
		return nil, UsageError("usage: !config set <key> <value>")
	}
	key := inv.Args[1]
	value := strings.Join(inv.Args[2:], " ")

	s := inv.Bot.Settings()
	if err := applySetting(&s, key, value); err != nil {
		return nil, err
	}
	if err := s.Validate(); err != nil {
		return nil, UsageError("invalid setting: %v", err)
	}
	if err := pb.SaveSettings(inv.Bot.App(), inv.Bot.Config(), s); err != nil {
		return nil, err
	}
	if err := inv.Bot.ReloadSettings(); err != nil {
		return nil, err
	}
	return &Result{Text: fmt.Sprintf("Set %s = %s", key, value)}, nil
}

func applySetting(s *pb.Settings, key, value string) error {
	boolValue := func() (bool, error) { return strconv.ParseBool(value) }
	intValue := func() (int, error) { return strconv.Atoi(value) }
	switch key {
	case "dm_policy":
		s.DMPolicy = value
	case "invite_space_mode":
		s.InviteSpaceMode = value
	case "invite_room_mode":
		s.InviteRoomMode = value
	case "invite_dm_mode":
		s.InviteDMMode = value
	case "invite_call_mode":
		s.InviteCallMode = value
	case "space_auto_join_children":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.SpaceAutoJoin = v
	case "space_leave_children":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.SpaceLeaveChildren = v
	case "space_max_depth":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.SpaceMaxDepth = v
	case "join_rate_per_second":
		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return err
		}
		s.JoinRate = v
	case "retention_inbox_days":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.RetentionInboxDays = v
	case "retention_audit_days":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.RetentionAuditDays = v
	case "admin_power_level":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.AdminPowerLevel = v
	case "moderator_power_level":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.ModeratorPowerLevel = v
	case "audit_redact_args":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.AuditRedactArgs = v
	case "admin_room_id":
		s.AdminRoomID = value
	case "command_prefixes":
		s.CommandPrefixes = strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' })
	case "require_admin_invites":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.RequireAdminInvites = v
	case "allow_remote_invites":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.AllowRemoteInvites = v
	case "max_pending_invites":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.MaxPendingInvites = v
	case "command_user_per_minute":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.CommandUserPerMinute = v
	case "command_room_per_minute":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.CommandRoomPerMinute = v
	case "directory_enabled":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.DirectoryEnabled = v
	case "directory_include_remote":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.DirectoryIncludeRemote = v
	case "directory_require_joined":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.DirectoryRequireJoined = v
	case "directory_show_member_names":
		v, err := boolValue()
		if err != nil {
			return err
		}
		s.DirectoryShowMemberNames = v
	case "directory_refresh_seconds":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.DirectoryRefreshSeconds = v
	case "directory_stale_seconds":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.DirectoryStaleSeconds = v
	case "directory_max_entries":
		v, err := intValue()
		if err != nil {
			return err
		}
		s.DirectoryMaxEntries = v
	default:
		return UsageError("unknown setting %q", key)
	}
	return nil
}

// ---------------------------------------------------------------------------
// profile
// ---------------------------------------------------------------------------

type profileTool struct{ baseTool }

func newProfileTool() *profileTool {
	return &profileTool{baseTool{meta: newMeta("profile", "Profile", "Show or re-apply the bot profile and presence.", "admin",
		Command{Name: "profile", Usage: "!profile show | !profile apply", Description: "Inspect or push profile settings"})}}
}

func (t *profileTool) Execute(ctx context.Context, inv *Invocation) (*Result, error) {
	cfg := inv.Bot.Config()
	if len(inv.Args) == 0 || inv.Args[0] == "show" {
		text := fmt.Sprintf(
			"Display name: %s\nAvatar (env file): %s\nAvatar (mxc): %s\nDevice name: %s\nPresence: %s\nStatus: %s\nProfile sync: %s",
			cfg.Matrix.DisplayName, cfg.Matrix.AvatarFile, cfg.Matrix.AvatarMXC,
			cfg.Matrix.DeviceName, cfg.Matrix.Presence, cfg.Matrix.StatusMsg, cfg.Matrix.ProfileSyncMode,
		)
		return &Result{Text: text}, nil
	}
	if inv.Args[0] != "apply" {
		return nil, UsageError("usage: !profile show | !profile apply")
	}
	if err := inv.Bot.ApplyProfile(ctx); err != nil {
		return nil, err
	}
	return &Result{Text: "Profile applied."}, nil
}

func syncAge(b *matrix.Bot) string {
	last := b.LastSync()
	if last.IsZero() {
		return "never"
	}
	return time.Since(last).Round(time.Second).String() + " ago"
}
