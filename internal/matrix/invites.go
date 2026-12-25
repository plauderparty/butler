// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

type inviteDetails struct {
	Kind               string
	JoinRule           event.JoinRule
	Name               string
	Alias              string
	IsDirect           bool
	Creator            id.UserID
	AdditionalCreators []id.UserID
	CreatorPower       bool
	PowerLevels        *event.PowerLevelsEventContent
}

type inviteAuthority struct {
	Known   bool
	IsAdmin bool
	Level   int
	Reason  string
}

// handleInvite applies the configured invite policy. It is called for every
// m.room.member invite addressed to the bot, including invites seen during the
// initial sync.
//
// Room and Space invitations have a strict target-authority requirement that
// policy, allowlists and manual approval cannot waive: the inviter must be a
// current administrator of the target. Unknown authority is checked with a
// short temporary join and immediate leave on failure.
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

	settings := b.Settings()
	authority := b.evaluateInviteAuthority(evt, details, settings)
	rec := b.upsertInvite(evt, details, authority)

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

	if details.Kind == pb.RoomTypeDM {
		b.handleDMInvite(ctx, evt, details, rec, settings)
		return
	}
	b.handleChannelInvite(ctx, evt, details, authority, rec, settings)
}

func (b *Bot) handleDMInvite(ctx context.Context, evt *event.Event, details inviteDetails, rec *core.Record, settings pb.Settings) {
	mode := settings.InviteMode(details.Kind)
	reason := ""
	switch {
	case settings.DMPolicy == "deny":
		mode = config.InviteDeny
		reason = "DM policy is deny"
	case b.inviteMatches(settings.AutoJoinDenylist, evt, details):
		mode = config.InviteDeny
		reason = "inviter or room matches the deny list"
	case !settings.AllowRemoteInvites && !b.isOwner(evt.Sender) && b.inviteIsRemote(evt):
		mode = config.InviteDeny
		reason = "remote homeserver invites are disabled"
	case b.pendingInviteCount(evt.Sender, evt.RoomID) >= settings.MaxPendingInvites:
		mode = config.InviteDeny
		reason = "inviter has too many pending invites"
	}
	if reason != "" && rec != nil {
		rec.Set(pb.FieldError, reason)
		_ = b.app.Save(rec)
	}
	switch mode {
	case config.InviteDeny:
		b.rejectInvite(ctx, rec, evt.RoomID, reason)
	case config.InviteAutoAccept:
		b.acceptDMInvite(rec, evt.RoomID, "policy:auto_accept")
	case config.InviteAllowlist:
		if b.isOwner(evt.Sender) || b.inviteMatches(settings.AutoJoinAllowlist, evt, details) {
			b.acceptDMInvite(rec, evt.RoomID, "policy:allowlist")
		} else {
			b.rejectInvite(ctx, rec, evt.RoomID, "inviter or DM is not in the allow list")
		}
	case config.InviteManual:
		b.setInviteStatus(rec, pb.InviteStatusPending, "policy:manual", reason)
		if rec == nil || rec.GetInt(pb.FieldAttempts) <= 1 {
			b.notifyInvite(ctx, evt, details, rec)
		}
	default:
		if reason == "" {
			reason = "direct-message invites require manual approval"
		}
		b.setInviteStatus(rec, pb.InviteStatusPending, "policy:manual", reason)
		if rec == nil || rec.GetInt(pb.FieldAttempts) <= 1 {
			b.notifyInvite(ctx, evt, details, rec)
		}
	}
}

