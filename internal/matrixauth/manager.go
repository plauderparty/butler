// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// State is the operational authentication state shown in superuser health.
type State string

const (
	StateSignedOut      State = "signed_out"
	StateReady          State = "ready"
	StateRefreshing     State = "refreshing"
	StateError          State = "error"
	StateReauthRequired State = "reauth_required"
)

// Status is safe to expose in superuser-only diagnostics. It never includes a
// token, refresh token or client secret.
type Status struct {
	State       State      `json:"state"`
	SignedIn    bool       `json:"signed_in"`
	Method      AuthMethod `json:"method,omitempty"`
	Refreshable bool       `json:"refreshable"`
	ExpiresAt   time.Time  `json:"expires_at,omitempty"`
	LastRefresh time.Time  `json:"last_refresh,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	Revision    int64      `json:"revision,omitempty"`
}

const refreshLead = 60 * time.Second

// leadFor avoids refreshing continuously when a server issues very
// short-lived access tokens. Long-lived tokens still renew a minute early.
func leadFor(cred Credential) time.Duration {
	if cred.UpdatedAt.IsZero() || !cred.ExpiresAt.After(cred.UpdatedAt) {
		return refreshLead
	}
	lifetime := cred.ExpiresAt.Sub(cred.UpdatedAt)
	if lifetime < 5*refreshLead {
		return max(2*time.Second, lifetime/5)
	}
	return refreshLead
}

// Manager owns the active credential, serializes refreshes and watches the
// store for a new interactive login. All tokens used by the Matrix client come
// from this object.
type Manager struct {
	store  Store
	api    *API
	expect Identity
	log    zerolog.Logger
	now    func() time.Time

	mu          sync.RWMutex
	rec         *Record
	state       State
	lastErr     string
	lastRefresh time.Time
	change      chan struct{}
	retryAt     time.Time
	retryDelay  time.Duration

	refreshMu sync.Mutex
}

func NewManager(store Store, api *API, expect Identity, log zerolog.Logger) *Manager {
	return &Manager{
		store:  store,
		api:    api,
		expect: expect,
		log:    log.With().Str("component", "matrix-auth").Logger(),
		now:    time.Now,
		state:  StateSignedOut,
		change: make(chan struct{}),
	}
}

func sameIdentity(a, b Identity) bool {
	return a.Homeserver == b.Homeserver && a.UserID == b.UserID && a.DeviceID == b.DeviceID
}

// Changed returns a channel that is closed the next time the active session or
// its operational state changes.
func (m *Manager) Changed() <-chan struct{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.change
}

func (m *Manager) broadcastLocked() {
	close(m.change)
	m.change = make(chan struct{})
}

// Reload reads the store and adopts a new session revision. It is safe to call
// while the bot is running; a login command in another process writes the same
// store.
func (m *Manager) Reload(ctx context.Context) (bool, error) {
	rec, err := m.store.Load(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if errors.Is(err, ErrNotSignedIn) {
		if m.rec == nil && m.state == StateSignedOut {
			return false, nil
		}
		m.rec = nil
		m.state = StateSignedOut
		m.lastErr = ""
		m.broadcastLocked()
		return true, nil
	}
	if err != nil {
		m.lastErr = err.Error()
		if m.state != StateReauthRequired {
			m.state = StateError
		}
		m.broadcastLocked()
		return false, err
	}
	if !sameIdentity(rec.Credential.Identity(), m.expect) {
		err := fmt.Errorf("%w: stored session is %s on device %s for %s, configured bot is %s on device %s for %s",
			ErrIdentityMismatch,
			rec.Credential.UserID, rec.Credential.DeviceID, rec.Credential.Homeserver,
			m.expect.UserID, m.expect.DeviceID, m.expect.Homeserver)
		m.lastErr = err.Error()
		m.state = StateError
		m.broadcastLocked()
		return false, err
	}
	if m.rec != nil && m.rec.Revision == rec.Revision {
		return false, nil
	}
	m.rec = rec
	m.state = StateReady
	m.lastErr = ""
	m.retryDelay = 0
	m.retryAt = time.Time{}
	m.broadcastLocked()
	return true, nil
}

// Run reloads credential changes and renews access tokens in the background,
// including while no request is in flight.
func (m *Manager) Run(ctx context.Context) {
	_, _ = m.Reload(ctx)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = m.Reload(ctx)
			m.refreshIfDue(ctx)
		}
	}
}

func (m *Manager) refreshIfDue(ctx context.Context) {
	m.mu.RLock()
	rec := m.rec
	state := m.state
	retryAt := m.retryAt
	m.mu.RUnlock()
	if rec == nil || state == StateReauthRequired || !rec.Credential.Refreshable() {
		return
	}
	exp := rec.Credential.ExpiresAt
	if exp.IsZero() || m.now().Add(leadFor(rec.Credential)).Before(exp) || m.now().Before(retryAt) {
		return
	}
	if _, err := m.Refresh(ctx, rec.Credential.AccessToken); err != nil && ctx.Err() == nil {
		m.mu.Lock()
		current := m.rec
		if current != nil && current.Revision != rec.Revision {
			m.mu.Unlock()
			return
		}
		if m.state != StateReauthRequired {
			m.retryDelay = min(max(2*m.retryDelay, 5*time.Second), time.Minute)
			m.retryAt = m.now().Add(m.retryDelay)
			m.lastErr = err.Error()
			m.state = StateError
			m.broadcastLocked()
		}
		m.mu.Unlock()
		m.log.Warn().Err(err).Msg("background token refresh failed")
	}
}

func (m *Manager) current() *Record {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rec
}

// SignedIn reports whether a verified session is present.
func (m *Manager) SignedIn() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rec != nil && m.state != StateReauthRequired
}

// Snapshot returns a metadata-only copy of the current session.
func (m *Manager) Snapshot() (homeserver, userID, deviceID string, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.rec == nil {
		return "", "", "", false
	}
	c := m.rec.Credential
	return c.Homeserver, c.UserID, c.DeviceID, true
}

// Status returns a sanitized operational view for health endpoints.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := Status{
		State:       m.state,
		SignedIn:    m.rec != nil && m.state != StateSignedOut,
		LastRefresh: m.lastRefresh,
		LastError:   m.lastErr,
	}
	if m.rec != nil {
		c := m.rec.Credential
		st.Method = c.Method
		st.Refreshable = c.Refreshable()
		st.ExpiresAt = c.ExpiresAt
		st.Revision = m.rec.Revision
	}
	return st
}

func (m *Manager) setReauth(err error) {
	m.mu.Lock()
	m.state = StateReauthRequired
	m.lastErr = err.Error()
	m.retryAt = time.Time{}
	m.broadcastLocked()
	m.mu.Unlock()
}

// AccessToken returns a usable access token, proactively refreshing it when it
// is about to expire.
func (m *Manager) AccessToken(ctx context.Context) (string, error) {
	rec := m.current()
	if rec == nil {
		return "", ErrNotSignedIn
	}
	m.mu.RLock()
	state := m.state
	m.mu.RUnlock()
	if state == StateReauthRequired {
		return "", ErrReauthRequired
	}
	cred := rec.Credential
	if cred.Refreshable() && !cred.ExpiresAt.IsZero() && !m.now().Add(leadFor(cred)).Before(cred.ExpiresAt) {
		return m.Refresh(ctx, cred.AccessToken)
	}
	return cred.AccessToken, nil
}

// Refresh renews the access token once. Concurrent callers with the same
// rejected token share the result. A token already replaced by another caller
// or by a new login is returned unchanged.
func (m *Manager) Refresh(ctx context.Context, rejectedToken string) (string, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	// Pick up an interactive login that was written since the last poll before
	// spending a rotating refresh token.
	if _, err := m.Reload(ctx); err != nil && !errors.Is(err, ErrNotSignedIn) {
		return "", err
	}
	rec := m.current()
	if rec == nil {
		return "", ErrNotSignedIn
	}
	cred := rec.Credential
	m.mu.RLock()
	state := m.state
	m.mu.RUnlock()
	if state == StateReauthRequired {
		return "", ErrReauthRequired
	}
	if rejectedToken != "" && cred.AccessToken != rejectedToken {
		return cred.AccessToken, nil
	}
	if !cred.Refreshable() {
		err := fmt.Errorf("%w: server did not issue a refresh token", ErrReauthRequired)
		m.setReauth(err)
		return "", err
	}

	m.mu.Lock()
	m.state = StateRefreshing
	m.broadcastLocked()
	m.mu.Unlock()

	var (
		next TokenSet
		err  error
	)
	switch cred.RefreshKind {
	case RefreshMatrix:
		next, err = m.api.RefreshMatrix(ctx, cred.RefreshToken)
	case RefreshOAuth:
		next, err = m.api.RefreshOAuth(ctx, cred.OAuth, cred.RefreshToken)
	default:
		err = fmt.Errorf("%w: unsupported refresh protocol %q", ErrReauthRequired, cred.RefreshKind)
	}
	if err != nil {
		if current := m.current(); current != nil && current.Revision != rec.Revision {
			// A new interactive login superseded this refresh while it was in
			// flight. Discard the old result instead of changing its state.
			return current.Credential.AccessToken, nil
		}
		if ctx.Err() != nil {
			m.mu.Lock()
			if m.rec == nil || m.rec.Revision == rec.Revision {
				m.state = StateReady
			}
			m.broadcastLocked()
			m.mu.Unlock()
			return "", ctx.Err()
		}
		if isInvalidGrant(err) {
			reauth := fmt.Errorf("%w: %v", ErrReauthRequired, err)
			m.setReauth(reauth)
			return "", reauth
		}
		temporary := fmt.Errorf("%w: %w", ErrRefreshTemporary, err)
		m.mu.Lock()
		m.state = StateError
		m.lastErr = temporary.Error()
		m.broadcastLocked()
		m.mu.Unlock()
		return "", fmt.Errorf("refresh matrix access token: %w", temporary)
	}

	updated := cred
	updated.AccessToken = next.AccessToken
	if next.RefreshToken != "" {
		updated.RefreshToken = next.RefreshToken
	}
	updated.ExpiresAt = next.ExpiresAt
	updated.UpdatedAt = m.now().UTC()
	// A successful refresh must be durable before the new token is used. If it
	// cannot be saved the server may already have rotated the old token, so the
	// operator will have to log in again rather than risk a restart losing it.
	saved, saveErr := m.store.Update(ctx, rec.Revision, updated)
	if errors.Is(saveErr, ErrConflict) {
		// A new interactive login won the race. Discard the refresh result.
		_, reloadErr := m.Reload(ctx)
		if reloadErr != nil {
			return "", reloadErr
		}
		current := m.current()
		if current == nil {
			return "", ErrNotSignedIn
		}
		return current.Credential.AccessToken, nil
	}
	if saveErr != nil {
		saveFailure := fmt.Errorf("%w: persist refreshed matrix token: %w", ErrRefreshTemporary, saveErr)
		m.mu.Lock()
		m.state = StateError
		m.lastErr = saveFailure.Error()
		m.broadcastLocked()
		m.mu.Unlock()
		return "", saveFailure
	}

	m.mu.Lock()
	m.rec = saved
	m.state = StateReady
	m.lastErr = ""
	m.lastRefresh = m.now().UTC()
	m.retryAt = time.Time{}
	m.retryDelay = 0
	m.broadcastLocked()
	m.mu.Unlock()
	m.log.Debug().Time("expires_at", updated.ExpiresAt).Msg("refreshed matrix access token")
	return updated.AccessToken, nil
}

func isInvalidGrant(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Code {
	case "invalid_grant", "invalid_token", "invalid_client", "unauthorized_client", "M_UNKNOWN_TOKEN", "M_FORBIDDEN":
		return true
	default:
		return false
	}
}

// NewHTTPClient returns the HTTP client used by the Matrix SDK. It attaches
// the current token and retries one rejected request after a successful
// refresh.
func NewHTTPClient(base *http.Client, manager *Manager) *http.Client {
	client := *base
	client.Transport = &authTransport{base: base.Transport, manager: manager}
	return &client
}

type authTransport struct {
	base    http.RoundTripper
	manager *Manager
}

func (t *authTransport) transport() http.RoundTripper {
	if t.base != nil {
		return t.base
	}
	return http.DefaultTransport
}

func (t *authTransport) withToken(req *http.Request, token string) *http.Request {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+token)
	return clone
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.manager.AccessToken(req.Context())
	if err != nil {
		return nil, err
	}
	resp, err := t.transport().RoundTrip(t.withToken(req, token))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	if req.Body != nil && req.GetBody == nil {
		// Streaming bodies cannot be replayed safely. Proactive refresh should
		// keep normal requests valid; the caller sees the 401 for this one.
		return resp, nil
	}
	refreshed, refreshErr := t.manager.Refresh(req.Context(), token)
	if refreshErr != nil {
		// The request was authenticated with a token the server rejected. The
		// refresh error explains why it could not be retried and is more useful
		// than returning a misleading 401 to delivery queues.
		_ = resp.Body.Close()
		return nil, refreshErr
	}
	if refreshed == token {
		return resp, nil
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	retry := req
	if req.Body != nil {
		body, bodyErr := req.GetBody()
		if bodyErr != nil {
			return nil, bodyErr
		}
		retry = req.Clone(req.Context())
		retry.Body = body
	}
	return t.transport().RoundTrip(t.withToken(retry, refreshed))
}
