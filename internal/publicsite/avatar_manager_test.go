// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"
)

func avatarTestPNG(t *testing.T, shade color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			img.SetRGBA(x, y, shade)
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type avatarDownloadStub struct {
	mu    sync.Mutex
	data  map[string][]byte
	calls int
}

func (d *avatarDownloadStub) download(_ context.Context, uri id.ContentURI, _ int64) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	return d.data[uri.String()], nil
}

func (d *avatarDownloadStub) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func waitAvatarTrigger(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for avatar completion")
	}
}

func TestAvatarCacheReusesUnchangedSourceAcrossRestart(t *testing.T) {
	cacheRoot := t.TempDir()
	red := avatarTestPNG(t, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	download := &avatarDownloadStub{data: map[string][]byte{"mxc://example.test/avatar-one": red}}
	trigger := make(chan struct{}, 4)
	manager := newAvatarManager(cacheRoot, download.download, func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}, zerolog.Nop())
	ctx, cancel := context.WithCancel(context.Background())
	manager.start(ctx)

	roomID := id.RoomID("!room:example.test")
	entry := &Entry{RoomID: roomID, Name: "Room", Kind: "room", Anchor: "0123456789ab"}
	snap := &Snapshot{Communities: []*Entry{entry}}
	source := "mxc://example.test/avatar-one"
	desired := manager.attach(snap, func(id.RoomID) (string, bool) { return source, true })
	if entry.AvatarURL != "" {
		t.Fatalf("avatar URL before fetch = %q, want empty", entry.AvatarURL)
	}
	manager.syncPublished(desired)
	waitAvatarTrigger(t, trigger)
	desired = manager.attach(snap, func(id.RoomID) (string, bool) { return source, true })
	if entry.AvatarURL == "" {
		t.Fatal("avatar URL missing after validated fetch")
	}
	if got := download.callCount(); got != 1 {
		t.Fatalf("downloads = %d, want 1", got)
	}
	// Another refresh with unchanged source must not enqueue work.
	manager.syncPublished(desired)
	if got := download.callCount(); got != 1 {
		t.Fatalf("downloads after unchanged refresh = %d, want 1", got)
	}
	cancel()
	manager.wait()

	restarted := newAvatarManager(cacheRoot, download.download, nil, zerolog.Nop())
	entry = &Entry{RoomID: roomID, Name: "Room", Kind: "room", Anchor: "0123456789ab"}
	restarted.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return source, true })
	if entry.AvatarURL == "" {
		t.Fatal("persisted avatar was not reused after restart")
	}
	if got := download.callCount(); got != 1 {
		t.Fatalf("downloads after restart = %d, want 1", got)
	}
}

func TestAvatarCacheReplacesAndRemovesMedia(t *testing.T) {
	cacheRoot := t.TempDir()
	red := avatarTestPNG(t, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	blue := avatarTestPNG(t, color.RGBA{R: 40, G: 60, B: 220, A: 255})
	download := &avatarDownloadStub{data: map[string][]byte{
		"mxc://example.test/red": red, "mxc://example.test/blue": blue,
	}}
	trigger := make(chan struct{}, 4)
	manager := newAvatarManager(cacheRoot, download.download, func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}, zerolog.Nop())
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); manager.wait() }()
	manager.start(ctx)

	token := "0123456789ab"
	entry := &Entry{RoomID: "!room:example.test", Anchor: token}
	first := "mxc://example.test/red"
	desired := manager.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return first, true })
	manager.syncPublished(desired)
	waitAvatarTrigger(t, trigger)
	manager.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return first, true })
	firstURL := entry.AvatarURL
	if firstURL == "" {
		t.Fatal("first avatar URL missing")
	}
	firstFile := manager.avatarPath(manager.records[token].Digest)
	if _, err := os.Stat(firstFile); err != nil {
		t.Fatal(err)
	}

	second := "mxc://example.test/blue"
	desired = manager.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return second, true })
	if entry.AvatarURL != "" {
		t.Fatal("changed avatar still exposed the old URL")
	}
	manager.syncPublished(desired)
	if _, err := os.Stat(firstFile); !os.IsNotExist(err) {
		t.Fatalf("old avatar file still exists after replacement: %v", err)
	}
	waitAvatarTrigger(t, trigger)
	desired = manager.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return second, true })
	if entry.AvatarURL == "" || entry.AvatarURL == firstURL {
		t.Fatalf("replacement avatar URL = %q", entry.AvatarURL)
	}
	secondDigest := manager.records[token].Digest
	secondFile := manager.avatarPath(secondDigest)

	manager.syncPublished(nil)
	if _, ok := manager.records[token]; ok {
		t.Fatal("removed entry kept its avatar record")
	}
	if _, err := os.Stat(secondFile); !os.IsNotExist(err) {
		t.Fatalf("removed avatar file still exists: %v", err)
	}
	if _, err := manager.open(token, secondDigest); err == nil {
		t.Fatal("removed avatar could still be opened")
	}
}

func TestAvatarCacheRejectsInvalidImage(t *testing.T) {
	download := &avatarDownloadStub{data: map[string][]byte{
		"mxc://example.test/bad": []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>"),
	}}
	manager := newAvatarManager(t.TempDir(), download.download, nil, zerolog.Nop())
	ctx, cancel := context.WithCancel(context.Background())
	manager.start(ctx)
	defer func() { cancel(); manager.wait() }()

	token := "abcdefabcdef"
	entry := &Entry{RoomID: "!bad:example.test", Anchor: token}
	source := "mxc://example.test/bad"
	manager.syncPublished(manager.attach(&Snapshot{Communities: []*Entry{entry}}, func(id.RoomID) (string, bool) { return source, true }))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		_, stored := manager.records[token]
		inflight := len(manager.inflight)
		manager.mu.Unlock()
		if inflight == 0 {
			if stored {
				t.Fatal("invalid image was cached")
			}
			if entry.AvatarURL != "" {
				t.Fatal("invalid image produced a public URL")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for invalid image rejection")
}

func TestAvatarCacheIgnoresCorruptPersistedFiles(t *testing.T) {
	cacheRoot := t.TempDir()
	manager := newAvatarManager(cacheRoot, nil, nil, zerolog.Nop())
	token := "0123456789ab"
	digest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	record := avatarRecord{SourceURL: "mxc://example.test/a", Digest: digest}
	manager.records[token] = record
	if err := manager.persistLocked(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(manager.filesDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.avatarPath(digest), []byte("not the digest"), 0o640); err != nil {
		t.Fatal(err)
	}
	restarted := newAvatarManager(cacheRoot, nil, nil, zerolog.Nop())
	if _, ok := restarted.records[token]; ok {
		t.Fatal("corrupt cached file was trusted")
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, "public-avatars", "index.json")); err != nil {
		t.Fatalf("index file missing: %v", err)
	}
}
