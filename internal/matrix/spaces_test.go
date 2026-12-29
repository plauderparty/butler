package matrix_test

import (
	"context"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/testsupport"
)

func TestRemoveSpaceChildSendsEmptyStateAndUpdatesCache(t *testing.T) {
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	parent := id.RoomID("!space:test")
	child := id.RoomID("!missing:test")
	testsupport.Room(t, fx.Bot, parent, "Space", "space", event.JoinRuleInvite, "@owner:test", map[id.UserID]int{"@owner:test": 100})
	testsupport.State(t, fx.Bot, parent, event.StateSpaceChild, string(child), map[string]any{"via": []string{"test"}})
	if info, _ := fx.Bot.RoomInfo(parent); info.SpaceChildren[child].Via == nil {
		t.Fatal("test setup did not register child")
	}

	if err := fx.Bot.RemoveSpaceChild(context.Background(), parent, child); err != nil {
		t.Fatalf("remove Space child: %v", err)
	}
	puts := hs.StatePuts()
	if len(puts) != 1 {
		t.Fatalf("state PUT calls = %d, want 1", len(puts))
	}
	got := puts[0]
	if got.RoomID != parent || got.Type != event.StateSpaceChild.Type || got.StateKey != string(child) {
		t.Fatalf("state PUT = %+v", got)
	}
	if len(got.Content) != 0 {
		t.Fatalf("state PUT content = %+v, want empty object", got.Content)
	}
	info, _ := fx.Bot.RoomInfo(parent)
	if _, exists := info.SpaceChildren[child]; exists {
		t.Fatalf("child remained in local Space cache: %+v", info.SpaceChildren)
	}
}

func TestRemoveSpaceChildRequiresConnectedClient(t *testing.T) {
	fx := testsupport.NewBot(t)
	err := fx.Bot.RemoveSpaceChild(context.Background(), "!space:test", "!child:test")
	if err == nil {
		t.Fatal("expected error without connected client")
	}
}
