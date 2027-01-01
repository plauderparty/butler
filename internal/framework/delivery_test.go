// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type deliveryTestFeature struct{}

func (deliveryTestFeature) Manifest() Manifest {
	return Manifest{Key: "probe", Name: "Probe", Role: Member}
}

func (deliveryTestFeature) Register(*Host) error { return nil }

func TestDeliveryGuardUsesCurrentMembershipAndPolicy(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	st := NewStore(fx.App)
	reg := NewRegistry()
	if err := reg.Add(deliveryTestFeature{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), events.New(log, 8), st); err != nil {
		t.Fatal(err)
	}
	room := id.RoomID("!room:test")
	alice := id.UserID("@alice:test")
	botID := fx.Bot.UserID()
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRuleInvite, alice,
		map[id.UserID]int{alice: 100, botID: 100})
	hs.SetMemberState(room, botID, event.MembershipJoin)
	hs.SetMemberState(room, alice, event.MembershipJoin)
	guard := newDeliveryGuard(fx.Bot, sp, st, reg)

	check := func() (bool, string, error) {
		return guard.CheckDelivery(context.Background(), room, alice, "probe")
	}
	if skip, reason, err := check(); err != nil || skip {
		t.Fatalf("eligible delivery skipped=%v reason=%q err=%v", skip, reason, err)
	}
	hs.SetMemberState(room, alice, event.MembershipLeave)
	if skip, _, err := check(); err != nil || !skip {
		t.Fatalf("departed recipient skipped=%v err=%v", skip, err)
	}
	hs.SetMemberState(room, alice, event.MembershipJoin)
	if err := st.SetPolicy(context.Background(), store.Policy{
		Feature: "probe", RoomID: room, Allowed: false, Chat: "inherit",
	}); err != nil {
		t.Fatal(err)
	}
	if skip, _, err := check(); err != nil || !skip {
		t.Fatalf("disabled feature skipped=%v err=%v", skip, err)
	}
	if err := st.SetPolicy(context.Background(), store.Policy{
		Feature: "probe", RoomID: room, Allowed: true, Chat: "inherit",
	}); err != nil {
		t.Fatal(err)
	}
	hs.SetMemberState(room, botID, event.MembershipLeave)
	if skip, _, err := check(); err != nil || !skip {
		t.Fatalf("removed bot skipped=%v err=%v", skip, err)
	}
}

type deliveryOptInFeature struct{}

func (deliveryOptInFeature) Manifest() Manifest {
	return Manifest{Key: "opt-in-delivery", Name: "Opt-in delivery", Role: Member, RequiresEnable: true}
}

func (deliveryOptInFeature) Register(*Host) error { return nil }

func TestDeliveryGuardSkipsOptInFeatureUntilEnabled(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	st := NewStore(fx.App)
	reg := NewRegistry()
	if err := reg.Add(deliveryOptInFeature{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), events.New(log, 8), st); err != nil {
		t.Fatal(err)
	}
	room := id.RoomID("!room:test")
	alice := id.UserID("@alice:test")
	botID := fx.Bot.UserID()
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRuleInvite, alice,
		map[id.UserID]int{alice: 100, botID: 100})
	hs.SetMemberState(room, botID, event.MembershipJoin)
	hs.SetMemberState(room, alice, event.MembershipJoin)
	guard := newDeliveryGuard(fx.Bot, sp, st, reg)
	check := func() (bool, string, error) {
		return guard.CheckDelivery(context.Background(), room, alice, "opt-in-delivery")
	}
	if skip, reason, err := check(); err != nil || !skip || reason != "feature is not enabled here" {
		t.Fatalf("disabled opt-in delivery skip=%v reason=%q err=%v", skip, reason, err)
	}
	if err := st.Set("opt-in-delivery", KindRoom, room, true, nil, alice); err != nil {
		t.Fatal(err)
	}
	if skip, reason, err := check(); err != nil || skip {
		t.Fatalf("enabled opt-in delivery skip=%v reason=%q err=%v", skip, reason, err)
	}
}
