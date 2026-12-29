// SPDX-License-Identifier: GPL-3.0-or-later

package publicdirectory

import (
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/feature"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/spaces"
)

// listingDecision is the single directory-visibility policy shared by snapshot
// building and owner commands.
type listingDecision struct {
	Listed bool
	Manual bool
}

// listingSettings indexes explicit feature settings once so automatic public
// visibility and owner overrides can be evaluated consistently.
type listingSettings struct {
	spaces map[id.RoomID]feature.Setting
	rooms  map[id.RoomID]feature.Setting
}

func loadListingSettings(host *feature.Host) (*listingSettings, error) {
	all, err := host.Settings()
	if err != nil {
		return nil, err
	}
	settings := &listingSettings{
		spaces: make(map[id.RoomID]feature.Setting),
		rooms:  make(map[id.RoomID]feature.Setting),
	}
	for _, st := range all {
		switch st.TargetType {
		case spaces.KindSpace:
			settings.spaces[st.TargetID] = st
		case spaces.KindRoom:
			settings.rooms[st.TargetID] = st
		}
	}
	return settings, nil
}

func (s *listingSettings) get(kind spaces.Kind, roomID id.RoomID) (feature.Setting, bool) {
	if s == nil {
		return feature.Setting{}, false
	}
	if kind == spaces.KindSpace {
		st, ok := s.spaces[roomID]
		return st, ok
	}
	st, ok := s.rooms[roomID]
	return st, ok
}

// decide applies the tri-state rule: public entries list automatically,
// explicit list opts in non-public entries, and explicit unlist hides anything.
// Room opt-ins are scoped to one top-level community via config.space_id.
func (s *listingSettings) decide(kind spaces.Kind, roomID, rootID id.RoomID, public bool) (listingDecision, error) {
	st, explicit := s.get(kind, roomID)
	if !explicit {
		return listingDecision{Listed: public}, nil
	}
	if !st.Enabled {
		return listingDecision{}, nil
	}
	if kind == spaces.KindSpace {
		return listingDecision{Listed: true, Manual: !public}, nil
	}
	var cfg struct {
		SpaceID string `json:"space_id"`
	}
	if err := st.DecodeConfig(&cfg); err != nil {
		return listingDecision{}, err
	}
	if cfg.SpaceID == "" || cfg.SpaceID == string(rootID) {
		return listingDecision{Listed: true, Manual: !public}, nil
	}
	return listingDecision{Listed: public}, nil
}

// joinRuleCache resolves effective join rules from cached room metadata plus
// unjoined hierarchy chunks discovered while building one snapshot.
type joinRuleCache struct {
	bot    *matrix.Bot
	states map[id.RoomID]spaces.JoinRuleState
}

func newJoinRuleCache(bot *matrix.Bot) *joinRuleCache {
	return &joinRuleCache{bot: bot, states: make(map[id.RoomID]spaces.JoinRuleState)}
}

func (c *joinRuleCache) remember(roomID id.RoomID, state spaces.JoinRuleState) {
	state.Join = state.Join.Clone()
	c.states[roomID] = state
}

func (c *joinRuleCache) resolve(roomID id.RoomID) (spaces.JoinRuleState, bool) {
	if info, ok := c.bot.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
		if !c.bot.RoomMetadataFresh(roomID) {
			return spaces.JoinRuleState{}, false
		}
		return spaces.JoinRuleStateFromRoomInfo(info), true
	}
	state, ok := c.states[roomID]
	return state, ok
}

func (c *joinRuleCache) isPublic(roomID id.RoomID, state spaces.JoinRuleState) bool {
	c.remember(roomID, state)
	return spaces.PubliclyJoinable(roomID, c.resolve)
}

func (c *joinRuleCache) isPublicRoom(roomID id.RoomID) bool {
	info, ok := c.bot.RoomInfo(roomID)
	if !ok || !c.bot.RoomMetadataFresh(roomID) {
		return false
	}
	return c.isPublic(roomID, spaces.JoinRuleStateFromRoomInfo(info))
}
