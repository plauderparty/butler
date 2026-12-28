// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"maunium.net/go/mautrix"

	avatarreconciler "github.com/plauderparty/butler/internal/avatar"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestRemoteCurrentUploadSet(t *testing.T) {
	var mu sync.Mutex
	current := "mxc://test/current"
	var sets []string
	var uploadType, uploadName string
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
			_ = json.NewDecoder(r.Body).Decode(&body)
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
	fx := testsupport.NewBot(t)
	fx.Bot.AttachClientForTest(cli)
	rem := remote{bot: fx.Bot}
	ctx := context.Background()
	got, err := rem.Current(ctx)
	if err != nil || got != current {
		t.Fatalf("Current = %q, %v", got, err)
	}
	img := avatarreconciler.Image{Name: "portrait.png", ContentType: "image/png", Data: []byte("bytes")}
	mxc, err := rem.Upload(ctx, img)
	if err != nil || mxc != "mxc://test/uploaded" {
		t.Fatalf("Upload = %q, %v", mxc, err)
	}
	if uploadType != "image/png" || uploadName != "portrait.png" || string(uploadData) != "bytes" {
		t.Fatalf("upload metadata = %q %q %q", uploadType, uploadName, uploadData)
	}
	if err := rem.Set(ctx, mxc); err != nil {
		t.Fatal(err)
	}
	if err := rem.Set(ctx, ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sets) != 2 || sets[0] != mxc || sets[1] != "" {
		t.Fatalf("sets = %v", sets)
	}
}

func TestPBStoreRoundTrip(t *testing.T) {
	fx := testsupport.NewBot(t)
	store := pbStore{app: fx.App}
	ctx := context.Background()
	want := avatarreconciler.Record{Digest: "abc", MXC: "mxc://test/avatar"}
	if err := store.Save(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.Load(ctx)
	if err != nil || !ok || got != want {
		t.Fatalf("Load = %+v ok=%v err=%v", got, ok, err)
	}
	if err := store.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Load(ctx); ok {
		t.Fatal("record survived clear")
	}
}
