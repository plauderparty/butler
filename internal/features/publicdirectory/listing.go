// SPDX-License-Identifier: GPL-3.0-or-later

package publicdirectory

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// listingSettings indexes explicit feature settings once so automatic public
// visibility and owner overrides can be evaluated consistently.
type listingSettings struct {
	spaces map[id.RoomID]framework.Setting
	rooms  map[id.RoomID]framework.Setting
}

func loadListingSettings(host *framework.Host) (*listingSettings, error) {
	all, err := host.Settings()
	if err != nil {
		return nil, err
	}
	settings := &listingSettings{
		spaces: make(map[id.RoomID]framework.Setting),
		rooms:  make(map[id.RoomID]framework.Setting),
	}
	for _, st := range all {
		switch st.TargetType {
		case framework.KindSpace:
			settings.spaces[st.TargetID] = st
		case framework.KindRoom:
			settings.rooms[st.TargetID] = st
		}
	}
	return settings, nil
}

func (s *listingSettings) get(kind framework.Kind, roomID id.RoomID) (framework.Setting, bool) {
	if kind == framework.KindSpace {
		st, ok := s.spaces[roomID]
		return st, ok
	}
	st, ok := s.rooms[roomID]
	return st, ok
}

// listed applies the owner-opt-in rule. Top-level Spaces and standalone rooms
// must be listed explicitly; inside a listed community, absent room settings
// still follow public visibility unless an explicit unlist overrides it.
// Room opt-ins are scoped optionally to one top-level community via
// config.space_id; an empty scope marks a standalone listed room.
func (s *listingSettings) listed(kind framework.Kind, roomID, rootID id.RoomID, public, topLevel bool) (bool, error) {
	st, explicit := s.get(kind, roomID)
	if !explicit {
		if topLevel {
			return false, nil
		}
		return public, nil
	}
	if !st.Enabled {
		return false, nil
	}
	if kind == framework.KindSpace {
		return true, nil
	}
	var cfg struct {
		SpaceID string `json:"space_id"`
	}
	if err := st.DecodeConfig(&cfg); err != nil {
		// A corrupt explicit override must fail closed for that entry instead
		// of aborting or widening the whole directory.
		return false, nil
	}
	if cfg.SpaceID == "" || cfg.SpaceID == string(rootID) {
		return true, nil
	}
	return public, nil
}

// joinRuleCache resolves effective join rules from cached room metadata plus
// unjoined hierarchy chunks discovered while building one snapshot.
type joinRuleCache struct {
	rooms  *framework.RoomsAPI
	states map[id.RoomID]framework.JoinRuleState
}

func newJoinRuleCache(rooms *framework.RoomsAPI) *joinRuleCache {
	return &joinRuleCache{rooms: rooms, states: make(map[id.RoomID]framework.JoinRuleState)}
}

func (c *joinRuleCache) remember(roomID id.RoomID, state framework.JoinRuleState) {
	state.Join = state.Join.Clone()
	c.states[roomID] = state
}

func (c *joinRuleCache) resolve(roomID id.RoomID) (framework.JoinRuleState, bool) {
	if info, ok := c.rooms.Info(roomID); ok && info.Membership == event.MembershipJoin {
		if !c.rooms.Fresh(roomID) {
			return framework.JoinRuleState{}, false
		}
		return framework.JoinRuleStateFromRoomInfo(info), true
	}
	state, ok := c.states[roomID]
	return state, ok
}

func (c *joinRuleCache) isPublic(roomID id.RoomID, state framework.JoinRuleState) bool {
	c.remember(roomID, state)
	return framework.PubliclyJoinable(roomID, c.resolve)
}

func (c *joinRuleCache) isPublicRoom(roomID id.RoomID) bool {
	info, ok := c.rooms.Info(roomID)
	if !ok || !c.rooms.Fresh(roomID) {
		return false
	}
	return c.isPublic(roomID, framework.JoinRuleStateFromRoomInfo(info))
}
