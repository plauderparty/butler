// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"fmt"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/spaces"
)

// roleFor resolves the actor's Matrix role for one command target. Room-local
// commands intentionally ignore parent Space authority.
func (r *Router) roleFor(actor id.UserID, kind spaces.Kind, roomID id.RoomID, spec framework.CommandSpec) access.Role {
	if kind == spaces.KindRoom && spec.UsesLocalRoomAuthority() {
		return r.spaces.LocalRole(roomID, actor)
	}
	return r.spaces.Role(spaces.Target{Kind: kind, ID: roomID}, actor)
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
func (r *Router) roleAllowed(actor id.UserID, kind spaces.Kind, roomID id.RoomID, manifest framework.Manifest, spec framework.CommandSpec) bool {
	if !r.targetAllowed(spec, kind) {
		return false
	}
	return r.roleFor(actor, kind, roomID, spec).AtLeast(spec.MinimumRole(manifest))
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
func (r *Router) channelPolicy(manifest framework.Manifest, roomID id.RoomID, command string, chat bool) (bool, string) {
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
	if command != "" && len(policy.Commands) > 0 {
		allowed := false
		for _, name := range policy.Commands {
			if name == command {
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
func (r *Router) authorizationError(o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, surface commandSurface) (access.Role, string) {
	if surface.chat() {
		if spec.HiddenFromChat || !r.chatFeatureAllowed(manifest, o.RoomID, o.IsDM) {
			return access.Member, "That command is not available to chat."
		}
	}
	if !r.targetAllowed(spec, target.Kind) {
		need := "a Space"
		if len(spec.Targets) == 1 && spec.Targets[0] == spaces.KindRoom {
			need = "a room"
		}
		return access.Member, fmt.Sprintf("This command requires %s target.", need)
	}
	if o.IsDM {
		if !r.targetAvailableInDM(target.Kind, target.ID) {
			return access.Member, fmt.Sprintf("Target error: %s is not an available target.", target.ID)
		}
	} else {
		if !r.targetInSourceScope(o, target) {
			return access.Member, fmt.Sprintf("Target error: %s is outside this conversation's scope. Use a direct chat to manage another Space.", target.ID)
		}
		if ok, reason := r.channelPolicy(manifest, o.RoomID, spec.Name, false); !ok {
			return access.Member, "Permission denied: " + reason + "."
		}
	}
	required := spec.MinimumRole(manifest)
	role := r.roleFor(o.Actor, target.Kind, target.ID, spec)
	if !role.AtLeast(required) {
		return role, fmt.Sprintf("Permission denied: %s requires the %s role for this target; you are %s.", manifest.Name, required.String(), role.String())
	}
	return role, ""
}

func (r *Router) chatTargetByID(o origin, kind spaces.Kind, roomID id.RoomID) (framework.Target, string) {
	info, ok := r.bot.RoomInfo(roomID)
	if !ok {
		return framework.Target{}, fmt.Sprintf("Target error: %s is not known to Butler", roomID)
	}
	if info.Membership != event.MembershipJoin {
		return framework.Target{}, fmt.Sprintf("Target error: butler is not joined to %s", roomID)
	}
	if spaces.KindFor(info) != kind {
		return framework.Target{}, fmt.Sprintf("Target error: %s does not match the requested target type", roomID)
	}
	if o.IsDM {
		if !r.targetAvailableInDM(kind, roomID) {
			return framework.Target{}, fmt.Sprintf("Target error: %s is not an available target", roomID)
		}
	} else if !r.targetInSourceScope(o, framework.Target{Kind: kind, ID: roomID}) {
		return framework.Target{}, fmt.Sprintf("Target error: %s is outside this conversation's scope", roomID)
	}
	return framework.Target{Kind: kind, ID: roomID}, ""
}
