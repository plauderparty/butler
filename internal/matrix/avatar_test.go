// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"maunium.net/go/mautrix"

	"github.com/plauderparty/butler/internal/avatar"

	_ "github.com/plauderparty/butler/migrations"
)

func TestMatrixAvatarRemote(t *testing.T) {
	var mu sync.Mutex
	var current = "mxc://test/current"
	var sets []string
	var uploadType string
	var uploadName string
	var uploadData []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/profile/@butler:test/avatar_url":
			_ = json.NewEncoder(w).Encode(map[string]string{"avatar_url": current})
		case r.Method == http.MethodPut && r.URL.Path == "/_matrix/client/v3/profile/@butler:test/avatar_url":
			var body struct {
				AvatarURL string `json:"avatar_url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode avatar PUT: %v", err)
			}
			mu.Lock()
			sets = append(sets, body.AvatarURL)
			current = body.AvatarURL
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_matrix/media/v3/upload":
			uploadType = r.Header.Get("Content-Type")
			uploadName = r.URL.Query().Get("filename")
			uploadData, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"content_uri":"mxc://test/uploaded"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cli, err := mautrix.NewClient(server.URL, "@butler:test", "token")
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{cli: cli}
	remote := matrixAvatarRemote{bot: b}
	ctx := context.Background()

	got, err := remote.Current(ctx)
	if err != nil || got != "mxc://test/current" {
		t.Fatalf("Current() = %q, %v", got, err)
	}
	img := avatar.Image{
		Name:        "portrait.png",
		ContentType: "image/png",
		Data:        []byte("validated image bytes"),
	}
	mxc, err := remote.Upload(ctx, img)
	if err != nil || mxc != "mxc://test/uploaded" {
		t.Fatalf("Upload() = %q, %v", mxc, err)
	}
	if uploadType != "image/png" || uploadName != "portrait.png" || string(uploadData) != string(img.Data) {
		t.Fatalf("upload type = %q, name = %q, data = %q", uploadType, uploadName, uploadData)
	}
	if err := remote.Set(ctx, mxc); err != nil {
		t.Fatal(err)
	}
	if err := remote.Set(ctx, ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sets) != 2 || sets[0] != mxc || sets[1] != "" || current != "" {
		t.Fatalf("sets = %v, current = %q", sets, current)
	}
}

func TestMatrixAvatarRemoteUnavailableWithoutClient(t *testing.T) {
	remote := matrixAvatarRemote{bot: &Bot{}}
	if _, err := remote.Current(context.Background()); err != avatar.ErrUnavailable {
		t.Fatalf("Current() error = %v, want ErrUnavailable", err)
	}
}

func TestPBAvatarStoreRoundTrip(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	store := pbAvatarStore{app: app}
	ctx := context.Background()
	if _, ok, err := store.Load(ctx); err != nil || ok {
		t.Fatalf("empty Load() = ok %v, err %v", ok, err)
	}
	want := avatar.Record{Digest: "abc", MXC: "mxc://test/avatar"}
	if err := store.Save(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.Load(ctx)
	if err != nil || !ok || got != want {
		t.Fatalf("Load() = %+v, ok %v, err %v", got, ok, err)
	}
	if err := store.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Clear(ctx); err != nil {
		t.Fatalf("second Clear() should be idempotent: %v", err)
	}
	if _, ok, err := store.Load(ctx); err != nil || ok {
		t.Fatalf("Load() after Clear() = ok %v, err %v", ok, err)
	}
}
