// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestOpenAvatarFailsClosedWhenSnapshotStaleOrUnpublished(t *testing.T) {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = true
	settings.DirectoryStaleSeconds = 60
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	site := New(fx.Bot, t.TempDir(), zerolog.Nop())
	roomID := id.RoomID("!room:test")
	token := OpaqueID(roomID)
	digest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	record := avatarRecord{SourceURL: "mxc://test/avatar", Digest: digest}
	if err := writeFileAtomic(site.avatars.avatarPath(digest), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	site.avatars.records[token] = record
	entry := &Entry{RoomID: roomID, AvatarURL: avatarPublicPath(token, digest)}
	snap := &Snapshot{Available: true, Communities: []*Entry{entry}}
	SortAndIndex(snap)
	site.mu.Lock()
	site.snap = snap
	site.lastSuccess = time.Now()
	site.mu.Unlock()
	if file, err := site.OpenAvatar(token, digest); err != nil {
		t.Fatalf("published avatar rejected: %v", err)
	} else {
		_ = file.Close()
	}
	if _, err := site.OpenAvatar(token, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); err == nil {
		t.Fatal("unreferenced digest was served")
	}
	site.mu.Lock()
	site.lastSuccess = time.Now().Add(-2 * time.Minute)
	site.mu.Unlock()
	if _, err := site.OpenAvatar(token, digest); err == nil {
		t.Fatal("stale snapshot still served an avatar")
	}
	site.mu.Lock()
	site.lastSuccess = time.Now()
	entry.AvatarURL = ""
	site.mu.Unlock()
	if _, err := site.OpenAvatar(token, digest); err == nil {
		t.Fatal("unpublished avatar still served")
	}
	if _, err := os.Stat(site.avatars.avatarPath(digest)); err != nil {
		t.Fatalf("test fixture unexpectedly missing file: %v", err)
	}
}

func TestOpenAvatarServesStandaloneRoomToken(t *testing.T) {
	fx := testsupport.NewBot(t)
	settings := pb.DefaultSettings(fx.Cfg)
	settings.DirectoryEnabled = true
	settings.DirectoryStaleSeconds = 60
	if err := pb.SaveSettings(fx.App, fx.Cfg, settings); err != nil {
		t.Fatal(err)
	}
	if err := fx.Bot.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	site := New(fx.Bot, t.TempDir(), zerolog.Nop())
	roomID := id.RoomID("!standalone:test")
	token := OpaqueID(roomID)
	digest := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	record := avatarRecord{SourceURL: "mxc://test/room-avatar", Digest: digest}
	if err := writeFileAtomic(site.avatars.avatarPath(digest), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	site.avatars.records[token] = record
	room := &Entry{RoomID: roomID, Name: "Lobby", AvatarURL: avatarPublicPath(token, digest)}
	snap := &Snapshot{Available: true, Rooms: []*Entry{room}}
	SortAndIndex(snap)
	site.mu.Lock()
	site.snap = snap
	site.lastSuccess = time.Now()
	site.mu.Unlock()
	file, err := site.OpenAvatar(token, digest)
	if err != nil {
		t.Fatalf("published standalone room avatar rejected: %v", err)
	}
	_ = file.Close()
	room.AvatarURL = ""
	if _, err := site.OpenAvatar(token, digest); err == nil {
		t.Fatal("unpublished standalone room avatar still served")
	}
}
