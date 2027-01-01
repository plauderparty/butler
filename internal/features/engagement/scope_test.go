// SPDX-License-Identifier: GPL-3.0-or-later

package engagement

import (
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestScopeResolutionSeparatesSpacesAndStandaloneRooms(t *testing.T) {
	f, fx := testFeature(t)
	alice := id.UserID("@alice:test")
	space := id.RoomID("!space:test")
	child := id.RoomID("!child:test")
	standalone := id.RoomID("!alone:test")
	users := map[id.UserID]int{alice: 100}
	testsupport.Room(t, fx.Bot, space, "Community", "space", event.JoinRulePublic, alice, users)
	testsupport.Room(t, fx.Bot, child, "General", "", event.JoinRulePublic, alice, users)
	testsupport.Room(t, fx.Bot, standalone, "Standalone", "", event.JoinRulePublic, alice, users)
	testsupport.Child(t, fx.Bot, space, child, true)

	if got := f.scopesForRoom(child); len(got) != 0 {
		t.Fatalf("disabled Space room produced scopes: %+v", got)
	}
	ctx := &framework.CommandContext{Actor: alice, Target: framework.Target{Kind: framework.KindSpace, ID: space}}
	if _, err := f.cmdEnable(t.Context(), ctx); err != nil {
		t.Fatal(err)
	}
	scopes := f.scopesForRoom(child)
	if len(scopes) != 1 || scopes[0].kind != framework.KindSpace || scopes[0].id != space {
		t.Fatalf("scopes for Space child = %+v", scopes)
	}

	// Enabling the child room itself never creates a second standalone board.
	roomCtx := &framework.CommandContext{Actor: alice, Target: framework.Target{Kind: framework.KindRoom, ID: child}}
	if _, err := f.cmdEnable(t.Context(), roomCtx); err == nil {
		t.Fatal("room inside a Space was accepted as a standalone board")
	}

	aloneCtx := &framework.CommandContext{Actor: alice, Target: framework.Target{Kind: framework.KindRoom, ID: standalone}}
	if _, err := f.cmdEnable(t.Context(), aloneCtx); err != nil {
		t.Fatal(err)
	}
	scopes = f.scopesForRoom(standalone)
	if len(scopes) != 1 || scopes[0].kind != framework.KindRoom || scopes[0].id != standalone {
		t.Fatalf("standalone scopes = %+v", scopes)
	}

	setting, ok, err := f.host.Setting(framework.KindSpace, space)
	if err != nil || !ok || !setting.Enabled {
		t.Fatalf("Space setting = %+v ok=%v err=%v", setting, ok, err)
	}
	since := f.scopeSince(scoreScope{kind: framework.KindSpace, id: space})
	if since.IsZero() || time.Since(since) > time.Minute {
		t.Fatalf("Space start intent = %v", since)
	}

	if _, err := f.cmdDisable(t.Context(), ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.scopesForRoom(child); len(got) != 0 {
		t.Fatalf("disabled Space still produced scopes: %+v", got)
	}
	if got := f.scopeSince(scoreScope{kind: framework.KindSpace, id: space}); !got.Equal(since) {
		t.Fatalf("disable lost start intent: %v != %v", got, since)
	}
}
