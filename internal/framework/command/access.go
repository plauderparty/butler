// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"fmt"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/spaces"
)

// roleFor resolves the actor's Matrix role for one command target. Room-local
// commands intentionally ignore parent Space authority.
func (r *Router) roleFor(ctx context.Context, actor id.UserID, kind spaces.Kind, roomID id.RoomID, spec framework.CommandSpec) access.Role {
	if kind == spaces.KindRoom && spec.UsesLocalRoomAuthority() {
		if role, err := r.spaces.LiveRoleLocal(ctx, roomID, actor); err == nil {
			return role
		}
		return access.Member
	}
	role, err := r.spaces.LiveRole(ctx, spaces.Target{Kind: kind, ID: roomID}, actor)
	if err != nil {
		return access.Member
	}
	return role
}

func (r *Router) targetAllowed(spec framework.CommandSpec, kind spaces.Kind) bool {
	if len(spec.Targets) == 0 {
		return true
	}
	for _, allowed := range spec.Targets {
		if allowed == kind {
			return true
		}
	}
	return false
}

// roleAllowed is the single command authorization check: target kind plus
// the Matrix role required by this command for the target scope.
func (r *Router) roleAllowed(ctx context.Context, actor id.UserID, kind spaces.Kind, roomID id.RoomID, manifest framework.Manifest, spec framework.CommandSpec) bool {
	if !r.targetAllowed(spec, kind) {
		return false
	}
	return r.roleFor(ctx, actor, kind, roomID, spec).AtLeast(spec.MinimumRole(manifest))
}

func (r *Router) actorInDM(actor id.UserID) bool {
	for _, owner := range r.bot.Config().Bot.OwnerMXIDs {
		if id.UserID(owner) == actor {
			return true
		}
	}
	return r.spaces.OwnsAnyKnownTarget(actor)
}

// channelPolicy evaluates an owner-configured channel policy. It only narrows
// permissions: Matrix role checks remain mandatory.
func (r *Router) channelPolicy(manifest framework.Manifest, roomID id.RoomID, command *framework.CommandSpec, chat bool) (bool, string) {
	st := r.registry.Store()
	if st == nil {
		return manifest.ChannelAccess != framework.ChannelAllowlist, "channel policies unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	policy, exists, err := st.GetPolicy(ctx, manifest.Key, roomID)
	if err != nil {
		return false, "policy lookup failed"
	}
	if !exists {
		if manifest.ChannelAccess == framework.ChannelAllowlist {
			return false, "feature is not enabled in this channel"
		}
		return true, ""
	}
	if !policy.Allowed {
		return false, "feature is disabled in this channel"
	}
	if command != nil && len(policy.Commands) > 0 {
		allowed := false
		for _, name := range policy.Commands {
			if name == command.ID() {
				allowed = true
				break
			}
		}
		if !allowed {
			return false, "command is not enabled in this channel"
		}
	}
	if chat && policy.Chat == framework.PolicyChatDeny {
		return false, "chat is disabled for this feature in this channel"
	}
	return true, ""
}

// authorizationError is the single boundary for hidden/chat policy, target
// kind, location scope, channel policy and Matrix role. Typed commands, AI
// tool calls and confirmations all use it, with chat=false only for the
// operator command surface.
func (r *Router) authorizationError(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, surface commandSurface) (access.Role, string) {
	if spec.DirectOnly && !o.IsDM {
		return access.Member, "This command is only available in a direct chat with Butler."
	}
	if spec.ContextOnly {
		if o.IsDM || target.ID != o.RoomID {
			return access.Member, "This command only works in its source room."
		}
		if spec.ContextAvailable != nil && !spec.ContextAvailable(ctx, framework.TargetQuery{
			Actor: o.Actor, SourceRoom: o.RoomID, InDM: o.IsDM, Arguments: args,
		}) {
			return access.Member, "This command is not available here."
		}
	}
	if surface.chat() {
		if spec.HiddenFromChat || !r.chatFeatureAllowed(ctx, manifest, o.RoomID, o.IsDM) {
			return access.Member, "That command is not available to chat."
		}
	}
	if !o.IsDM && manifest.RequiresEnable && !r.featureEnabledForRoom(ctx, manifest, o.RoomID) {
		return access.Member, "This feature is not enabled here. A Space owner can enable it in a direct chat with Butler."
	}
	if !r.targetAllowed(spec, target.Kind) {
		need := "a Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "a room"
		}
		return access.Member, fmt.Sprintf("This command requires %s target.", need)
	}
	if r.bot.IsProtectedRoom(target.ID) {
		return access.Member, "Target error: that room is reserved for server administration and cannot be used."
	}
	if spec.ResolveTargets != nil {
		choices, err := r.commandTargets(ctx, o, manifest, spec, args)
		if err != nil || !containsTarget(choices, target.Kind, target.ID) {
			return access.Member, fmt.Sprintf("Target error: %s is not an eligible target for this command.", r.targetLabel(target.Kind, target.ID))
		}
		if !o.IsDM {
			if ok, reason := r.channelPolicy(manifest, o.RoomID, &spec, false); !ok {
				return access.Member, "Permission denied: " + reason + "."
			}
		}
	} else if o.IsDM {
		if !r.targetAvailableInDM(target.Kind, target.ID) {
			return access.Member, fmt.Sprintf("Target error: %s is not an available target.", r.targetLabel(target.Kind, target.ID))
		}
	} else {
		if !r.targetInSourceScope(o, target) {
			return access.Member, fmt.Sprintf("Target error: %s is outside this conversation's scope. Use a direct chat to manage another Space.", r.targetLabel(target.Kind, target.ID))
		}
		if ok, reason := r.channelPolicy(manifest, o.RoomID, &spec, false); !ok {
			return access.Member, "Permission denied: " + reason + "."
		}
	}
	required := spec.MinimumRole(manifest)
	role := r.roleFor(ctx, o.Actor, target.Kind, target.ID, spec)
	if !role.AtLeast(required) {
		return role, fmt.Sprintf("Permission denied: %s requires the %s role for this target; you are %s.", manifest.Name, required.String(), role.String())
	}
	return role, ""
}
