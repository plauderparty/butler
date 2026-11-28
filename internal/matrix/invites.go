// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

type inviteDetails struct {
	Kind     string
	JoinRule event.JoinRule
	Name     string
	Alias    string
	IsDirect bool
}

// handleInvite applies the configured invite policy. It is called for every
// m.room.member invite addressed to the bot, including invites seen during the
// initial sync.
func (b *Bot) handleInvite(ctx context.Context, evt *event.Event, snap RoomInfo) {
	details := inviteFromStripped(evt)
	if details.IsDirect || snap.IsDirect {
		if details.Kind == "" {
			details.Kind = pb.RoomTypeDM
		}
		details.IsDirect = true
		if details.Kind == pb.RoomTypeRoom {
			details.Kind = pb.RoomTypeDM
		}
	}
	if details.Kind == "" {
		details.Kind = snap.Kind()
	}
	if details.Name == "" {
		details.Name = snap.Name
	}

	rec := b.upsertInvite(evt, details)

	// Persist the discovered kind so later commands see the right context.
	updated := b.mutateRoom(evt.RoomID, func(info *RoomInfo) {
		if details.Kind != "" {
			info.Type = details.Kind
		}
		if details.IsDirect {
			info.IsDirect = true
		}
		if details.Name != "" {
			info.Name = details.Name
		}
		if details.Alias != "" {
			info.Alias = id.RoomAlias(details.Alias)
		}
		if details.JoinRule != "" {
			info.JoinRule = details.JoinRule
		}
		info.Membership = event.MembershipInvite
	})
	b.persistRoom(updated)

	settings := b.Settings()
	mode := settings.InviteMode(details.Kind)

	reason := ""
	switch {
	case details.Kind == pb.RoomTypeDM && settings.DMPolicy == "deny":
		mode = config.InviteDeny
		reason = "DM policy is deny"
	case b.inviteMatches(settings.AutoJoinDenylist, evt, details):
		mode = config.InviteDeny
		reason = "inviter or room matches the deny list"
	}

	switch mode {
	case config.InviteAutoAccept:
		b.acceptInvite(ctx, rec, evt.RoomID, "policy:auto_accept")
	case config.InviteAllowlist:
		if b.inviteMatches(settings.AutoJoinAllowlist, evt, details) {
			b.acceptInvite(ctx, rec, evt.RoomID, "policy:allowlist")
		} else {
			b.rejectInvite(ctx, rec, evt.RoomID, "inviter or room is not in the allow list")
		}
	case config.InviteDeny:
		if reason == "" {
			reason = "invite policy is deny"
		}
		b.rejectInvite(ctx, rec, evt.RoomID, reason)
	default: // manual
		b.setInviteStatus(rec, pb.InviteStatusPending, "policy:manual", "")
		if rec == nil || rec.GetInt(pb.FieldAttempts) <= 1 {
			b.notifyInvite(ctx, evt, details, rec)
		}
	}
}

func inviteFromStripped(evt *event.Event) inviteDetails {
	var d inviteDetails
	d.IsDirect = evt.Content.AsMember().IsDirect
	for _, stateEvt := range evt.Unsigned.InviteRoomState {
		if stateEvt == nil {
			continue
		}
		_ = stateEvt.Content.ParseRaw(stateEvt.Type)
		switch stateEvt.Type {
		case event.StateCreate:
			switch string(stateEvt.Content.AsCreate().Type) {
			case string(event.RoomTypeSpace):
				d.Kind = pb.RoomTypeSpace
			case "org.matrix.msc3417.call":
				d.Kind = pb.RoomTypeCall
			}
		case event.StateJoinRules:
			d.JoinRule = stateEvt.Content.AsJoinRules().JoinRule
		case event.StateRoomName:
			d.Name = stateEvt.Content.AsRoomName().Name
		case event.StateCanonicalAlias:
			d.Alias = string(stateEvt.Content.AsCanonicalAlias().Alias)
		}
	}
	return d
}

func (b *Bot) upsertInvite(evt *event.Event, details inviteDetails) *core.Record {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(evt.RoomID)})
	if err != nil {
		collection, cerr := b.app.FindCollectionByNameOrId(pb.CollectionInvites)
		if cerr != nil {
			return nil
		}
		rec = core.NewRecord(collection)
		rec.Set(pb.FieldRoomID, string(evt.RoomID))
		rec.Set(pb.FieldStatus, pb.InviteStatusPending)
		rec.Set(pb.FieldAttempts, 0)
	}
	rec.Set(pb.FieldName, details.Name)
	rec.Set(pb.FieldRoomType, details.Kind)
	rec.Set(pb.FieldInviter, string(evt.Sender))
	rec.Set(pb.FieldJoinRule, string(details.JoinRule))
	rec.Set(pb.FieldIsDirect, details.IsDirect)
	// Only a genuinely newer invite restarts the policy. A re-delivered invite
	// from sync must not erase a dashboard decision that is waiting for the
	// poller (or one that already ran).
	updated := pb.TimeOf(rec, "updated")
	reset := updated.IsZero() || evt.Timestamp > updated.UnixMilli()
	if reset {
		rec.Set(pb.FieldStatus, pb.InviteStatusPending)
		rec.Set(pb.FieldDecidedBy, "")
		rec.Set(pb.FieldDecidedAt, time.Time{})
		rec.Set(pb.FieldHandledAt, time.Time{})
		rec.Set(pb.FieldError, "")
		rec.Set(pb.FieldAttempts, 1)
	} else {
		rec.Set(pb.FieldAttempts, rec.GetInt(pb.FieldAttempts)+1)
	}
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Msg("failed to persist invite")
		return nil
	}
	return rec
}

