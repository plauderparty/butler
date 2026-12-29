// SPDX-License-Identifier: GPL-3.0-or-later

package appservice_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/plauderparty/butler/internal/appservice"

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