func (b *Bot) handleChannelInvite(ctx context.Context, evt *event.Event, details inviteDetails, authority inviteAuthority, rec *core.Record, settings pb.Settings) {
	guard := b.ensureInviteGuard()
	mode := settings.InviteMode(details.Kind)
	reason := ""
	switch {
	case b.inviteMatches(settings.AutoJoinDenylist, evt, details):
		mode = config.InviteDeny
		reason = "inviter or room matches the deny list"
	case !settings.AllowRemoteInvites && !b.isOwner(evt.Sender) && b.inviteIsRemote(evt):
		mode = config.InviteDeny
		reason = "remote homeserver invites are disabled"
	case b.pendingInviteCount(evt.Sender, evt.RoomID) >= settings.MaxPendingInvites:
		mode = config.InviteDeny
		reason = "inviter has too many pending invites"
	}

	// Known non-administrators are rejected without joining. This is stricter
	// than the allow list and cannot be bypassed by manual approval.
	if mode != config.InviteDeny && authority.Known && !authority.IsAdmin {
		mode = config.InviteDeny
		reason = "inviter is not a room or space administrator"
	}

	if mode != config.InviteDeny && guard.cooldownActive(evt.RoomID, evt.Sender) {
		mode = config.InviteDeny
		reason = "inviter is in cooldown after failed authority verification"
	}
	if mode != config.InviteDeny && guard.isQuarantined(evt.RoomID) {
		mode = config.InviteDeny
		reason = "bot is leaving the room after failed authority verification"
	}

	if mode != config.InviteDeny && mode == config.InviteAllowlist {
		if !b.isOwner(evt.Sender) && !b.inviteMatches(settings.AutoJoinAllowlist, evt, details) {
			mode = config.InviteDeny
			reason = "inviter or room is not in the allow list"
		}
	}

	// A plugin/core claim is still required outside the general admin policy.
	// The claim never waives the inviter authority check above or below.
	if mode != config.InviteDeny && mode != config.InviteAdmin && b.inviteClaimer != nil && !b.isOwner(evt.Sender) {
		claimed, ok := b.inviteClaimer(evt.RoomID, details.Kind, details.JoinRule, evt.Sender)
		if !ok {
			mode = config.InviteManual
			reason = "no enabled plugin claims this room"
		} else if rec != nil {
			rec.Set(pb.FieldInvitePlugin, claimed)
		}
	}
	if reason != "" && rec != nil {
		rec.Set(pb.FieldError, reason)
		_ = b.app.Save(rec)
	}

	switch mode {
	case config.InviteDeny:
		if reason == "" {
			reason = "invite policy is deny"
		}
		b.log.Info().Str("room_id", string(evt.RoomID)).Str("inviter", string(evt.Sender)).Str("reason", reason).Msg("invite denied")
		b.rejectInvite(ctx, rec, evt.RoomID, reason)
	case config.InviteManual:
		b.setInviteStatus(rec, pb.InviteStatusPending, "policy:manual", reason)
		if rec == nil || rec.GetInt(pb.FieldAttempts) <= 1 {
			b.notifyInvite(ctx, evt, details, rec)
		}
	default:
		b.queueInviteVerification(rec, evt.RoomID, evt.Sender, "policy:"+mode)
	}
}

// queueInviteVerification queues a temporary join. Authority is verified
// against live room state after joining before the invite becomes accepted.
func (b *Bot) queueInviteVerification(rec *core.Record, roomID id.RoomID, inviter id.UserID, by string) {
	reason := "verifying inviter authority"
	if by != "" && by != inviteDecisionVerification {
		reason += " (" + by + ")"
	}
	b.setInviteStatus(rec, pb.InviteStatusPending, inviteDecisionVerification, reason)
	b.log.Info().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("queuing temporary join to verify inviter authority")
	if !b.joins.Enqueue(JoinRequest{RoomID: roomID, Source: "invite", Reason: reason, Inviter: inviter}) {
		b.setInviteStatus(rec, pb.InviteStatusFailed, "queue", "join queue rejected invite verification")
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
			create := stateEvt.Content.AsCreate()
			switch string(create.Type) {
			case string(event.RoomTypeSpace):
				d.Kind = pb.RoomTypeSpace
			case "org.matrix.msc3417.call":
				d.Kind = pb.RoomTypeCall
			}
			if create.Creator != "" {
				d.Creator = create.Creator
			}
			if len(create.AdditionalCreators) > 0 {
				d.AdditionalCreators = append([]id.UserID(nil), create.AdditionalCreators...)
			}
			d.CreatorPower = create.SupportsCreatorPower()
		case event.StateJoinRules:
			d.JoinRule = stateEvt.Content.AsJoinRules().JoinRule
		case event.StateRoomName:
			d.Name = stateEvt.Content.AsRoomName().Name
		case event.StateCanonicalAlias:
			d.Alias = string(stateEvt.Content.AsCanonicalAlias().Alias)
		case event.StatePowerLevels:
			d.PowerLevels = stateEvt.Content.AsPowerLevels()
		}
	}
	return d
}

