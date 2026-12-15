// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const DefaultLoginCallbackBind = "127.0.0.1:8765"

// LoginConfig is the installation identity an interactive login must match.
type LoginConfig struct {
	HomeserverURL string
	UserID        string
	DeviceID      string
	DeviceName    string
	CallbackBind  string
	RedirectURL   string
	Method        string // auto, oauth, sso or password
}

// LoginService performs interactive login and stores the verified session.
type LoginService struct {
	cfg    LoginConfig
	api    *API
	store  Store
	prompt Prompter
}

func NewLoginService(cfg LoginConfig, api *API, store Store, prompt Prompter) (*LoginService, error) {
	if cfg.HomeserverURL == "" || cfg.UserID == "" || cfg.DeviceID == "" {
		return nil, fmt.Errorf("homeserver URL, user ID and device ID are required for login")
	}
	if cfg.CallbackBind == "" {
		cfg.CallbackBind = DefaultLoginCallbackBind
	}
	if cfg.RedirectURL == "" {
		redirect, err := DefaultRedirectURL(cfg.CallbackBind)
		if err != nil {
			return nil, err
		}
		cfg.RedirectURL = redirect
	}
	if _, err := validateRedirectURL(cfg.RedirectURL); err != nil {
		return nil, err
	}
	return &LoginService{cfg: cfg, api: api, store: store, prompt: prompt}, nil
}

// Run discovers available login methods, completes one and saves the result.
func (s *LoginService) Run(ctx context.Context) (Credential, error) {
	caps, err := s.api.Discover(ctx)
	if err != nil {
		return Credential{}, err
	}
	method, err := s.selectMethod(ctx, caps)
	if err != nil {
		return Credential{}, err
	}

	var (
		cred Credential
	)
	switch method {
	case MethodPassword:
		cred, err = s.loginPassword(ctx)
	case MethodSSO:
		cred, err = s.loginSSO(ctx)
	case MethodOAuth:
		cred, err = s.loginOAuth(ctx, caps.Metadata)
	default:
		err = fmt.Errorf("unknown login method %q", method)
	}
	if err != nil {
		return Credential{}, err
	}
	if err := validateCredential(cred); err != nil {
		return Credential{}, err
	}
	if !cred.Refreshable() {
		s.prompt.Printf("\nWarning: the homeserver did not issue a refresh token. This session will stop working when its access token expires or is revoked.\n")
	}
	saved, err := s.store.SaveLogin(ctx, cred)
	if err != nil {
		return Credential{}, err
	}
	return saved.Credential, nil
}

func (s *LoginService) selectMethod(ctx context.Context, caps Capabilities) (AuthMethod, error) {
	var choices []Choice
	if caps.OAuth {
		choices = append(choices, Choice{ID: string(MethodOAuth), Label: "Browser sign-in (OIDC)", Note: "recommended when available"})
	}
	if caps.SSO {
		choices = append(choices, Choice{ID: string(MethodSSO), Label: "Browser sign-in (Matrix SSO)"})
	}
	if caps.Password {
		choices = append(choices, Choice{ID: string(MethodPassword), Label: "Username and password"})
	}
	if len(choices) == 0 {
		return "", fmt.Errorf("homeserver advertises no supported login method (need OIDC, SSO or password)")
	}
	if desired := strings.ToLower(strings.TrimSpace(s.cfg.Method)); desired != "" && desired != "auto" {
		for _, choice := range choices {
			if choice.ID == desired {
				return AuthMethod(desired), nil
			}
		}
		return "", fmt.Errorf("login method %q is not offered by this homeserver", desired)
	}
	if len(choices) == 1 {
		return AuthMethod(choices[0].ID), nil
	}
	selected, err := s.prompt.Choose(ctx, "Choose how to sign in:", choices)
	return AuthMethod(selected), err
}

func (s *LoginService) loginPassword(ctx context.Context) (Credential, error) {
	password, err := s.prompt.ReadSecret(ctx, fmt.Sprintf("Matrix password for %s: ", s.cfg.UserID))
	if err != nil {
		return Credential{}, err
	}
	if password == "" {
		return Credential{}, fmt.Errorf("password must not be empty")
	}
	tokens, err := s.api.PasswordLogin(ctx, s.cfg.UserID, password, s.cfg.DeviceID, s.cfg.DeviceName)
	if err != nil {
		return Credential{}, fmt.Errorf("password login: %w", err)
	}
	kind := RefreshNone
	if tokens.RefreshToken != "" {
		kind = RefreshMatrix
	}
	return s.verifyTokens(ctx, MethodPassword, kind, tokens, nil)
}

