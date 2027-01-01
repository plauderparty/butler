// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
)

// deliveryGuard rechecks current Matrix state and the owner-configured channel
// policy immediately before a scheduled notification is sent. Cached room
// state may nominate work, but it never authorizes delivery.
type deliveryGuard struct {
	bot      *matrix.Bot
	spaces   *spaces.Service
	store    *store.Store
	registry *Registry
}

func newDeliveryGuard(bot *matrix.Bot, sp *spaces.Service, st *store.Store, registry *Registry) *deliveryGuard {
	return &deliveryGuard{bot: bot, spaces: sp, store: st, registry: registry}
}

func (g *deliveryGuard) CheckDelivery(
	ctx context.Context,
	roomID id.RoomID,
	recipient id.UserID,
	feature string,
) (bool, string, error) {
	manifest, ok := g.registry.Manifest(feature)
	if !ok {
		return true, "feature no longer exists", nil
	}
	if manifest.RequiresEnable {
		enabled, err := FeatureEnabledForRoom(ctx, g.bot, g.spaces, g.store, manifest.Key, roomID)
		if err != nil {
			return false, "", err
		}
		if !enabled {
			return true, "feature is not enabled here", nil
		}
	}
	allowed, reason, err := g.policyAllows(ctx, manifest, roomID)
	if err != nil {
		return false, "", err
	}
	if !allowed {
		return true, reason, nil
	}
	if g.bot.IsProtectedRoom(roomID) || g.bot.IsProtectedUser(recipient) {
		return true, "room or recipient is protected", nil
	}
	// Check Butler's own membership first: when Butler has left or been
	// removed, room-state queries are forbidden and cannot distinguish the
	// recipient's membership.
	membership, known, err := g.bot.CurrentMembership(ctx, roomID, g.bot.UserID())
	if err != nil {
		return false, "", err
	}
	if !known || membership != event.MembershipJoin {
		return true, "Butler is no longer in the room", nil
	}
	protected, err := g.bot.HasProtectedMember(ctx, roomID)
	if err != nil {
		return false, "", err
	}
	if protected {
		return true, "room contains a protected account", nil
	}
	membership, known, err = g.bot.CurrentMembership(ctx, roomID, recipient)
	if err != nil {
		return false, "", err
	}
	if !known || membership != event.MembershipJoin {
		return true, "recipient is no longer in the room", nil
	}
	return false, "", nil
}

func (g *deliveryGuard) policyAllows(ctx context.Context, manifest Manifest, roomID id.RoomID) (bool, string, error) {
	if g.store == nil {
		return false, "", errors.New("channel policies unavailable")
	}
	policy, exists, err := g.store.GetPolicy(ctx, manifest.Key, roomID)
	if err != nil {
		return false, "", err
	}
	if !exists {
		if manifest.ChannelAccess == ChannelAllowlist {
			return false, "feature is not enabled in this channel", nil
		}
		return true, "", nil
	}
	if !policy.Allowed {
		return false, "feature is disabled in this channel", nil
	}
	return true, "", nil
}
