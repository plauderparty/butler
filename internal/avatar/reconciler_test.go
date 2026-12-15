// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fakeRemote struct {
	current    string
	uploads    []Image
	sets       []string
	currentErr error
	uploadErr  error
	setErr     error
}

func (f *fakeRemote) Current(context.Context) (string, error) {
	if f.currentErr != nil {
		return "", f.currentErr
	}
	return f.current, nil
}

func (f *fakeRemote) Upload(_ context.Context, img Image) (string, error) {
	if f.uploadErr != nil {
		return "", f.uploadErr
	}
	f.uploads = append(f.uploads, img)
	return fmt.Sprintf("mxc://test/upload-%d", len(f.uploads)), nil
}

func (f *fakeRemote) Set(_ context.Context, mxc string) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.sets = append(f.sets, mxc)
	f.current = mxc
	return nil
}

type memStore struct {
	record   Record
	present  bool
	loadErr  error
	saveErr  error
	clearErr error
}

func (s *memStore) Load(context.Context) (Record, bool, error) {
	if s.loadErr != nil {
		return Record{}, false, s.loadErr
	}
	return s.record, s.present, nil
}

func (s *memStore) Save(_ context.Context, record Record) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.record = record
	s.present = true
	return nil
}

func (s *memStore) Clear(context.Context) error {
	if s.clearErr != nil {
		return s.clearErr
	}
	s.record = Record{}
	s.present = false
	return nil
}

func writeAvatar(t *testing.T, path string, c color.Color) []byte {
	t.Helper()
	data := pngBytes(t, c)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time                 { return c.now }
func (c *testClock) Advance(duration time.Duration) { c.now = c.now.Add(duration) }

func newTestReconciler(t *testing.T, remote *fakeRemote, store *memStore, clock *testClock) (*Reconciler, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "avatar")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return NewReconciler(
		NewDirectorySource(dir), remote, store,
		WithClock(clock.Now), WithRemovalGrace(time.Minute),
	), dir
}

func TestReconcilerFirstUploadAndNoop(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	writeAvatar(t, filepath.Join(dir, "avatar.png"), color.RGBA{R: 255, A: 255})

	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionUploaded {
		t.Fatalf("action = %q, want uploaded", result.Action)
	}
	if len(remote.uploads) != 1 || len(remote.sets) != 1 || remote.sets[0] != "mxc://test/upload-1" {
		t.Fatalf("uploads = %d, sets = %v", len(remote.uploads), remote.sets)
	}
	if !store.present || store.record.Digest == "" || store.record.MXC != remote.current {
		t.Fatalf("record = %+v, present = %v", store.record, store.present)
	}

	result, err = reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionNone || len(remote.uploads) != 1 || len(remote.sets) != 1 {
		t.Fatalf("unchanged sync changed the profile: result = %+v, uploads = %d, sets = %v", result, len(remote.uploads), remote.sets)
	}
}

