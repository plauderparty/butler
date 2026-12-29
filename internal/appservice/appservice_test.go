// SPDX-License-Identifier: GPL-3.0-or-later

package appservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/pbutil"

	_ "github.com/plauderparty/butler/migrations"
)

func TestParseListen(t *testing.T) {
	unixSpec, err := appservice.ParseListen("unix:///appservice/butler.sock")
	if err != nil {
		t.Fatal(err)
	}
	if unixSpec.Network != "unix" || unixSpec.UnixPath != "/appservice/butler.sock" || unixSpec.URL != "unix:///appservice/butler.sock" {
		t.Fatalf("unix spec = %+v", unixSpec)
	}
	httpSpec, err := appservice.ParseListen("http://0.0.0.0:29318")
	if err != nil {
		t.Fatal(err)
	}
	if httpSpec.Network != "tcp" || httpSpec.Address != "0.0.0.0:29318" || httpSpec.URL != "http://0.0.0.0:29318" {
		t.Fatalf("http spec = %+v", httpSpec)
	}
	if _, err := appservice.ParseListen("https://0.0.0.0:29318"); err == nil {
		t.Fatal("https listener must be rejected")
	}
	if _, err := appservice.ParseListen("unix://relative.sock"); err == nil {
		t.Fatal("relative unix socket must be rejected")
	}
}

func TestWriteRegistrationPreservesTokensAndValidatesIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registration.yaml")
	opts := appservice.GenerateOptions{
		Path:      path,
		ID:        "butler",
		BotUserID: "@butler:example.org",
		URL:       "unix:///appservice/butler.sock",
	}
	first, err := appservice.WriteRegistration(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.AppToken == "" || first.ServerToken == "" {
		t.Fatal("generated tokens are empty")
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("registration mode = %o, want 600", info.Mode().Perm())
	}

	opts.BotUserID = "@concierge:example.org"
	second, err := appservice.WriteRegistration(opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.AppToken != first.AppToken || second.ServerToken != first.ServerToken {
		t.Fatal("regenerating the registration must preserve tokens")
	}
	if second.SenderLocalpart != "concierge" {
		t.Fatalf("sender localpart = %q", second.SenderLocalpart)
	}
	loaded, err := appservice.LoadRegistration(path, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Namespaces.UserIDs[0].Regex != `^@concierge:example\.org$` {
		t.Fatalf("namespace regex = %q", loaded.Namespaces.UserIDs[0].Regex)
	}
	if !loaded.MSC4190 {
		t.Fatal("generated registration must enable io.element.msc4190 device management")
	}
	if _, err := appservice.LoadRegistration(path, "other.example.org"); err == nil {
		t.Fatal("mismatched bot identity must be rejected")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	withoutDeviceManagement := bytes.Replace(raw, []byte("io.element.msc4190: true\n"), nil, 1)
	if bytes.Equal(withoutDeviceManagement, raw) {
		t.Fatalf("generated registration is missing io.element.msc4190: true:\n%s", raw)
	}
	if err := os.WriteFile(path, withoutDeviceManagement, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := appservice.LoadRegistration(path, "example.org"); err == nil {
		t.Fatal("registration without io.element.msc4190 must be rejected")
	}
}

func TestWriteRegistrationModes(t *testing.T) {
	dir := t.TempDir()
	for _, mode := range []os.FileMode{0, 0o640} {
		path := filepath.Join(dir, fmt.Sprintf("registration-%o.yaml", mode))
		if _, err := appservice.WriteRegistration(appservice.GenerateOptions{
			Path:      path,
			ID:        "butler",
			BotUserID: "@butler:example.org",
			URL:       "http://butler:2938",
			Mode:      mode,
		}); err != nil {
			t.Fatalf("WriteRegistration(mode %o): %v", mode, err)
		}
		want := mode
		if want == 0 {
			want = 0o600
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("mode %o file permissions = %o, want %o", mode, got, want)
		}
	}
	if _, err := appservice.WriteRegistration(appservice.GenerateOptions{
		Path:      filepath.Join(dir, "unsafe.yaml"),
		ID:        "butler",
		BotUserID: "@butler:example.org",
		URL:       "http://butler:2938",
		Mode:      0o644,
	}); err == nil {
		t.Fatal("world-readable registration must be rejected")
	}
}

func TestServiceLoginDeviceUsesAppserviceToken(t *testing.T) {
	var requests atomic.Int32
	var expectedToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/_matrix/client/v3/login" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+expectedToken {
			t.Errorf("Authorization = %q, want as_token", got)
		}
		if got := r.URL.Query().Get("user_id"); got != "@butler:test" {
			t.Errorf("user_id query = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["type"] != "m.login.application_service" {
			t.Errorf("login type = %v", body["type"])
		}
		if body["device_id"] != "BUTLER" {
			t.Errorf("device_id = %v", body["device_id"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"@butler:test","device_id":"BUTLER","access_token":"device-token"}`))
	}))
	defer server.Close()

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	mdb, err := pbutil.Open(app.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mdb.Close() })

	dir := t.TempDir()
	path := filepath.Join(dir, "registration.yaml")
	if _, err := appservice.WriteRegistration(appservice.GenerateOptions{
		Path: path, ID: "butler", BotUserID: "@butler:test",
		URL: "unix://" + filepath.Join(dir, "as.sock"),
	}); err != nil {
		t.Fatal(err)
	}
	svc, err := appservice.NewService(appservice.Config{
		RegistrationPath: path,
		HomeserverURL:    server.URL,
		ServerName:       "test",
		SocketMode:       0o600,
	}, mdb.Database(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()

	expectedToken = svc.Registration().AppToken
	cli := svc.NewClient(5 * time.Second)
	if cli.AccessToken != svc.Registration().AppToken {
		t.Fatal("new client must start with the as_token")
	}
	cli.AccessToken = "rejected-device-token"
	if err := svc.LoginDevice(ctx, cli, "BUTLER", "Butler"); err != nil {
		t.Fatal(err)
	}
	if cli.AccessToken != "device-token" || cli.DeviceID != "BUTLER" {
		t.Fatalf("credentials after relogin: token=%q device=%q", cli.AccessToken, cli.DeviceID)
	}
	if requests.Load() != 1 {
		t.Fatalf("login requests = %d, want 1", requests.Load())
	}
	if !svc.Status().ListenerReady {
		t.Fatal("appservice listener should be ready")
	}
}
