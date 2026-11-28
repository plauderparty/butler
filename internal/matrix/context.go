// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// ContextFor builds the permission context for an event from the in-memory
// state cache. It never performs network calls, so it is cheap to call for
// every message.
func (b *Bot) ContextFor(actor id.UserID, evt *event.Event) *Context {
	if evt == nil {
		return &Context{Actor: actor}
	}
	b.roomsMu.RLock()
	info := b.rooms[evt.RoomID]
	if info == nil {
		info = &RoomInfo{RoomID: evt.RoomID, Membership: event.MembershipLeave}
	} else {
		copyInfo := *info
		info = &copyInfo
	}
	actorState, actorKnown := MemberState{}, false
	if members := b.members[evt.RoomID]; members != nil {
		actorState, actorKnown = members[actor]
	}
	spaces := append([]id.RoomID(nil), b.spaces[evt.RoomID]...)
	b.roomsMu.RUnlock()

	// For live timeline events Matrix guarantees the sender is a member of the
	// joined room, so a cache miss does not mean "not joined". Jobs use
	// ContextForRoom (no source) and get the strict default.
	actorJoined := false
	if actorKnown {
		actorJoined = actorState.Membership == event.MembershipJoin
	} else if evt.Mautrix.EventSource&event.SourceJoin != 0 {
		actorJoined = true
	}

	kind := info.Kind()
	isDM := info.IsDirect || kind == "dm"
	if kind == "room" && isDM {
		kind = "dm"
	}
	isCall := kind == "call"

	c := &Context{
		RoomID:         evt.RoomID,
		Room:           *info,
		Kind:           kind,
		IsDM:           isDM,
		IsCall:         isCall,
		Actor:          actor,
		ActorPL:        info.ActorPowerLevel(actor),
		BotPL:          info.ActorPowerLevel(b.UserID()),
		ActorJoined:    actorJoined,
		BotJoined:      info.Membership == event.MembershipJoin,
		Encrypted:      info.Encrypted,
		Spaces:         spaces,
		EventID:        evt.ID,
		EventType:      evt.Type,
		OriginServerTS: time.UnixMilli(evt.Timestamp),
	}
	if root, isThread := threadRoot(evt); isThread {
		c.IsThread = true
		c.ThreadRoot = root
	}
	return c
}

// threadRoot extracts the thread root from m.relates_to when the event is a
// threaded reply.
func threadRoot(evt *event.Event) (id.EventID, bool) {
	relates, ok := evt.Content.Raw["m.relates_to"].(map[string]any)
	if !ok {
		return "", false
	}
	relType, _ := relates["rel_type"].(string)
	if relType != "m.thread" {
		return "", false
	}
	root, _ := relates["event_id"].(string)
	if root == "" {
		return "", false
	}
	return id.EventID(root), true
}

// roomInfo returns a snapshot of a cached room.
func (b *Bot) roomInfo(roomID id.RoomID) (RoomInfo, bool) {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	info, ok := b.rooms[roomID]
	if !ok {
		return RoomInfo{}, false
	}
	return *info, true
}

// SpacesFor returns the joined spaces that contain the room. It is used by the
// permission resolver and by the !whoami output.
func (b *Bot) SpacesFor(roomID id.RoomID) []id.RoomID {
	b.roomsMu.RLock()
	defer b.roomsMu.RUnlock()
	return append([]id.RoomID(nil), b.spaces[roomID]...)
}

// ContextForRoom builds a context without an event, for scheduled jobs.
func (b *Bot) ContextForRoom(actor id.UserID, roomID id.RoomID) *Context {
	return b.ContextFor(actor, &event.Event{RoomID: roomID, Sender: actor})
}

// RoomInfo returns a snapshot of a cached room.
func (b *Bot) RoomInfo(roomID id.RoomID) (RoomInfo, bool) { return b.roomInfo(roomID) }

// ThreadRootOf returns the thread root of an event, or an empty ID when it is
// not part of a thread.
func ThreadRootOf(evt *event.Event) id.EventID {
	root, ok := threadRoot(evt)
	if !ok {
		return ""
	}
	return root
}
