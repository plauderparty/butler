// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrixauth owns the Matrix session lifecycle: interactive login,
// encrypted credential storage and automatic access-token refresh.
package matrixauth

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// AuthMethod identifies how the session was originally established.
type AuthMethod string

const (
	MethodPassword AuthMethod = "password"
	MethodSSO      AuthMethod = "sso"
	MethodOAuth    AuthMethod = "oauth"
)

// RefreshKind selects the protocol used to renew access tokens.
type RefreshKind string

const (
	RefreshNone   RefreshKind = ""
	RefreshMatrix RefreshKind = "matrix"
	RefreshOAuth  RefreshKind = "oauth"
)

// OAuthRegistration is the durable part of a native OAuth client registration.
// ClientSecret is empty for public native clients.
type OAuthRegistration struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	TokenAuth    string `json:"token_endpoint_auth_method,omitempty"`
	TokenURL     string `json:"token_endpoint"`
	Scope        string `json:"scope,omitempty"`
}

// Credential is the complete, secret session state. It is serialized and
// encrypted as one unit before it reaches persistent storage.
type Credential struct {
	Homeserver   string            `json:"homeserver"`
	UserID       string            `json:"user_id"`
	DeviceID     string            `json:"device_id"`
	DeviceName   string            `json:"device_name,omitempty"`
	Method       AuthMethod        `json:"method"`
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	RefreshKind  RefreshKind       `json:"refresh_kind,omitempty"`
	OAuth        OAuthRegistration `json:"oauth,omitempty"`
	ExpiresAt    time.Time         `json:"expires_at,omitempty"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// Refreshable reports whether the credential can be renewed without user
// interaction. A refresh token is necessary but server acceptance is only
// known when a refresh is attempted.
func (c Credential) Refreshable() bool {
	return c.RefreshToken != "" && c.RefreshKind != RefreshNone
}

// Identity is the part of a credential that must never change for an existing
// installation. Changing any field would detach the bot from its E2EE device.
type Identity struct {
	Homeserver string
	UserID     string
	DeviceID   string
}

func (c Credential) Identity() Identity {
	return Identity{Homeserver: c.Homeserver, UserID: c.UserID, DeviceID: c.DeviceID}
}

func (c Credential) SameIdentity(other Credential) bool {
	return c.Identity() == other.Identity()
}

// Record is a credential together with its optimistic-concurrency revision.
type Record struct {
	Credential Credential
	Revision   int64
}

// Store persists exactly one credential.
type Store interface {
	Load(ctx context.Context) (*Record, error)
	// SaveLogin replaces the session from an interactive login, preserving the
	// immutable identity. It retries if a concurrent token refresh changed the
	// revision.
	SaveLogin(ctx context.Context, cred Credential) (*Record, error)
	// Update replaces tokens only when the stored revision still matches.
	Update(ctx context.Context, expected int64, cred Credential) (*Record, error)
}

var (
	// ErrNotSignedIn means no session has been saved yet.
	ErrNotSignedIn = errors.New("matrix session is not signed in")
	// ErrReauthRequired means the server rejected renewal and interactive login
	// is required again.
	ErrReauthRequired = errors.New("matrix session requires interactive sign-in")
	// ErrConflict means another writer updated the stored session first.
	ErrConflict = errors.New("matrix session was changed concurrently")
	// ErrIdentityMismatch protects the E2EE device from an accidental switch.
	ErrIdentityMismatch = errors.New("matrix session identity does not match the configured bot")
	// ErrCredentialDecrypt means the encrypted session cannot be opened with the
	// configured key.
	ErrCredentialDecrypt = errors.New("cannot decrypt stored matrix session")
	// ErrRefreshTemporary means renewal failed for a transient reason. Callers
	// should pause authenticated work instead of consuming retry budgets.
	ErrRefreshTemporary = errors.New("matrix token refresh is temporarily unavailable")
)

// AuthRequired reports whether err requires the operator to run login. Network
// and server outages are deliberately excluded: those are retried.
func AuthRequired(err error) bool {
	return errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrReauthRequired)
}

// Deferred reports whether authenticated work should wait rather than consume
// its retry budget. Unlike AuthRequired this includes temporary renewal
// failures, which recover on their own.
func Deferred(err error) bool {
	return AuthRequired(err) || errors.Is(err, ErrRefreshTemporary)
}

func validateCredential(c Credential) error {
	if c.Homeserver == "" || c.UserID == "" || c.DeviceID == "" {
		return fmt.Errorf("credential is missing homeserver, user or device identity")
	}
	if c.AccessToken == "" {
		return fmt.Errorf("credential has no access token")
	}
	if c.Refreshable() {
		if c.RefreshKind == RefreshOAuth && (c.OAuth.ClientID == "" || c.OAuth.TokenURL == "") {
			return fmt.Errorf("oauth credential is missing client registration")
		}
	}
	return nil
}