func (b *Bot) setInviteStatus(rec *core.Record, status, by, lastErr string) {
	if rec == nil {
		return
	}
	rec.Set(pb.FieldStatus, status)
	rec.Set(pb.FieldDecidedBy, by)
	rec.Set(pb.FieldDecidedAt, pb.Now())
	if status == pb.InviteStatusAccepted || status == pb.InviteStatusDenied ||
		status == pb.InviteStatusBlocked || status == pb.InviteStatusFailed {
		rec.Set(pb.FieldHandledAt, pb.Now())
	}
	rec.Set(pb.FieldError, lastErr)
	if err := b.app.Save(rec); err != nil {
		b.log.Warn().Err(err).Msg("failed to update invite status")
	}
}

func (b *Bot) acceptInvite(ctx context.Context, rec *core.Record, roomID id.RoomID, by string) {
	b.setInviteStatus(rec, pb.InviteStatusAccepted, by, "")
	b.joins.Enqueue(JoinRequest{
		RoomID: roomID,
		Source: "invite",
		Reason: by,
	})
}

func (b *Bot) rejectInvite(ctx context.Context, rec *core.Record, roomID id.RoomID, reason string) {
	b.setInviteStatus(rec, pb.InviteStatusBlocked, "policy", reason)
	go func() {
		if err := b.LeaveRoom(ctx, roomID, "invite rejected: "+reason); err != nil {
			b.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to reject invite")
		}
	}()
}

func (b *Bot) notifyInvite(ctx context.Context, evt *event.Event, details inviteDetails, rec *core.Record) {
	text := fmt.Sprintf(
		"Invite pending approval\nRoom: %s\nID: %s\nInviter: %s\nKind: %s\nJoin rule: %s\n\nApprove with: !invite accept %s\nDeny with: !invite deny %s",
		displayRoom(details.Name, details.Alias, evt.RoomID),
		evt.RoomID,
		evt.Sender,
		details.Kind,
		displayJoinRule(details.JoinRule),
		evt.RoomID,
		evt.RoomID,
	)
	b.Alert(ctx, text)
}

// ApproveInvite joins or rejects a pending invite. It is used by the !invite
// tool and by the PocketBase admin hook.
func (b *Bot) ApproveInvite(ctx context.Context, roomID id.RoomID, approve bool, by string) error {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		return fmt.Errorf("invite for %s not found", roomID)
	}
	info, known := b.roomInfo(roomID)
	if approve {
		if known && info.Membership == event.MembershipJoin {
			b.setInviteStatus(rec, pb.InviteStatusAccepted, by, "")
			return nil
		}
		// A dashboard decision sets the status to accepted before this runs, so
		// always enqueue; the join queue de-duplicates concurrent requests.
		b.acceptInvite(ctx, rec, roomID, by)
		return nil
	}
	if known && info.Membership != event.MembershipInvite {
		// Never leave a room the bot actually joined because of an old record.
		return nil
	}
	b.rejectInvite(ctx, rec, roomID, "rejected by "+by)
	return nil
}

func (b *Bot) inviteMatches(patterns []string, evt *event.Event, details inviteDetails) bool {
	if len(patterns) == 0 {
		return false
	}
	values := []string{
		string(evt.Sender),
		details.Alias,
		string(evt.RoomID),
	}
	if server := serverName(evt.Sender); server != "" {
		values = append(values, "*:"+server)
	}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if pattern == "*" {
			return true
		}
		for _, value := range values {
			if value == "" {
				continue
			}
			if ok, err := path.Match(pattern, value); err == nil && ok {
				return true
			}
			if strings.EqualFold(pattern, value) {
				return true
			}
		}
	}
	return false
}

func displayRoom(name, alias string, roomID id.RoomID) string {
	switch {
	case name != "":
		return name
	case alias != "":
		return alias
	default:
		return string(roomID)
	}
}

func displayJoinRule(rule event.JoinRule) string {
	if rule == "" {
		return "unknown"
	}
	return string(rule)
}

// markInviteFailed records that an accepted invite could not be joined.
func (b *Bot) markInviteFailed(roomID id.RoomID, cause error) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		return
	}
	b.setInviteStatus(rec, pb.InviteStatusFailed, "join", cause.Error())
}

// ProcessInviteDecisions applies decisions made in the PocketBase dashboard.
// The dashboard only changes the status, so terminal rows without handled_at
// are picked up here and joined or rejected.
func (b *Bot) ProcessInviteDecisions(ctx context.Context) {
	records, err := b.app.FindRecordsByFilter(pb.CollectionInvites,
		"status = {:accepted} || status = {:denied} || status = {:blocked}",
		"-updated", 50, 0,
		map[string]any{
			"accepted": pb.InviteStatusAccepted,
			"denied":   pb.InviteStatusDenied,
			"blocked":  pb.InviteStatusBlocked,
		})
	if err != nil {
		return
	}
	for _, rec := range records {
		if !pb.TimeOf(rec, pb.FieldHandledAt).IsZero() {
			continue
		}
		roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
		if roomID == "" {
			continue
		}
		status := rec.GetString(pb.FieldStatus)
		rec.Set(pb.FieldHandledAt, pb.Now())
		if err := b.app.Save(rec); err != nil {
			b.log.Warn().Err(err).Msg("failed to claim invite decision")
			continue
		}
		b.log.Info().Str("room_id", string(roomID)).Str("status", status).Msg("applying dashboard invite decision")
		if err := b.ApproveInvite(ctx, roomID, status == pb.InviteStatusAccepted, "dashboard"); err != nil {
			b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to apply invite decision")
		}
	}
}
