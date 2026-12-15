// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type memStore struct {
	mu    sync.Mutex
	rec   *Record
	now   func() time.Time
	loads int
}

func (s *memStore) Load(context.Context) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	if s.rec == nil {
		return nil, ErrNotSignedIn
	}
	cp := *s.rec
	cp.Credential = cloneCredential(cp.Credential)
	return &cp, nil
}

func cloneCredential(c Credential) Credential {
	return c
}

func (s *memStore) SaveLogin(ctx context.Context, cred Credential) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && !s.rec.Credential.SameIdentity(cred) {
		return nil, ErrIdentityMismatch
	}
	rev := int64(1)
	if s.rec != nil {
		rev = s.rec.Revision + 1
	}
	s.rec = &Record{Credential: cloneCredential(cred), Revision: rev}
	cp := *s.rec
	return &cp, nil
}

func (s *memStore) Update(_ context.Context, expected int64, cred Credential) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec == nil || s.rec.Revision != expected {
		return nil, ErrConflict
	}
	if !s.rec.Credential.SameIdentity(cred) {
		return nil, ErrIdentityMismatch
	}
	s.rec = &Record{Credential: cloneCredential(cred), Revision: expected + 1}
	cp := *s.rec
	return &cp, nil
}

type testPrompt struct {
	mu       sync.Mutex
	output   strings.Builder
	secret   string
	printed  chan string
	choiceID string
}

func newTestPrompt() *testPrompt {
	return &testPrompt{printed: make(chan string, 32), choiceID: "password"}
}

func (p *testPrompt) Choose(_ context.Context, _ string, choices []Choice) (string, error) {
	if p.choiceID != "" {
		return p.choiceID, nil
	}
	return choices[0].ID, nil
}

func (p *testPrompt) ReadSecret(context.Context, string) (string, error) { return p.secret, nil }

func (p *testPrompt) ReadLine(context.Context, string) (string, error) { return "", io.EOF }

func (p *testPrompt) Printf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	p.mu.Lock()
	p.output.WriteString(text)
	p.mu.Unlock()
	select {
	case p.printed <- text:
	default:
	}
}

var urlPattern = regexp.MustCompile(`https?://[^\s]+`)

func (p *testPrompt) waitURL(t *testing.T) string {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case text := <-p.printed:
			if found := urlPattern.FindString(text); found != "" {
				return strings.TrimRight(found, ".,)")
			}
		case <-deadline:
			t.Fatal("browser URL was not printed")
		}
	}
}

type fakeHomeserver struct {
	server *httptest.Server
	mu     sync.Mutex

	user        string
	device      string
	refresh     string
	accessN     int
	refreshN    int
	accessSeen  []string
	oauthSecret string
	pkce        string
	loginToken  string
	failRefresh bool
}

