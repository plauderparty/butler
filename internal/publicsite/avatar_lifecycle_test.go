// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/testsupport"
)

type lifecycleProvider struct {
	snap *Snapshot
	err  error
}

func (p *lifecycleProvider) Build(context.Context) (*Snapshot, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.snap, nil
}

func TestRefreshLifecycleKeepsCacheOnFailureAndRemovesAfterUnpublish(t *testing.T) {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = true
	settings.DirectoryRefreshSeconds = 3600
	settings.DirectoryStaleSeconds = 3600
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	roomID := id.RoomID("!lifecycle:test")
	testsupport.Room(t, fx.Bot, roomID, "Garden", "space", event.JoinRulePublic, "@alice:test", map[id.UserID]int{"@alice:test": 100})
	testsupport.State(t, fx.Bot, roomID, event.StateRoomAvatar, "", map[string]any{"url": "mxc://test/lifecycle"})

	site := New(fx.Bot, t.TempDir(), zerolog.Nop())
	token := OpaqueID(roomID)
	digest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := writeFileAtomic(site.avatars.avatarPath(digest), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	site.avatars.records[token] = avatarRecord{SourceURL: "mxc://test/lifecycle", Digest: digest}
	snap := func() *Snapshot {
		return &Snapshot{Communities: []*Entry{{
			RoomID: roomID, Name: "Garden", Kind: pb.RoomTypeSpace,
			Children: []*Entry{{RoomID: "!child:test", Name: "General", Kind: pb.RoomTypeRoom}},
		}}}
	}
	provider := &lifecycleProvider{snap: snap()}
	site.SetProvider(provider)
	if err := site.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	current := site.Current()
	if current == nil || len(current.Communities) != 1 || current.Communities[0].AvatarURL != avatarPublicPath(token, digest) {
		t.Fatalf("refreshed snapshot did not publish cached avatar: %+v", current)
	}
	if file, err := site.OpenAvatar(token, digest); err != nil {
		t.Fatalf("published avatar unavailable: %v", err)
	} else {
		_ = file.Close()
	}

	provider.err = errors.New("homeserver unavailable")
	if err := site.Refresh(context.Background()); err == nil {
		t.Fatal("failing refresh unexpectedly succeeded")
	}
	if _, err := site.OpenAvatar(token, digest); err == nil {
		t.Fatal("avatar served during failed refresh")
	}
	if _, ok := site.avatars.records[token]; !ok {
		t.Fatal("transient failure deleted cached avatar record")
	}
	if _, err := os.Stat(site.avatars.avatarPath(digest)); err != nil {
		t.Fatalf("transient failure deleted cached avatar file: %v", err)
	}

	provider.err = nil
	provider.snap = &Snapshot{}
	if err := site.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := site.avatars.records[token]; ok {
		t.Fatal("confirmed child removal kept avatar record")
	}
	if _, err := os.Stat(site.avatars.avatarPath(digest)); !os.IsNotExist(err) {
		t.Fatalf("confirmed removal kept avatar file: %v", err)
	}
	if _, err := site.OpenAvatar(token, digest); err == nil {
		t.Fatal("removed avatar still served")
	}
}
