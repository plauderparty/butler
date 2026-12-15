// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	_ "github.com/plauderparty/butler/migrations"
)

func TestPocketBaseStoreEncryptsAndComparesRevision(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("test app: %v", err)
	}
	t.Cleanup(app.Cleanup)

	key := []byte("01234567890123456789012345678901")
	store, err := NewPocketBaseStore(app, key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := store.Load(ctx); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("empty load error = %v", err)
	}
	cred := Credential{
		Homeserver:   "https://matrix.example.org",
		UserID:       "@butler:example.org",
		DeviceID:     "BUTLER",
		Method:       MethodOAuth,
		AccessToken:  "secret-access-token",
		RefreshToken: "secret-refresh-token",
		RefreshKind:  RefreshOAuth,
		OAuth: OAuthRegistration{
			ClientID:     "client",
			ClientSecret: "client-secret",
			TokenURL:     "https://matrix.example.org/oauth/token",
			TokenAuth:    "client_secret_basic",
		},
		ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
	rec, err := store.SaveLogin(ctx, cred)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Revision != 1 {
		t.Fatalf("revision = %d, want 1", rec.Revision)
	}
	stored, err := app.FindRecordById("matrix_auth", "matrixauth00001")
	if err != nil {
		t.Fatal(err)
	}
	payload := stored.GetString("payload")
	for _, secret := range []string{"secret-access-token", "secret-refresh-token", "client-secret"} {
		if payload == secret || containsString(payload, secret) {
			t.Fatalf("ciphertext contains plaintext %q", secret)
		}
	}

	// A different key cannot open the record and never yields partial data.
	other, _ := NewPocketBaseStore(app, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	if _, err := other.Load(ctx); !errors.Is(err, ErrCredentialDecrypt) {
		t.Fatalf("wrong-key load error = %v", err)
	}

	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Credential.RefreshToken != cred.RefreshToken || loaded.Credential.OAuth.ClientSecret != cred.OAuth.ClientSecret {
		t.Fatalf("round trip lost secrets: %+v", loaded.Credential)
	}

	// A stale refresh writer must not overwrite a newer login.
	updated := loaded.Credential
	updated.AccessToken = "new-access"
	next, err := store.Update(ctx, 1, updated)
	if err != nil {
		t.Fatal(err)
	}
	if next.Revision != 2 {
		t.Fatalf("revision = %d, want 2", next.Revision)
	}
	stale := loaded.Credential
	stale.AccessToken = "stale-refresh-result"
	if _, err := store.Update(ctx, 1, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update error = %v, want ErrConflict", err)
	}
	after, _ := store.Load(ctx)
	if after.Credential.AccessToken != "new-access" {
		t.Fatal("stale refresh overwrote a newer credential")
	}

	// Re-login may replace tokens but not the E2EE identity.
	mismatch := updated
	mismatch.DeviceID = "OTHER"
	if _, err := store.SaveLogin(ctx, mismatch); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("identity mismatch error = %v", err)
	}
	relogin := updated
	relogin.AccessToken = "interactive-login"
	relogin.RefreshToken = "interactive-refresh"
	if _, err := store.SaveLogin(ctx, relogin); err != nil {
		t.Fatal(err)
	}
	final, _ := store.Load(ctx)
	if final.Credential.AccessToken != "interactive-login" || final.Revision != 3 {
		t.Fatalf("re-login result = %+v rev=%d", final.Credential, final.Revision)
	}
}

func containsString(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
