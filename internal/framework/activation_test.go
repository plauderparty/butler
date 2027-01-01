// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestFeatureEnabledForRoomDefaultsOffAndUsesNearestVerifiedScope(t *testing.T) {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	st := NewStore(fx.App)
	owner := id.UserID("@owner:test")
	root := id.RoomID("!root:test")
	sub := id.RoomID("!sub:test")
	room := id.RoomID("!room:test")
	standalone := id.RoomID("!standalone:test")
	users := map[id.UserID]int{owner: 100}
	testsupport.Room(t, fx.Bot, root, "Root", "space", event.JoinRuleInvite, owner, users)
	testsupport.Room(t, fx.Bot, sub, "Sub", "space", event.JoinRuleInvite, owner, users)
	testsupport.Room(t, fx.Bot, room, "Room", "room", event.JoinRuleInvite, owner, users)
	testsupport.Child(t, fx.Bot, root, sub, true)
	testsupport.Child(t, fx.Bot, sub, room, true)
	testsupport.Room(t, fx.Bot, standalone, "Standalone", "room", event.JoinRuleInvite, owner, users)

	enabled := func(roomID id.RoomID) bool {
		t.Helper()
		ok, err := FeatureEnabledForRoom(context.Background(), fx.Bot, sp, st, "probe", roomID)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	set := func(kind spaces.Kind, roomID id.RoomID, value bool) {
		t.Helper()
		if err := st.Set("probe", kind, roomID, value, nil, owner); err != nil {
			t.Fatal(err)
		}
	}
	if enabled(room) || enabled(standalone) || enabled(root) {
		t.Fatal("feature was enabled without an owner setting")
	}
	set(KindSpace, root, true)
	if !enabled(root) || !enabled(sub) || !enabled(room) {
		t.Fatal("enabled Space did not cover its verified descendants")
	}
	if enabled(standalone) {
		t.Fatal("enabled Space leaked into a standalone room")
	}
	set(KindSpace, sub, false)
	if enabled(room) {
		t.Fatal("explicit disabled sub-Space did not block inheritance")
	}
	set(KindRoom, room, true)
	if !enabled(room) {
		t.Fatal("explicit room enable did not override its Space")
	}
	set(KindRoom, room, false)
	if enabled(room) {
		t.Fatal("explicit room disable did not override its Space")
	}
	set(KindSpace, sub, true)
	set(KindRoom, room, false)
	if enabled(room) {
		t.Fatal("room disable did not win over parent Space")
	}
	set(KindRoom, room, true)
	set(KindSpace, root, false)
	if !enabled(room) {
		t.Fatal("explicit room enable did not survive root disable")
	}
	set(KindRoom, standalone, true)
	if !enabled(standalone) {
		t.Fatal("standalone room enable failed")
	}
}