// inviteAuthoritySnapshot is the shared input for deciding whether an inviter
// is a target-room administrator, regardless of whether authority came from
// stripped invite state, live state or the hydrated cache.
type inviteAuthoritySnapshot struct {
	HasPowerLevels     bool
	Level              int
	CreateKnown        bool
	Creator            id.UserID
	AdditionalCreators []id.UserID
	CreatorPower       bool
}

func (s inviteAuthoritySnapshot) allowsAdmin(inviter id.UserID, adminLevel int) bool {
	if s.HasPowerLevels {
		if s.Level >= adminLevel {
			return true
		}
		return s.CreatorPower && isInviteCreator(s.Creator, s.AdditionalCreators, inviter)
	}
	return isInviteCreator(s.Creator, s.AdditionalCreators, inviter)
}

func (b *Bot) evaluateInviteAuthority(evt *event.Event, details inviteDetails, settings pb.Settings) inviteAuthority {
	snapshot := inviteAuthoritySnapshot{
		HasPowerLevels:     details.PowerLevels != nil,
		CreateKnown:        details.Creator != "" || len(details.AdditionalCreators) > 0,
		Creator:            details.Creator,
		AdditionalCreators: details.AdditionalCreators,
		CreatorPower:       details.CreatorPower,
	}
	reason := "stripped invite state has no power levels"
	if snapshot.HasPowerLevels {
		snapshot.Level = details.PowerLevels.GetUserLevel(evt.Sender)
		reason = "power levels present in stripped invite state"
	}
	isAdmin := snapshot.allowsAdmin(evt.Sender, settings.AdminPowerLevel)
	known := snapshot.HasPowerLevels || isAdmin
	level := snapshot.Level
	if isAdmin && level < settings.AdminPowerLevel {
		level = settings.AdminPowerLevel
	}
	if known && isAdmin && !snapshot.HasPowerLevels {
		reason = "inviter is a room creator"
	} else if known && isAdmin && snapshot.HasPowerLevels && snapshot.Level < settings.AdminPowerLevel {
		reason = "inviter is a privileged room creator"
	}
	return inviteAuthority{Known: known, IsAdmin: isAdmin, Level: level, Reason: reason}
}

func (b *Bot) inviteIsRemote(evt *event.Event) bool {
	server := serverName(b.UserID())
	if server == "" {
		return false
	}
	return serverName(evt.Sender) != server || serverName(evt.RoomID) != server
}

func (b *Bot) pendingInviteCount(inviter id.UserID, excludeRoom id.RoomID) int {
	count, err := b.app.CountRecords(pb.CollectionInvites,
		dbx.NewExp("inviter = {:inviter} && room_id != {:room} && (status = {:pending} || status = {:accepted})",
			dbx.Params{
				"inviter":  string(inviter),
				"room":     string(excludeRoom),
				"pending":  pb.InviteStatusPending,
				"accepted": pb.InviteStatusAccepted,
			}))
	if err != nil {
		return 0
	}
	return int(count)
}

func (b *Bot) isOwner(mxid id.UserID) bool {
	for _, owner := range b.cfg.Bot.OwnerMXIDs {
		if owner == string(mxid) {
			return true
		}
	}
	if b.app == nil {
		return false
	}
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionGroupMembers,
		"group = {:group} && subject_type = {:type} && subject_id = {:id}",
		map[string]any{
			"group": pb.GroupOwnerID,
			"type":  pb.SubjectUser,
			"id":    string(mxid),
		})
	if err != nil {
		return false
	}
	expires := pb.TimeOf(rec, pb.FieldExpiresAt)
	return expires.IsZero() || expires.After(time.Now())
}

