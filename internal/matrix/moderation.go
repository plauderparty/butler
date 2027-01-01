// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// RoomPowerLevels reads the current power-level event from the homeserver. It
// deliberately bypasses the room projection: moderation decisions are made
// from live authority, never from a warm cache.
func (b *Bot) RoomPowerLevels(ctx context.Context, roomID id.RoomID) (*event.PowerLevelsEventContent, error) {
	cli := b.Client()
	if cli == nil {
		return nil, errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var levels event.PowerLevelsEventContent
	if err := cli.StateEvent(callCtx, roomID, event.StatePowerLevels, "", &levels); err != nil {
		return nil, err
	}
	return &levels, nil
}

// MemberEventContent reads the current membership event content. It is used
// to identify bans Butler placed itself before withdrawing a derived ban.
func (b *Bot) MemberEventContent(ctx context.Context, roomID id.RoomID, userID id.UserID) (event.MemberEventContent, error) {
	cli := b.Client()
	if cli == nil {
		return event.MemberEventContent{}, errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var content event.MemberEventContent
	if err := cli.StateEvent(callCtx, roomID, event.StateMember, string(userID), &content); err != nil {
		return event.MemberEventContent{}, err
	}
	return content, nil
}

// BanUser bans one account even when it is not currently in the room. The
// local projection changes only after the homeserver accepted the state event.
func (b *Bot) BanUser(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if roomID == "" || userID == "" {
		return errors.New("room and user are required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := cli.BanUser(callCtx, roomID, &mautrix.ReqBanUser{UserID: userID, Reason: reason}); err != nil {
		return err
	}
	b.applyLocalMembership(ctx, roomID, userID, event.MembershipBan)
	return nil
}

// UnbanUser reverses a room ban and updates the projection after success.
func (b *Bot) UnbanUser(ctx context.Context, roomID id.RoomID, userID id.UserID, reason string) error {
	if roomID == "" || userID == "" {
		return errors.New("room and user are required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := cli.UnbanUser(callCtx, roomID, &mautrix.ReqUnbanUser{UserID: userID, Reason: reason}); err != nil {
		return err
	}
	b.applyLocalMembership(ctx, roomID, userID, event.MembershipLeave)
	return nil
}

// RedactEvent removes one event. Moderation cleanup calls this directly; it
// never needs to send a message and therefore does not use the message outbox.
func (b *Bot) RedactEvent(ctx context.Context, roomID id.RoomID, eventID id.EventID, reason string) error {
	if roomID == "" || eventID == "" {
		return errors.New("room and event are required")
	}
	cli := b.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := cli.RedactEvent(callCtx, roomID, eventID, mautrix.ReqRedact{Reason: reason})
	return err
}

// HistoryEvent is the small, observation-only view needed by bounded cleanup.
type HistoryEvent struct {
	ID        id.EventID
	RoomID    id.RoomID
	Sender    id.UserID
	Type      string
	Timestamp time.Time
	State     bool
	Redacted  bool
}

// RoomMessages reads one backward page of room history. An empty token starts
// at the newest event. The returned token is the pagination cursor.
func (b *Bot) RoomMessages(ctx context.Context, roomID id.RoomID, from string, limit int) ([]HistoryEvent, string, error) {
	if roomID == "" {
		return nil, "", errors.New("room is required")
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	cli := b.Client()
	if cli == nil {
		return nil, "", errors.New("matrix client is not connected")
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := cli.Messages(callCtx, roomID, from, "", mautrix.DirectionBackward, nil, limit)
	if err != nil {
		return nil, "", err
	}
	out := make([]HistoryEvent, 0, len(resp.Chunk))
	for _, evt := range resp.Chunk {
		if evt == nil {
			continue
		}
		if evt.RoomID == "" {
			evt.RoomID = roomID
		}
		out = append(out, HistoryEvent{
			ID:        evt.ID,
			RoomID:    evt.RoomID,
			Sender:    evt.Sender,
			Type:      evt.Type.Type,
			Timestamp: time.UnixMilli(evt.Timestamp),
			State:     evt.StateKey != nil,
			Redacted:  evt.Type == event.EventRedaction || evt.Unsigned.RedactedBecause != nil,
		})
	}
	return out, resp.End, nil
}
