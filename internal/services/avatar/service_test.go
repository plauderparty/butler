// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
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

func TestServiceSyncsBuiltInLogoIndependentlyOfProfileMode(t *testing.T) {
	var mu sync.Mutex
	current := ""
	var uploads []string
	var uploadTypes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/profile/@butler:test/avatar_url":
			mu.Lock()
			value := current
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"avatar_url": value})
		case r.Method == http.MethodPut && r.URL.Path == "/_matrix/client/v3/profile/@butler:test/avatar_url":
			var body struct {
				AvatarURL string `json:"avatar_url"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			current = body.AvatarURL
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_matrix/media/v3/upload":
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			uploads = append(uploads, string(data))
			uploadTypes = append(uploadTypes, r.Header.Get("Content-Type"))
			index := len(uploads)
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"content_uri":"mxc://test/upload-%d"}`, index)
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
	ctx := context.Background()
	currentIs := func(want string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return current == want
		}
	}
	start := func(svc *Service) func() {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			svc.Run(runCtx)
			close(done)
		}()
		svc.Connected(runCtx)
		return func() {
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("avatar service did not stop")
			}
		}
	}

	first := servicePNG(t, color.RGBA{R: 30, A: 255})
	svc := New(fx.Bot, zerolog.Nop(), avatarreconciler.NewStaticSource("logo.png", first))
	stopFirst := start(svc)
	waitFor(t, currentIs("mxc://test/upload-1"))
	mu.Lock()
	if len(uploads) != 1 || uploads[0] != string(first) {
		mu.Unlock()
		t.Fatalf("first sync: current = %q, uploads = %d", current, len(uploads))
	}
	mu.Unlock()
	stopFirst()

	svc.syncOnce(ctx)
	mu.Lock()
	if len(uploads) != 1 {
		mu.Unlock()
		t.Fatalf("unchanged logo uploaded again: %d uploads", len(uploads))
	}
	mu.Unlock()

	second := servicePNG(t, color.RGBA{G: 30, A: 255})
	upgraded := New(fx.Bot, zerolog.Nop(), avatarreconciler.NewStaticSource("logo.png", second))
	stopUpgraded := start(upgraded)
	waitFor(t, currentIs("mxc://test/upload-2"))
	stopUpgraded()
	mu.Lock()
	defer mu.Unlock()
	if len(uploads) != 2 || uploads[1] != string(second) {
		t.Fatalf("upgrade sync: current = %q, uploads = %d", current, len(uploads))
	}
	if uploadTypes[0] != "image/png" || uploadTypes[1] != "image/png" {
		t.Fatalf("upload types = %v", uploadTypes)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

func servicePNG(t *testing.T, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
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
}