func (b *Bot) upsertInvite(evt *event.Event, details inviteDetails, authority inviteAuthority) *core.Record {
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
	rec.Set(pb.FieldInviterPL, authority.Level)
	rec.Set(pb.FieldInviterIsAdmin, authority.IsAdmin)
	rec.Set(pb.FieldRoomPLKnown, authority.Known)
	if b.isOwner(evt.Sender) {
		rec.Set(pb.FieldInviterAuthority, pb.InviterAuthorityOwner)
	} else if authority.IsAdmin {
		rec.Set(pb.FieldInviterAuthority, pb.InviterAuthorityAdmin)
	} else if authority.Known {
		rec.Set(pb.FieldInviterAuthority, pb.InviterAuthorityMember)
	} else {
		rec.Set(pb.FieldInviterAuthority, pb.InviterAuthorityUnknown)
	}
	if raw, err := json.Marshal(evt.Unsigned.InviteRoomState); err == nil {
		var stripped any
		if json.Unmarshal(raw, &stripped) == nil {
			rec.Set(pb.FieldStripped, stripped)
		}
	}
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
		rec.Set(pb.FieldInvitePlugin, "")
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

func (b *Bot) acceptDMInvite(rec *core.Record, roomID id.RoomID, by string) {
	b.setInviteStatus(rec, pb.InviteStatusAccepted, by, "")
	if !b.joins.Enqueue(JoinRequest{RoomID: roomID, Source: "invite", Reason: by}) {
		b.setInviteStatus(rec, pb.InviteStatusFailed, "queue", "join queue rejected DM invite")
	}
}

func (b *Bot) rejectInvite(ctx context.Context, rec *core.Record, roomID id.RoomID, reason string) {
	b.setInviteStatus(rec, pb.InviteStatusBlocked, "policy", reason)
	go func() {
		leaveCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := b.LeaveRoom(leaveCtx, roomID, "invite rejected: "+reason); err != nil {
			b.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to reject invite")
		}
	}()
}

func (b *Bot) notifyInvite(ctx context.Context, evt *event.Event, details inviteDetails, rec *core.Record) {
	authority := "unknown"
	level := 0
	if rec != nil {
		authority = rec.GetString(pb.FieldInviterAuthority)
		level = rec.GetInt(pb.FieldInviterPL)
	}
	text := fmt.Sprintf(
		"Invite pending approval\nRoom: %s\nID: %s\nInviter: %s\nKind: %s\nJoin rule: %s\nInviter authority: %s (PL %d)\n\nApprove with: !invite accept %s\nDeny with: !invite deny %s",
		displayRoom(details.Name, details.Alias, evt.RoomID),
		evt.RoomID,
		evt.Sender,
		details.Kind,
		displayJoinRule(details.JoinRule),
		authority,
		level,
		evt.RoomID,
		evt.RoomID,
	)
	b.Alert(ctx, text)
}

// CanManageInvite reports whether a Matrix actor may approve or reject an
// invite. Approval is always scoped to the invited room: a room admin in some
// other room must not be able to accept an invite on the bot's behalf.
func (b *Bot) CanManageInvite(actor id.UserID, roomID id.RoomID) (bool, string) {
	if actor == "" || roomID == "" {
		return false, "actor and room are required"
	}
	if b.isOwner(actor) {
		return true, ""
	}
	settings := b.Settings()
	if info, ok := b.RoomInfo(roomID); ok && info.Membership == event.MembershipJoin {
		if info.ActorPowerLevel(actor) >= settings.AdminPowerLevel {
			return true, ""
		}
		return false, "you need room admin power to approve this invite"
	}

	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		return false, "invite not found"
	}
	if rec.GetString(pb.FieldRoomType) == pb.RoomTypeDM {
		return false, "direct-message invites can only be approved by an owner"
	}
	if !rec.GetBool(pb.FieldRoomPLKnown) {
		return false, "room power levels are unknown; only an owner can approve this invite"
	}

	var stripped []*event.Event
	if raw := rec.Get(pb.FieldStripped); raw != nil {
		data, err := json.Marshal(raw)
		if err == nil {
			_ = json.Unmarshal(data, &stripped)
		}
	}
	for _, evt := range stripped {
		if evt == nil || evt.Type != event.StatePowerLevels {
			continue
		}
		_ = evt.Content.ParseRaw(event.StatePowerLevels)
		pl := evt.Content.AsPowerLevels()
		if pl == nil {
			continue
		}
		if pl.GetUserLevel(actor) >= settings.AdminPowerLevel {
			return true, ""
		}
		return false, "you are not a room or space admin"
	}
	return false, "room power levels are unavailable; only an owner can approve this invite"
}

