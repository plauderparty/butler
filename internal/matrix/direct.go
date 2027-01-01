// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

// classifyDirectRoom restores the common two-person direct-chat shape when
// m.direct account data is absent and the invite's is_direct flag was lost
// after the room joined. It only marks invite-only rooms with no Space
// relation and exactly Butler plus one other joined member; once detected the
// marker remains part of the disposable room projection.
func (b *Bot) classifyDirectRoom(roomID id.RoomID) {
	if roomID == "" || b.IsProtectedRoom(roomID) {
		return
	}
	b.roomsMu.RLock()
	info := b.rooms[roomID]
	if info == nil || !b.membersComplete[roomID] {
		b.roomsMu.RUnlock()
		return
	}
	if info.IsDirect || info.Type == pb.RoomTypeDM || info.IsSpace() || info.Kind() == pb.RoomTypeCall ||
		len(info.SpaceParents) > 0 || info.JoinRules.Rule != event.JoinRuleInvite ||
		info.Topic != "" || len(info.Aliases) > 0 {
		b.roomsMu.RUnlock()
		return
	}
	var peer id.UserID
	var peerName string
	joined := 0
	for userID, state := range b.members[roomID] {
		if state.Membership != event.MembershipJoin {
			continue
		}
		joined++
		if userID != b.UserID() {
			peer = userID
			peerName = state.DisplayName
		}
	}
	b.roomsMu.RUnlock()
	if joined != 2 || peer == "" || b.IsProtectedUser(peer) {
		return
	}
	nameOK := info.Name == "" ||
		(peerName != "" && strings.EqualFold(info.Name, peerName)) ||
		(b.cfg != nil && b.cfg.Matrix.DisplayName != "" && strings.EqualFold(info.Name, b.cfg.Matrix.DisplayName))
	if !nameOK {
		return
	}
	b.mutateRoom(roomID, func(info *RoomInfo) {
		if info.IsDirect {
			return
		}
		info.IsDirect = true
		if info.Type == "" || info.Type == pb.RoomTypeRoom {
			info.Type = pb.RoomTypeDM
		}
	})
}

// rememberDirectInvite records explicit is_direct invites in Butler's own
// m.direct account data so the marker survives restarts and room metadata
// refreshes, matching how Matrix clients persist direct chats.
func (b *Bot) rememberDirectInvite(evt *event.Event) {
	if evt == nil || evt.Type != event.StateMember || evt.RoomID == "" || evt.StateKey == nil ||
		*evt.StateKey != string(b.UserID()) || evt.Sender == b.UserID() ||
		evt.Content.AsMember().Membership != event.MembershipInvite || !evt.Content.AsMember().IsDirect {
		return
	}
	b.rememberDirectChat(evt.RoomID, evt.Sender)
}

func (b *Bot) rememberDirectChat(roomID id.RoomID, peer id.UserID) {
	if roomID == "" || peer == "" || peer == b.UserID() || b.IsProtectedUser(peer) || b.IsProtectedRoom(roomID) {
		return
	}
	b.directMu.Lock()
	if _, exists := b.directRooms[roomID]; exists {
		b.directMu.Unlock()
		return
	}
	if b.directRooms == nil {
		b.directRooms = make(map[id.RoomID]id.UserID)
	}
	b.directRooms[roomID] = peer
	chats := make(map[string][]id.RoomID)
	for knownRoom, knownPeer := range b.directRooms {
		if knownPeer != "" {
			chats[string(knownPeer)] = append(chats[string(knownPeer)], knownRoom)
		}
	}
	b.directMu.Unlock()
	b.mutateRoom(roomID, func(info *RoomInfo) {
		info.IsDirect = true
		if info.Type == "" || info.Type == pb.RoomTypeRoom {
			info.Type = pb.RoomTypeDM
		}
	})
	cli := b.Client()
	if cli == nil {
		return
	}
	go func() {
		writeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := cli.SetAccountData(writeCtx, event.AccountDataDirectChats.Type, chats); err != nil {
			b.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to persist m.direct account data")
		}
	}()
}

func (b *Bot) handleAccountData(evt *event.Event) {
	if evt.Type != event.AccountDataDirectChats || evt.Content.Raw == nil {
		return
	}
	b.applyDirectChatsRaw(evt.Content.Raw)
}

// loadDirectChats reads Butler's own m.direct account data before room
// projections are rebuilt from homeserver state. Missing or malformed account
// data is non-fatal; sync may deliver it later and structural DM detection
// still runs after member caches are loaded.
func (b *Bot) loadDirectChats(ctx context.Context) {
	cli := b.Client()
	if cli == nil {
		return
	}
	var raw map[string]any
	loadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := cli.GetAccountData(loadCtx, event.AccountDataDirectChats.Type, &raw)
	if err != nil {
		if !errors.Is(err, mautrix.MNotFound) {
			b.log.Debug().Err(err).Msg("failed to load m.direct account data")
		}
		return
	}
	b.applyDirectChatsRaw(raw)
}

func (b *Bot) applyDirectChatsRaw(raw map[string]any) {
	next := make(map[id.RoomID]id.UserID)
	for key, value := range raw {
		rooms, ok := value.([]any)
		if !ok {
			// Malformed m.direct must not clear existing DM markers.
			return
		}
		for _, rawRoom := range rooms {
			room, ok := rawRoom.(string)
			if !ok {
				return
			}
			if room != "" {
				next[id.RoomID(room)] = id.UserID(key)
			}
		}
	}
	b.directMu.Lock()
	b.directRooms = next
	b.directMu.Unlock()
	// Matrix account data is current state, not a separate durable list. Apply
	// it directly to known room projections and let later room events update
	// rooms discovered after this account-data event.
	b.roomsMu.Lock()
	for roomID, info := range b.rooms {
		if _, direct := next[roomID]; direct {
			info.IsDirect = true
			if info.Type == "" || info.Type == pb.RoomTypeRoom {
				info.Type = pb.RoomTypeDM
			}
		} else if info.IsDirect && info.Type == pb.RoomTypeDM {
			info.IsDirect = false
			info.Type = pb.RoomTypeRoom
		}
	}
	b.roomsMu.Unlock()
}

// IsDirectRoom reports whether the bot's direct-chat markers include roomID.
func (b *Bot) IsDirectRoom(roomID id.RoomID) bool {
	b.directMu.RLock()
	defer b.directMu.RUnlock()
	_, ok := b.directRooms[roomID]
	return ok
}