func (s *LoginService) loginSSO(ctx context.Context) (Credential, error) {
	state, err := randomToken()
	if err != nil {
		return Credential{}, err
	}
	redirect, err := url.Parse(s.cfg.RedirectURL)
	if err != nil {
		return Credential{}, err
	}
	q := redirect.Query()
	q.Set("state", state)
	redirect.RawQuery = q.Encode()

	values, err := s.browserLogin(ctx, state, func() (string, error) {
		authURL, err := s.api.SSORedirectURL(ctx, redirect.String())
		if err != nil {
			return "", fmt.Errorf("start Matrix SSO: %w", err)
		}
		return authURL, nil
	})
	if err != nil {
		return Credential{}, err
	}
	loginToken := values.Get("loginToken")
	if loginToken == "" {
		loginToken = values.Get("token")
	}
	if loginToken == "" {
		return Credential{}, fmt.Errorf("SSO redirect did not contain a login token")
	}
	tokens, err := s.api.TokenLogin(ctx, loginToken, s.cfg.DeviceID, s.cfg.DeviceName)
	if err != nil {
		return Credential{}, fmt.Errorf("exchange SSO login token: %w", err)
	}
	kind := RefreshNone
	if tokens.RefreshToken != "" {
		kind = RefreshMatrix
	}
	return s.verifyTokens(ctx, MethodSSO, kind, tokens, nil)
}

func (s *LoginService) loginOAuth(ctx context.Context, meta *OAuthMetadata) (Credential, error) {
	if meta == nil {
		return Credential{}, fmt.Errorf("OAuth metadata is unavailable")
	}
	if len(meta.CodeChallengeMethodsSupported) > 0 && !contains(meta.CodeChallengeMethodsSupported, "S256") {
		return Credential{}, fmt.Errorf("homeserver OAuth server does not support PKCE S256")
	}
	state, err := randomToken()
	if err != nil {
		return Credential{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return Credential{}, err
	}
	challengeRaw := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeRaw[:])

	reg, err := s.api.RegisterOAuthClient(ctx, meta, s.cfg.RedirectURL)
	if err != nil {
		return Credential{}, err
	}
	scope := fmt.Sprintf("urn:matrix:client:api:* urn:matrix:client:device:%s", s.cfg.DeviceID)
	reg.Scope = scope

	authURL, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil || authURL.Host == "" {
		return Credential{}, fmt.Errorf("invalid OAuth authorization endpoint")
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", reg.ClientID)
	q.Set("redirect_uri", s.cfg.RedirectURL)
	q.Set("scope", scope)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("login_hint", "mxid:"+s.cfg.UserID)
	authURL.RawQuery = q.Encode()

	values, err := s.browserLogin(ctx, state, func() (string, error) {
		return authURL.String(), nil
	})
	if err != nil {
		return Credential{}, err
	}
	code := values.Get("code")
	if code == "" {
		return Credential{}, fmt.Errorf("OAuth redirect did not contain an authorization code")
	}
	tokens, err := s.api.ExchangeOAuthCode(ctx, *reg, code, s.cfg.RedirectURL, verifier)
	if err != nil {
		return Credential{}, fmt.Errorf("exchange OAuth authorization code: %w", err)
	}
	kind := RefreshNone
	if tokens.RefreshToken != "" {
		kind = RefreshOAuth
	}
	return s.verifyTokens(ctx, MethodOAuth, kind, tokens, reg)
}

func (s *LoginService) browserLogin(ctx context.Context, state string, makeURL func() (string, error)) (url.Values, error) {
	cb, listenErr := listenCallback(s.cfg.CallbackBind, s.cfg.RedirectURL, state)
	if cb != nil {
		defer cb.Close()
	}
	authURL, err := makeURL()
	if err != nil {
		return nil, err
	}
	s.prompt.Printf("\nOpen this URL in a browser to sign in:\n\n  %s\n\n", authURL)
	if listenErr != nil {
		s.prompt.Printf("The local callback listener could not start (%v). After signing in, copy the full redirect URL from the browser address bar and paste it below.\n", listenErr)
	}
	values, err := waitCallback(ctx, cb, s.cfg.RedirectURL, state, s.prompt)
	if cb != nil {
		cb.Close()
	}
	return values, err
}

func (s *LoginService) verifyTokens(ctx context.Context, method AuthMethod, kind RefreshKind, tokens TokenSet, reg *OAuthRegistration) (Credential, error) {
	if tokens.AccessToken == "" {
		return Credential{}, fmt.Errorf("login returned no access token")
	}
	who, device, err := s.api.Whoami(ctx, tokens.AccessToken)
	if err != nil {
		return Credential{}, fmt.Errorf("verify login with whoami: %w", err)
	}
	if who != s.cfg.UserID {
		return Credential{}, fmt.Errorf("logged in as %s, expected %s", who, s.cfg.UserID)
	}
	if device == "" {
		return Credential{}, fmt.Errorf("homeserver returned an empty device ID; a dedicated device is required")
	}
	if device != s.cfg.DeviceID {
		return Credential{}, fmt.Errorf("login created device %q instead of the configured device %q; refusing to replace the E2EE device", device, s.cfg.DeviceID)
	}
	cred := Credential{
		Homeserver:   s.cfg.HomeserverURL,
		UserID:       who,
		DeviceID:     device,
		DeviceName:   s.cfg.DeviceName,
		Method:       method,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		RefreshKind:  kind,
		ExpiresAt:    tokens.ExpiresAt,
		UpdatedAt:    time.Now().UTC(),
	}
	if reg != nil {
		cred.OAuth = *reg
	}
	return cred, nil
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate login state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