// ApproveInvite joins or rejects a pending invite. It is used by the !invite
// tool and by the PocketBase admin hook. Callers that act on behalf of a
// Matrix user must call CanManageInvite first.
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
		inviter := id.UserID(rec.GetString(pb.FieldInviter))
		if rec.GetString(pb.FieldRoomType) == pb.RoomTypeDM {
			b.acceptDMInvite(rec, roomID, by)
			return nil
		}
		if inviter == "" {
			b.rejectInvite(ctx, rec, roomID, "invite has no identifiable inviter")
			return nil
		}
		// A recorded non-administrator cannot be approved. Unknown authority
		// still goes through the temporary-join verification path.
		if rec.GetBool(pb.FieldRoomPLKnown) && !rec.GetBool(pb.FieldInviterIsAdmin) {
			b.rejectInvite(ctx, rec, roomID, "inviter is not a room or space administrator")
			return nil
		}
		b.queueInviteVerification(rec, roomID, inviter, by)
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

func isInviteCreator(creator id.UserID, additional []id.UserID, inviter id.UserID) bool {
	if inviter == "" {
		return false
	}
	if creator == inviter {
		return true
	}
	for _, candidate := range additional {
		if candidate == inviter {
			return true
		}
	}
	return false
}

// verifyJoinedInvite checks the inviter's live power level and membership
// after a join. Unknown or unreadable authority always fails closed; a caller
// with no live client may only use the already-hydrated room cache in tests.
func (b *Bot) verifyJoinedInvite(ctx context.Context, roomID id.RoomID, inviter id.UserID) (string, bool) {
	if inviter == "" {
		return "invite has no identifiable inviter", false
	}
	adminLevel := b.Settings().AdminPowerLevel
	if adminLevel <= 0 {
		adminLevel = 100
	}

	cli := b.Client()
	if cli == nil {
		return b.verifyInviterFromCache(roomID, inviter, adminLevel)
	}

	var member event.MemberEventContent
	if err := cli.StateEvent(ctx, roomID, event.StateMember, string(inviter), &member); err != nil {
		return "inviter membership could not be verified after join", false
	}
	if member.Membership != event.MembershipJoin {
		return "inviter is not joined to the room", false
	}

	var power event.PowerLevelsEventContent
	plErr := cli.StateEvent(ctx, roomID, event.StatePowerLevels, "", &power)
	if plErr != nil && !errors.Is(plErr, mautrix.MNotFound) {
		// A transient fetch failure must not fall through to creator trust.
		return "inviter power levels could not be verified after join", false
	}
	snapshot := inviteAuthoritySnapshot{HasPowerLevels: plErr == nil}
	if snapshot.HasPowerLevels {
		snapshot.Level = power.GetUserLevel(inviter)
	}
	if !snapshot.HasPowerLevels || snapshot.Level < adminLevel {
		var create event.CreateEventContent
		createErr := cli.StateEvent(ctx, roomID, event.StateCreate, "", &create)
		if createErr == nil {
			snapshot.CreateKnown = true
			snapshot.Creator = create.Creator
			snapshot.AdditionalCreators = append([]id.UserID(nil), create.AdditionalCreators...)
			snapshot.CreatorPower = create.SupportsCreatorPower()
		} else if !snapshot.HasPowerLevels {
			return "inviter authority could not be verified after join", false
		}
	}
	if !snapshot.HasPowerLevels && !snapshot.CreateKnown {
		return "inviter authority could not be verified after join", false
	}
	if snapshot.allowsAdmin(inviter, adminLevel) {
		return "", true
	}
	return "inviter is not a room or space administrator", false
}

