// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"testing"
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
	record  Record
	present bool
	loadErr error
	saveErr error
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

func TestReconcilerUploadsNoopAndRestores(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	data := pngBytes(t, color.RGBA{R: 1, A: 255})
	reconciler := NewReconciler(NewStaticSource("logo.png", data), remote, store)

	result, err := reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionUploaded || len(remote.uploads) != 1 || len(remote.sets) != 1 {
		t.Fatalf("first sync: result = %+v, uploads = %d, sets = %v", result, len(remote.uploads), remote.sets)
	}
	if store.record.Digest != imageDigest(data) || store.record.MXC != remote.current {
		t.Fatalf("record = %+v, current = %q", store.record, remote.current)
	}

	result, err = reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionNone || len(remote.uploads) != 1 || len(remote.sets) != 1 {
		t.Fatalf("unchanged sync: result = %+v, uploads = %d, sets = %v", result, len(remote.uploads), remote.sets)
	}

	owned := store.record.MXC
	remote.current = "mxc://test/someone-else"
	result, err = reconciler.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionRestored || len(remote.uploads) != 1 || remote.current != owned {
		t.Fatalf("restore: result = %+v, uploads = %d, current = %q", result, len(remote.uploads), remote.current)
	}
}

func TestReconcilerStaticLogoAcrossReleases(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	firstData := pngBytes(t, color.RGBA{R: 20, A: 255})
	secondData := pngBytes(t, color.RGBA{G: 20, A: 255})

	first := NewReconciler(NewStaticSource("logo.png", firstData), remote, store)
	if result, err := first.Sync(ctx); err != nil || result.Action != ActionUploaded {
		t.Fatalf("first release: result = %+v, err = %v", result, err)
	}

	// A new release with identical embedded bytes keeps the existing media.
	same := NewReconciler(NewStaticSource("logo.png", firstData), remote, store)
	if result, err := same.Sync(ctx); err != nil || result.Action != ActionNone {
		t.Fatalf("same logo release: result = %+v, err = %v", result, err)
	}
	if len(remote.uploads) != 1 {
		t.Fatalf("unchanged release uploaded again: %d", len(remote.uploads))
	}

	// A release with different bytes uploads and replaces the profile avatar.
	changed := NewReconciler(NewStaticSource("logo.png", secondData), remote, store)
	if result, err := changed.Sync(ctx); err != nil || result.Action != ActionUploaded {
		t.Fatalf("changed logo release: result = %+v, err = %v", result, err)
	}
	if len(remote.uploads) != 2 || store.record.Digest != imageDigest(secondData) || store.record.MXC != remote.current {
		t.Fatalf("uploads = %d, record = %+v, current = %q", len(remote.uploads), store.record, remote.current)
	}
}

func TestReconcilerInvalidStaticLogoKeepsAvatar(t *testing.T) {
	ctx := context.Background()
	remote := &fakeRemote{}
	store := &memStore{}
	valid := NewReconciler(NewStaticSource("logo.png", pngBytes(t, color.RGBA{R: 5, A: 255})), remote, store)
	if _, err := valid.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	owned := store.record

	invalid := NewReconciler(NewStaticSource("logo.png", nil), remote, store)
	result, err := invalid.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != ActionNone || result.Warning == "" {
		t.Fatalf("result = %+v, want warning without action", result)
	}
	if remote.current != owned.MXC || store.record != owned || len(remote.uploads) != 1 {
		t.Fatalf("invalid logo changed avatar: current = %q, record = %+v, uploads = %d", remote.current, store.record, len(remote.uploads))
	}
}

func TestReconcilerFailuresDoNotLoseOwnership(t *testing.T) {
	ctx := context.Background()
	newReconciler := func(remote *fakeRemote, store *memStore) *Reconciler {
		data := pngBytes(t, color.RGBA{R: 1, A: 255})
		return NewReconciler(NewStaticSource("logo.png", data), remote, store)
	}

	t.Run("upload failure", func(t *testing.T) {
		remote := &fakeRemote{uploadErr: errors.New("network down")}
		store := &memStore{}
		if _, err := newReconciler(remote, store).Sync(ctx); err == nil {
			t.Fatal("expected upload error")
		}
		if store.present || len(remote.sets) != 0 {
			t.Fatalf("state changed after failed upload: %+v, sets = %v", store, remote.sets)
		}
	})

	t.Run("set failure does not record ownership", func(t *testing.T) {
		remote := &fakeRemote{setErr: errors.New("server rejected")}
		store := &memStore{}
		if _, err := newReconciler(remote, store).Sync(ctx); err == nil {
			t.Fatal("expected set error")
		}
		if store.present || len(remote.uploads) != 1 {
			t.Fatalf("store = %+v, uploads = %d", store, len(remote.uploads))
		}
	})

	t.Run("current failure does nothing", func(t *testing.T) {
		remote := &fakeRemote{currentErr: errors.New("offline")}
		store := &memStore{}
		if _, err := newReconciler(remote, store).Sync(ctx); err == nil {
			t.Fatal("expected current error")
		}
		if len(remote.uploads) != 0 || len(remote.sets) != 0 || store.present {
			t.Fatalf("mutation after current failure: remote = %+v, store = %+v", remote, store)
		}
	})
}