func newFakeHomeserver(t *testing.T) *fakeHomeserver {
	t.Helper()
	f := &fakeHomeserver{
		user:       "@butler:test",
		device:     "BUTLER",
		refresh:    "refresh-1",
		loginToken: "sso-token-1",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/_matrix/client/v3/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, map[string]any{"flows": []map[string]any{
				{"type": "m.login.password"}, {"type": "m.login.sso"},
			}})
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		typ, _ := req["type"].(string)
		switch typ {
		case "m.login.password":
			if req["password"] != "secret" {
				writeMatrixError(w, 403, "M_FORBIDDEN", "bad password")
				return
			}
		case "m.login.token":
			if req["token"] != f.loginToken {
				writeMatrixError(w, 403, "M_FORBIDDEN", "bad token")
				return
			}
		default:
			writeMatrixError(w, 400, "M_UNRECOGNIZED", "unsupported login")
			return
		}
		device, _ := req["device_id"].(string)
		writeJSON(w, map[string]any{
			"user_id":       f.user,
			"device_id":     device,
			"access_token":  "access-1",
			"refresh_token": f.refresh,
			"expires_in_ms": 3600000,
		})
	})
	mux.HandleFunc("/_matrix/client/v3/account/whoami", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			writeMatrixError(w, 401, "M_MISSING_TOKEN", "missing")
			return
		}
		writeJSON(w, map[string]any{"user_id": f.user, "device_id": f.device})
	})
	mux.HandleFunc("/_matrix/client/v3/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.refreshN++
		if f.failRefresh || req.RefreshToken != f.refresh {
			writeMatrixError(w, 401, "M_UNKNOWN_TOKEN", "invalid refresh token")
			return
		}
		f.refresh = fmt.Sprintf("refresh-%d", f.refreshN+1)
		f.accessN++
		writeJSON(w, map[string]any{
			"access_token":  fmt.Sprintf("access-%d", f.accessN+1),
			"refresh_token": f.refresh,
			"expires_in_ms": 3600000,
		})
	})
	mux.HandleFunc("/_matrix/client/v3/login/sso/redirect", func(w http.ResponseWriter, r *http.Request) {
		redirect := r.URL.Query().Get("redirectUrl")
		http.Redirect(w, r, "https://idp.example/authorize?redirect_uri="+url.QueryEscape(redirect), http.StatusFound)
	})
	mux.HandleFunc("/_matrix/client/v1/auth_metadata", func(w http.ResponseWriter, r *http.Request) {
		base := f.server.URL
		writeJSON(w, map[string]any{
			"issuer":                           base,
			"authorization_endpoint":           base + "/oauth/authorize",
			"registration_endpoint":            base + "/oauth/register",
			"token_endpoint":                   base + "/oauth/token",
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		var req oauthRegistrationRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ApplicationType != "native" || len(req.RedirectURIs) != 1 {
			writeMatrixError(w, 400, "invalid_client_metadata", "bad registration")
			return
		}
		writeJSON(w, map[string]any{
			"client_id":                  "butler-client",
			"token_endpoint_auth_method": "none",
		})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("code") != "oauth-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.pkce {
				writeMatrixError(w, 400, "invalid_grant", "bad code or verifier")
				return
			}
			writeJSON(w, map[string]any{
				"access_token":  "oauth-access-1",
				"refresh_token": "oauth-refresh-1",
				"expires_in":    3600,
			})
		case "refresh_token":
			if r.PostForm.Get("refresh_token") != "oauth-refresh-1" {
				writeMatrixError(w, 400, "invalid_grant", "bad refresh token")
				return
			}
			writeJSON(w, map[string]any{
				"access_token":  "oauth-access-2",
				"refresh_token": "oauth-refresh-2",
				"expires_in":    3600,
			})
		default:
			writeMatrixError(w, 400, "unsupported_grant_type", "unsupported")
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func writeMatrixError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	writeJSON(w, map[string]any{"errcode": code, "error": message})
}

func testAPI(t *testing.T, server *fakeHomeserver) *API {
	t.Helper()
	api, err := NewAPI(server.server.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func browserConfig(t *testing.T, server *fakeHomeserver, method string) LoginConfig {
	t.Helper()
	port := freePort(t)
	return LoginConfig{
		HomeserverURL: server.server.URL,
		UserID:        server.user,
		DeviceID:      server.device,
		DeviceName:    "Butler",
		CallbackBind:  fmt.Sprintf("127.0.0.1:%d", port),
		RedirectURL:   fmt.Sprintf("http://127.0.0.1:%d/callback", port),
		Method:        method,
	}
}

func TestPasswordLoginAndAutomaticRefresh(t *testing.T) {
	srv := newFakeHomeserver(t)
	store := &memStore{}
	prompt := newTestPrompt()
	prompt.secret = "secret"
	service, err := NewLoginService(LoginConfig{
		HomeserverURL: srv.server.URL,
		UserID:        srv.user,
		DeviceID:      srv.device,
		DeviceName:    "Butler",
		Method:        "password",
	}, testAPI(t, srv), store, prompt)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := service.Run(context.Background())
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if cred.Method != MethodPassword || cred.RefreshKind != RefreshMatrix || cred.RefreshToken != "refresh-1" {
		t.Fatalf("unexpected credential: %+v", cred)
	}

	manager := NewManager(store, testAPI(t, srv), Identity{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
	}, zerolog.Nop())
	now := cred.ExpiresAt.Add(-10 * time.Second)
	manager.now = func() time.Time { return now }
	if _, err := manager.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	token, err := manager.AccessToken(context.Background())
	if err != nil {
		t.Fatalf("access token: %v", err)
	}
	if token != "access-2" {
		t.Fatalf("token = %q, want refreshed access-2", token)
	}
	rec, _ := store.Load(context.Background())
	if rec.Credential.RefreshToken != "refresh-2" || rec.Revision != 2 {
		t.Fatalf("rotated refresh token not persisted: %+v", rec)
	}
	if got := manager.Status(); got.State != StateReady || !got.Refreshable || got.LastRefresh.IsZero() {
		t.Fatalf("status = %+v", got)
	}
}

func TestConcurrentRefreshUsesOneRotatingToken(t *testing.T) {
	srv := newFakeHomeserver(t)
	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
		Method: MethodPassword, AccessToken: "access-1", RefreshToken: "refresh-1",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(-time.Minute),
	})
	manager := NewManager(store, testAPI(t, srv), Identity{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
	}, zerolog.Nop())
	if _, err := manager.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	const callers = 12
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := manager.AccessToken(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if token != "access-2" {
				errs <- fmt.Errorf("token = %q", token)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	srv.mu.Lock()
	refreshes := srv.refreshN
	srv.mu.Unlock()
	if refreshes != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshes)
	}
}

func TestRejectedRefreshRequiresLogin(t *testing.T) {
	srv := newFakeHomeserver(t)
	srv.failRefresh = true
	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
		Method: MethodPassword, AccessToken: "access-1", RefreshToken: "bad",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(-time.Minute),
	})
	manager := NewManager(store, testAPI(t, srv), Identity{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
	}, zerolog.Nop())
	_, _ = manager.Reload(context.Background())
	if _, err := manager.AccessToken(context.Background()); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("error = %v, want ErrReauthRequired", err)
	}
	if got := manager.Status().State; got != StateReauthRequired {
		t.Fatalf("state = %q", got)
	}
	// A new interactive login clears the terminal state without a restart.
	if _, err := store.SaveLogin(context.Background(), Credential{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
		Method: MethodPassword, AccessToken: "access-9", RefreshToken: "refresh-new",
		RefreshKind: RefreshMatrix,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if token, err := manager.AccessToken(context.Background()); err != nil || token != "access-9" {
		t.Fatalf("after re-login token=%q err=%v", token, err)
	}
}

func TestSSOLoginWithLoopbackCallback(t *testing.T) {
	srv := newFakeHomeserver(t)
	store := &memStore{}
	prompt := newTestPrompt()
	cfg := browserConfig(t, srv, "sso")
	service, err := NewLoginService(cfg, testAPI(t, srv), store, prompt)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var cred Credential
	go func() {
		var err error
		cred, err = service.Run(context.Background())
		done <- err
	}()
	authURL := prompt.waitURL(t)
	u, _ := url.Parse(authURL)
	redirect, _ := url.Parse(u.Query().Get("redirect_uri"))
	state := redirect.Query().Get("state")
	callback := *redirect
	q := callback.Query()
	q.Set("loginToken", srv.loginToken)
	callback.RawQuery = q.Encode()
	resp, err := http.Get(callback.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err := <-done; err != nil {
		t.Fatalf("SSO login: %v", err)
	}
	if cred.Method != MethodSSO || cred.RefreshKind != RefreshMatrix || cred.DeviceID != srv.device {
		t.Fatalf("unexpected credential: %+v", cred)
	}
	if state == "" {
		t.Fatal("SSO state was not included in the redirect URL")
	}
}

func TestOAuthLoginPKCEAndRefresh(t *testing.T) {
	srv := newFakeHomeserver(t)
	store := &memStore{}
	prompt := newTestPrompt()
	cfg := browserConfig(t, srv, "oauth")
	service, err := NewLoginService(cfg, testAPI(t, srv), store, prompt)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var cred Credential
	go func() {
		var err error
		cred, err = service.Run(context.Background())
		done <- err
	}()
	authURL := prompt.waitURL(t)
	u, _ := url.Parse(authURL)
	srv.mu.Lock()
	srv.pkce = u.Query().Get("code_challenge")
	srv.mu.Unlock()
	if u.Query().Get("code_challenge_method") != "S256" || !strings.Contains(u.Query().Get("scope"), "urn:matrix:client:device:BUTLER") {
		t.Fatalf("authorization URL missing PKCE or device scope: %s", authURL)
	}
	redirect, _ := url.Parse(u.Query().Get("redirect_uri"))
	callback := *redirect
	q := callback.Query()
	q.Set("state", u.Query().Get("state"))
	q.Set("code", "oauth-code")
	callback.RawQuery = q.Encode()
	resp, err := http.Get(callback.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err := <-done; err != nil {
		t.Fatalf("OAuth login: %v", err)
	}
	if cred.Method != MethodOAuth || cred.RefreshKind != RefreshOAuth || cred.OAuth.ClientID != "butler-client" {
		t.Fatalf("unexpected credential: %+v", cred)
	}
	if cred.OAuth.TokenURL != srv.server.URL+"/oauth/token" {
		t.Fatalf("token URL = %q", cred.OAuth.TokenURL)
	}
	manager := NewManager(store, testAPI(t, srv), Identity{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
	}, zerolog.Nop())
	manager.now = func() time.Time { return cred.ExpiresAt.Add(-time.Second) }
	_, _ = manager.Reload(context.Background())
	token, err := manager.AccessToken(context.Background())
	if err != nil || token != "oauth-access-2" {
		t.Fatalf("oauth refresh token=%q err=%v", token, err)
	}
	rec, _ := store.Load(context.Background())
	if rec.Credential.RefreshToken != "oauth-refresh-2" {
		t.Fatalf("rotated OAuth refresh token not saved: %+v", rec.Credential)
	}
}

func TestLoginRejectsWrongDeviceWithoutReplacingSession(t *testing.T) {
	srv := newFakeHomeserver(t)
	srv.device = "OTHER"
	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: "BUTLER",
		Method: MethodPassword, AccessToken: "old", RefreshToken: "old-refresh", RefreshKind: RefreshMatrix,
	})
	prompt := newTestPrompt()
	prompt.secret = "secret"
	service, err := NewLoginService(LoginConfig{
		HomeserverURL: srv.server.URL, UserID: srv.user, DeviceID: "BUTLER", Method: "password",
	}, testAPI(t, srv), store, prompt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Run(context.Background()); err == nil {
		t.Fatal("expected device mismatch to fail")
	}
	rec, _ := store.Load(context.Background())
	if rec.Credential.AccessToken != "old" {
		t.Fatal("failed login replaced the saved session")
	}
}

func TestTransportRefreshesAndReplaysJSONRequest(t *testing.T) {
	srv := newFakeHomeserver(t)
	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
		Method: MethodPassword, AccessToken: "expired", RefreshToken: "refresh-1",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(time.Minute),
	})
	manager := NewManager(store, testAPI(t, srv), Identity{
		Homeserver: srv.server.URL, UserID: srv.user, DeviceID: srv.device,
	}, zerolog.Nop())
	_, _ = manager.Reload(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access-2" {
			writeMatrixError(w, 401, "M_UNKNOWN_TOKEN", "expired")
			return
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"hello":"world"}` {
			writeMatrixError(w, 400, "M_BAD_JSON", "body was not replayed")
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	}))
	defer server.Close()
	client := NewHTTPClient(&http.Client{Timeout: 5 * time.Second}, manager)
	req, _ := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{"hello":"world"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

type pastePrompt struct {
	*testPrompt
	lines chan string
}

func (p *pastePrompt) ReadLine(ctx context.Context, _ string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line := <-p.lines:
		return line, nil
	}
}

func TestSSOLoginPasteFallbackWhenCallbackCannotListen(t *testing.T) {
	srv := newFakeHomeserver(t)
	cfg := browserConfig(t, srv, "sso")
	occupied, err := net.Listen("tcp", cfg.CallbackBind)
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	base := newTestPrompt()
	prompt := &pastePrompt{testPrompt: base, lines: make(chan string, 1)}
	store := &memStore{}
	service, err := NewLoginService(cfg, testAPI(t, srv), store, prompt)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.Run(context.Background())
		done <- err
	}()
	authURL := base.waitURL(t)
	u, _ := url.Parse(authURL)
	redirect, _ := url.Parse(u.Query().Get("redirect_uri"))
	q := redirect.Query()
	q.Set("loginToken", srv.loginToken)
	redirect.RawQuery = q.Encode()
	prompt.lines <- redirect.String()
	if err := <-done; err != nil {
		t.Fatalf("paste login: %v", err)
	}
	rec, err := store.Load(context.Background())
	if err != nil || rec.Credential.Method != MethodSSO {
		t.Fatalf("stored credential = %+v, err = %v", rec, err)
	}
}

func TestInteractiveLoginSupersedesInFlightRefresh(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/refresh" {
			http.NotFound(w, r)
			return
		}
		close(started)
		<-release
		writeJSON(w, map[string]any{
			"access_token":  "rotated-access",
			"refresh_token": "rotated-refresh",
			"expires_in_ms": 3600000,
		})
	}))
	defer server.Close()

	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: server.URL, UserID: "@butler:test", DeviceID: "BUTLER",
		Method: MethodPassword, AccessToken: "old-access", RefreshToken: "old-refresh",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(-time.Minute),
	})
	api, err := NewAPI(server.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(store, api, Identity{
		Homeserver: server.URL, UserID: "@butler:test", DeviceID: "BUTLER",
	}, zerolog.Nop())
	_, _ = manager.Reload(context.Background())
	result := make(chan string, 1)
	errs := make(chan error, 1)
	go func() {
		token, err := manager.Refresh(context.Background(), "old-access")
		if err != nil {
			errs <- err
			return
		}
		result <- token
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("refresh did not start")
	}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: server.URL, UserID: "@butler:test", DeviceID: "BUTLER",
		Method: MethodPassword, AccessToken: "login-access", RefreshToken: "login-refresh",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(time.Hour),
	})
	if _, err := manager.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-errs:
		t.Fatal(err)
	case token := <-result:
		if token != "login-access" {
			t.Fatalf("token = %q, want new interactive login", token)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("refresh did not finish")
	}
	rec, _ := store.Load(context.Background())
	if rec.Credential.AccessToken != "login-access" || rec.Credential.RefreshToken != "login-refresh" {
		t.Fatalf("rotated refresh overwrote interactive login: %+v", rec.Credential)
	}
}

func TestTransientRefreshFailureDoesNotRequireLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"errcode": "M_UNKNOWN", "error": "temporarily unavailable"})
	}))
	defer server.Close()
	store := &memStore{}
	_, _ = store.SaveLogin(context.Background(), Credential{
		Homeserver: server.URL, UserID: "@butler:test", DeviceID: "BUTLER",
		Method: MethodPassword, AccessToken: "access", RefreshToken: "refresh",
		RefreshKind: RefreshMatrix, ExpiresAt: time.Now().Add(-time.Minute),
	})
	api, err := NewAPI(server.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(store, api, Identity{
		Homeserver: server.URL, UserID: "@butler:test", DeviceID: "BUTLER",
	}, zerolog.Nop())
	_, _ = manager.Reload(context.Background())
	_, err = manager.AccessToken(context.Background())
	if err == nil {
		t.Fatal("expected refresh error")
	}
	if AuthRequired(err) {
		t.Fatalf("transient failure incorrectly requires login: %v", err)
	}
	if !Deferred(err) {
		t.Fatalf("transient failure should pause authenticated work: %v", err)
	}
	if got := manager.Status().State; got != StateError {
		t.Fatalf("state = %q, want error", got)
	}
}