func (b *Bot) verifyInviterFromCache(roomID id.RoomID, inviter id.UserID, adminLevel int) (string, bool) {
	b.roomsMu.RLock()
	member, memberKnown := b.members[roomID][inviter]
	info := b.rooms[roomID]
	snapshot := inviteAuthoritySnapshot{}
	if info != nil {
		snapshot.HasPowerLevels = info.PowerLevels != nil
		if snapshot.HasPowerLevels {
			snapshot.Level = info.PowerLevels.GetUserLevel(inviter)
		}
		snapshot.CreateKnown = info.CreateKnown
		snapshot.Creator = info.Creator
		snapshot.AdditionalCreators = append([]id.UserID(nil), info.AdditionalCreators...)
		snapshot.CreatorPower = info.CreatorPower
	}
	b.roomsMu.RUnlock()

	if !memberKnown || member.Membership != event.MembershipJoin {
		return "inviter is not joined to the room", false
	}
	if !snapshot.HasPowerLevels && !snapshot.CreateKnown {
		return "inviter authority could not be verified", false
	}
	if snapshot.allowsAdmin(inviter, adminLevel) {
		return "", true
	}
	return "inviter is not a room or space administrator", false
}

func (b *Bot) markInviteBlocked(roomID id.RoomID, reason string) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		return
	}
	b.setInviteStatus(rec, pb.InviteStatusBlocked, inviteDecisionPostJoin, reason)
}

func (b *Bot) markInviteVerified(roomID id.RoomID) {
	rec, err := b.app.FindFirstRecordByFilter(pb.CollectionInvites,
		"room_id = {:id}", map[string]any{"id": string(roomID)})
	if err != nil {
		return
	}
	b.setInviteStatus(rec, pb.InviteStatusAccepted, inviteDecisionPostJoin, "")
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

// recoverPendingInvites finishes verification after a restart. Joins are
// idempotent and the invite row records that authority still needs checking.
func (b *Bot) recoverPendingInvites(ctx context.Context) {
	records, err := findAllByFilter(b.app, pb.CollectionInvites,
		"status = {:pending} && decided_by = {:by} && room_type != {:dm}",
		"room_id",
		map[string]any{
			"pending": pb.InviteStatusPending,
			"by":      inviteDecisionVerification,
			"dm":      pb.RoomTypeDM,
		})
	if err == nil {
		for _, rec := range records {
			roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
			inviter := id.UserID(rec.GetString(pb.FieldInviter))
			if roomID == "" || inviter == "" {
				continue
			}
			b.log.Info().Str("room_id", string(roomID)).Str("inviter", string(inviter)).Msg("resuming pending invite verification")
			b.joins.Enqueue(JoinRequest{
				RoomID:  roomID,
				Source:  "invite",
				Reason:  "resume invite verification after restart",
				Inviter: inviter,
			})
		}
	}

	// A crash between recording a failed verification and leaving the room
	// must not leave the bot joined. The cooldown itself is intentionally not
	// restored; only the membership cleanup is.
	rejected, err := findAllByFilter(b.app, pb.CollectionInvites,
		"status = {:blocked} && decided_by = {:by}",
		"room_id",
		map[string]any{"blocked": pb.InviteStatusBlocked, "by": inviteDecisionPostJoin})
	if err != nil {
		return
	}
	guard := b.ensureInviteGuard()
	for _, rec := range rejected {
		info, ok := b.roomInfo(id.RoomID(rec.GetString(pb.FieldRoomID)))
		if !ok || info.Membership != event.MembershipJoin {
			continue
		}
		guard.quarantineOnly(info.RoomID, id.UserID(rec.GetString(pb.FieldInviter)), rec.GetString(pb.FieldError))
		b.log.Warn().Str("room_id", string(info.RoomID)).Msg("recovered rejected invite membership after restart; leaving room")
	}
}

// ProcessInviteDecisions applies decisions made in the PocketBase dashboard.
// The dashboard only changes the status, so terminal rows without handled_at
// are picked up here and joined or rejected.
func (b *Bot) ProcessInviteDecisions(ctx context.Context) {
	records, err := b.app.FindRecordsByFilter(pb.CollectionInvites,
		"(status = {:accepted} || status = {:denied} || status = {:blocked}) && handled_at = {:unset}",
		"-updated", 50, 0,
		map[string]any{
			"accepted": pb.InviteStatusAccepted,
			"denied":   pb.InviteStatusDenied,
			"blocked":  pb.InviteStatusBlocked,
			"unset":    "",
		})
	if err != nil {
		return
	}
	for _, rec := range records {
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