func TestReconcilerReplacedImageUploadsOnlyNewContent(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 10, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	firstDigest := store.record.Digest

	// Rewriting identical bytes must not upload again.
	writeAvatar(t, path, color.RGBA{R: 10, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(remote.uploads) != 1 {
		t.Fatalf("identical rewrite uploaded again: %d", len(remote.uploads))
	}

	writeAvatar(t, path, color.RGBA{G: 255, A: 255})
	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionUploaded || len(remote.uploads) != 2 {
		t.Fatalf("result = %+v, uploads = %d", result, len(remote.uploads))
	}
	if store.record.Digest == firstDigest || store.record.MXC != "mxc://test/upload-2" {
		t.Fatalf("record not replaced: %+v", store.record)
	}
}

func TestReconcilerRestoresOwnedAvatarAfterExternalChange(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	writeAvatar(t, filepath.Join(dir, "avatar.png"), color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	owned := store.record.MXC

	remote.current = "mxc://test/someone-else"
	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionRestored || len(remote.uploads) != 1 {
		t.Fatalf("result = %+v, uploads = %d", result, len(remote.uploads))
	}
	if remote.current != owned || store.record.MXC != owned {
		t.Fatalf("current = %q, record = %+v", remote.current, store.record)
	}
}

func TestReconcilerRemovalWaitsForGrace(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	result, err := reconciler.Sync(ctx)
	if err != nil || result.Action != ActionNone {
		t.Fatalf("first absence: result = %+v, err = %v", result, err)
	}
	if remote.current == "" || len(remote.sets) != 1 {
		t.Fatalf("avatar cleared immediately: current = %q, sets = %v", remote.current, remote.sets)
	}

	clock.Advance(30 * time.Second)
	if result, err = reconciler.Sync(ctx); err != nil || result.Action != ActionNone {
		t.Fatalf("before grace: result = %+v, err = %v", result, err)
	}
	if remote.current == "" {
		t.Fatal("avatar cleared before grace elapsed")
	}

	clock.Advance(30 * time.Second)
	result, err = reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionCleared || remote.current != "" || store.present {
		t.Fatalf("after grace: result = %+v, current = %q, present = %v", result, remote.current, store.present)
	}
	if len(remote.sets) != 2 || remote.sets[1] != "" {
		t.Fatalf("sets = %v, want clear", remote.sets)
	}
}

func TestReconcilerReplacementCancelsRemoval(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	writeAvatar(t, path, color.RGBA{R: 2, A: 255})
	if result, err := reconciler.Sync(ctx); err != nil || result.Action != ActionUploaded {
		t.Fatalf("replacement: result = %+v, err = %v", result, err)
	}
	if remote.current == "" {
		t.Fatal("replacement cleared the avatar")
	}
}

func TestReconcilerSnapshotClearsOwnedAvatarImmediately(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	result, err := reconciler.SyncSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionCleared || remote.current != "" || store.present {
		t.Fatalf("snapshot: result = %+v, current = %q, present = %v", result, remote.current, store.present)
	}
}

func TestReconcilerUnusableFileIsNotRemoval(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := os.WriteFile(path, []byte("still copying"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionNone || result.Warning == "" || remote.current == "" {
		t.Fatalf("result = %+v, current = %q", result, remote.current)
	}

	// An unusable file resets the removal grace too.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if result, err = reconciler.Sync(ctx); err != nil || result.Action != ActionNone {
		t.Fatalf("first absence after invalid file: result = %+v, err = %v", result, err)
	}
	if remote.current == "" {
		t.Fatal("avatar cleared without a fresh grace period")
	}
}

func TestReconcilerRemovalDoesNotClearExternalAvatar(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, dir := newTestReconciler(t, remote, store, clock)
	path := filepath.Join(dir, "avatar.png")
	writeAvatar(t, path, color.RGBA{R: 1, A: 255})
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	remote.current = "mxc://test/someone-else"
	if _, err := reconciler.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)

	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionReleased || remote.current != "mxc://test/someone-else" {
		t.Fatalf("result = %+v, current = %q", result, remote.current)
	}
	if store.present {
		t.Fatal("ownership record not forgotten")
	}
	if len(remote.sets) != 1 {
		t.Fatalf("server was modified: sets = %v", remote.sets)
	}
}

func TestReconcilerEmptyFolderWithoutOwnershipIsInert(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{current: "mxc://test/existing"}
	store := &memStore{}
	clock := &testClock{now: time.Unix(100, 0)}
	reconciler, _ := newTestReconciler(t, remote, store, clock)

	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionNone || remote.current != "mxc://test/existing" || len(remote.uploads) != 0 || len(remote.sets) != 0 {
		t.Fatalf("result = %+v, remote = %+v", result, remote)
	}
}

func TestReconcilerFailuresDoNotLoseOwnership(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(100, 0)}

	t.Run("upload failure", func(t *testing.T) {
		remote := &fakeRemote{uploadErr: errors.New("network down")}
		store := &memStore{}
		reconciler, dir := newTestReconciler(t, remote, store, clock)
		writeAvatar(t, filepath.Join(dir, "avatar.png"), color.RGBA{R: 1, A: 255})
		if _, err := reconciler.Sync(ctx); err == nil {
			t.Fatal("expected upload error")
		}
		if store.present || len(remote.sets) != 0 {
			t.Fatalf("state changed after failed upload: %+v, sets = %v", store, remote.sets)
		}
	})

	t.Run("set failure does not record ownership", func(t *testing.T) {
		remote := &fakeRemote{setErr: errors.New("server rejected")}
		store := &memStore{}
		reconciler, dir := newTestReconciler(t, remote, store, clock)
		writeAvatar(t, filepath.Join(dir, "avatar.png"), color.RGBA{R: 1, A: 255})
		if _, err := reconciler.Sync(ctx); err == nil {
			t.Fatal("expected set error")
		}
		if store.present || len(remote.uploads) != 1 {
			t.Fatalf("store = %+v, uploads = %d", store, len(remote.uploads))
		}
	})

	t.Run("current failure does nothing", func(t *testing.T) {
		remote := &fakeRemote{currentErr: errors.New("offline")}
		store := &memStore{}
		reconciler, dir := newTestReconciler(t, remote, store, clock)
		writeAvatar(t, filepath.Join(dir, "avatar.png"), color.RGBA{R: 1, A: 255})
		if _, err := reconciler.Sync(ctx); err == nil {
			t.Fatal("expected current error")
		}
		if len(remote.uploads) != 0 || len(remote.sets) != 0 || store.present {
			t.Fatalf("mutation after current failure: remote = %+v, store = %+v", remote, store)
		}
	})

	t.Run("clear failure retains ownership for retry", func(t *testing.T) {
		remote := &fakeRemote{}
		store := &memStore{}
		reconciler, dir := newTestReconciler(t, remote, store, clock)
		path := filepath.Join(dir, "avatar.png")
		writeAvatar(t, path, color.RGBA{R: 1, A: 255})
		if _, err := reconciler.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		clock.Advance(2 * time.Minute)
		remote.setErr = errors.New("offline")
		if _, err := reconciler.Sync(ctx); err == nil {
			t.Fatal("expected clear error")
		}
		if !store.present || remote.current == "" {
			t.Fatal("ownership or avatar changed after failed clear")
		}
		remote.setErr = nil
		result, err := reconciler.Sync(ctx)
		if err != nil || result.Action != ActionCleared || store.present || remote.current != "" {
			t.Fatalf("retry: result = %+v, err = %v, present = %v, current = %q", result, err, store.present, remote.current)
		}
	})
}

func TestRemovalGrace(t *testing.T) {
	if got := RemovalGrace(10 * time.Second); got != time.Minute {
		t.Fatalf("short interval grace = %v, want minute", got)
	}
	if got := RemovalGrace(2 * time.Minute); got != 4*time.Minute {
		t.Fatalf("long interval grace = %v, want 4m", got)
	}
}
