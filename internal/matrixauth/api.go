// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"maunium.net/go/mautrix"
)

const (
	maxAPIResponse    = 1 << 20
	DefaultAPITimeout = 30 * time.Second
)

// TokenSet is the token material returned by a login or refresh response.
type TokenSet struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
}

type APIError struct {
	Status      int
	Code        string
	Description string
}

func (e *APIError) Error() string {
	switch {
	case e.Code != "" && e.Description != "":
		return fmt.Sprintf("matrix server returned %s (%d): %s", e.Code, e.Status, e.Description)
	case e.Code != "":
		return fmt.Sprintf("matrix server returned %s (%d)", e.Code, e.Status)
	case e.Description != "":
		return fmt.Sprintf("matrix server returned %d: %s", e.Status, e.Description)
	default:
		return fmt.Sprintf("matrix server returned HTTP %d", e.Status)
	}
}

// API talks to the unauthenticated login, discovery and token endpoints. The
// authenticated Matrix client uses its own credential-aware transport.
type API struct {
	base   *url.URL
	client *http.Client
	now    func() time.Time
}

func NewAPI(homeserver string, timeout time.Duration) (*API, error) {
	base, err := mautrix.ParseAndNormalizeBaseURL(homeserver)
	if err != nil {
		return nil, fmt.Errorf("invalid homeserver URL: %w", err)
	}
	if timeout <= 0 {
		timeout = DefaultAPITimeout
	}
	return &API{
		base: base,
		client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: time.Now,
	}, nil
}

func (a *API) endpoint(parts ...string) string {
	u := *a.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.Join(parts, "/")
	u.RawQuery = ""
	return u.String()
}

func (a *API) doRequest(ctx context.Context, method, target, bearer string, body []byte, contentType string, out any) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return resp, fmt.Errorf("read matrix response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, decodeAPIError(resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp, fmt.Errorf("decode matrix response: %w", err)
		}
	}
	return resp, nil
}

func (a *API) postJSON(ctx context.Context, target, bearer string, input, out any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode matrix request: %w", err)
	}
	_, err = a.doRequest(ctx, http.MethodPost, target, bearer, body, "application/json", out)
	return err
}

func (a *API) getJSON(ctx context.Context, target, bearer string, out any) error {
	_, err := a.doRequest(ctx, http.MethodGet, target, bearer, nil, "", out)
	return err
}

func decodeAPIError(status int, raw []byte) error {
	var payload struct {
		Code        string `json:"errcode"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &payload)
	code := payload.Code
	desc := payload.Error
	if code == "" {
		code = payload.Error
	}
	if payload.Description != "" {
		desc = payload.Description
	}
	if code == "" {
		desc = strings.TrimSpace(string(raw))
	}
	return &APIError{Status: status, Code: code, Description: desc}
}

// Capabilities is the set of interactive login paths a homeserver advertises.
type Capabilities struct {
	Password bool
	SSO      bool
	OAuth    bool
	Metadata *OAuthMetadata
}

type loginFlows struct {
	Flows []struct {
		Type string `json:"type"`
	} `json:"flows"`
}

type OAuthMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

func (a *API) Discover(ctx context.Context) (Capabilities, error) {
	var flows loginFlows
	if err := a.getJSON(ctx, a.endpoint("_matrix", "client", "v3", "login"), "", &flows); err != nil {
		return Capabilities{}, fmt.Errorf("discover login methods: %w", err)
	}
	caps := Capabilities{}
	for _, flow := range flows.Flows {
		switch flow.Type {
		case "m.login.password":
			caps.Password = true
		case "m.login.sso":
			caps.SSO = true
		}
	}

	// auth_metadata is optional and absent on servers without native OAuth.
	// Discovery failure here must not hide the password/SSO flows above.
	var meta OAuthMetadata
	if err := a.getJSON(ctx, a.endpoint("_matrix", "client", "v1", "auth_metadata"), "", &meta); err == nil {
		codeFlow := (len(meta.GrantTypesSupported) == 0 || contains(meta.GrantTypesSupported, "authorization_code")) &&
			(len(meta.ResponseTypesSupported) == 0 || contains(meta.ResponseTypesSupported, "code"))
		if codeFlow && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" && meta.RegistrationEndpoint != "" {
			caps.OAuth = true
			caps.Metadata = &meta
		}
	}
	return caps, nil
}

type loginRequest struct {
	Type                     string          `json:"type"`
	Identifier               *userIdentifier `json:"identifier,omitempty"`
	Password                 string          `json:"password,omitempty"`
	Token                    string          `json:"token,omitempty"`
	DeviceID                 string          `json:"device_id,omitempty"`
	InitialDeviceDisplayName string          `json:"initial_device_display_name,omitempty"`
	RefreshToken             bool            `json:"refresh_token,omitempty"`
}

type userIdentifier struct {
	Type string `json:"type"`
	User string `json:"user"`
}

type loginResponse struct {
	UserID       string `json:"user_id"`
	DeviceID     string `json:"device_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresInMS  int64  `json:"expires_in_ms"`
}

func (a *API) PasswordLogin(ctx context.Context, userID, password, deviceID, deviceName string) (TokenSet, error) {
	req := loginRequest{
		Type:                     "m.login.password",
		Identifier:               &userIdentifier{Type: "m.id.user", User: userID},
		Password:                 password,
		DeviceID:                 deviceID,
		InitialDeviceDisplayName: deviceName,
		RefreshToken:             true,
	}
	var resp loginResponse
	if err := a.postJSON(ctx, a.endpoint("_matrix", "client", "v3", "login"), "", &req, &resp); err != nil {
		return TokenSet{}, err
	}
	return tokensFromLogin(resp, a.now()), nil
}

func (a *API) TokenLogin(ctx context.Context, loginToken, deviceID, deviceName string) (TokenSet, error) {
	req := loginRequest{
		Type:                     "m.login.token",
		Token:                    loginToken,
		DeviceID:                 deviceID,
		InitialDeviceDisplayName: deviceName,
		RefreshToken:             true,
	}
	var resp loginResponse
	if err := a.postJSON(ctx, a.endpoint("_matrix", "client", "v3", "login"), "", &req, &resp); err != nil {
		return TokenSet{}, err
	}
	return tokensFromLogin(resp, a.now()), nil
}

func tokensFromLogin(resp loginResponse, now time.Time) TokenSet {
	set := TokenSet{AccessToken: resp.AccessToken, RefreshToken: resp.RefreshToken}
	if resp.ExpiresInMS > 0 {
		set.ExpiresAt = now.Add(time.Duration(resp.ExpiresInMS) * time.Millisecond).UTC()
	}
	return set
}

type whoamiResponse struct {
	UserID   string `json:"user_id"`
	DeviceID string `json:"device_id"`
}

func (a *API) Whoami(ctx context.Context, accessToken string) (string, string, error) {
	var resp whoamiResponse
	if err := a.getJSON(ctx, a.endpoint("_matrix", "client", "v3", "account", "whoami"), accessToken, &resp); err != nil {
		return "", "", err
	}
	return resp.UserID, resp.DeviceID, nil
}

func (a *API) SSORedirectURL(ctx context.Context, redirectURL string) (string, error) {
	target := a.endpoint("_matrix", "client", "v3", "login", "sso", "redirect")
	q := url.Values{}
	q.Set("redirectUrl", redirectURL)
	target += "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return "", fmt.Errorf("read SSO redirect response: %w", err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := resp.Header.Get("Location"); loc != "" {
			return loc, nil
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", decodeAPIError(resp.StatusCode, raw)
	}
	// Some deployments answer with a JSON redirect_url instead of a 302.
	var payload struct {
		RedirectURL string `json:"redirect_url"`
	}
	if json.Unmarshal(raw, &payload) == nil && payload.RedirectURL != "" {
		return payload.RedirectURL, nil
	}
	return "", fmt.Errorf("homeserver did not return an SSO redirect URL")
}

// RefreshMatrix exchanges a Matrix refresh token at /refresh.
func (a *API) RefreshMatrix(ctx context.Context, refreshToken string) (TokenSet, error) {
	var resp loginResponse
	if err := a.postJSON(ctx, a.endpoint("_matrix", "client", "v3", "refresh"), "", map[string]string{
		"refresh_token": refreshToken,
	}, &resp); err != nil {
		return TokenSet{}, err
	}
	set := tokensFromLogin(resp, a.now())
	if set.AccessToken == "" {
		return TokenSet{}, fmt.Errorf("matrix refresh returned no access token")
	}
	return set, nil
}

type oauthRegistrationRequest struct {
	ApplicationType         string   `json:"application_type"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

type oauthRegistrationResponse struct {
	ClientID                string `json:"client_id"`
	ClientSecret            string `json:"client_secret"`
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method"`
}

func (a *API) RegisterOAuthClient(ctx context.Context, meta *OAuthMetadata, redirectURI string) (*OAuthRegistration, error) {
	req := oauthRegistrationRequest{
		ApplicationType:         "native",
		ClientName:              "Butler",
		ClientURI:               "https://github.com/plauderparty/butler",
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	}
	var resp oauthRegistrationResponse
	if err := a.postJSON(ctx, meta.RegistrationEndpoint, "", &req, &resp); err != nil {
		return nil, fmt.Errorf("register OAuth client: %w", err)
	}
	if resp.ClientID == "" {
		return nil, fmt.Errorf("OAuth registration returned no client_id")
	}
	authMethod := resp.TokenEndpointAuthMethod
	if authMethod == "" {
		if resp.ClientSecret != "" {
			authMethod = "client_secret_basic"
		} else {
			authMethod = "none"
		}
	}
	return &OAuthRegistration{
		ClientID:     resp.ClientID,
		ClientSecret: resp.ClientSecret,
		TokenAuth:    authMethod,
		TokenURL:     meta.TokenEndpoint,
	}, nil
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (a *API) oauthToken(ctx context.Context, reg OAuthRegistration, form url.Values) (TokenSet, error) {
	if reg.TokenURL == "" || reg.ClientID == "" {
		return TokenSet{}, fmt.Errorf("OAuth client registration is incomplete")
	}
	basic := reg.TokenAuth == "client_secret_basic"
	if !basic {
		form.Set("client_id", reg.ClientID)
	}
	if reg.TokenAuth == "client_secret_post" && reg.ClientSecret != "" {
		form.Set("client_secret", reg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenSet{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		req.SetBasicAuth(url.QueryEscape(reg.ClientID), url.QueryEscape(reg.ClientSecret))
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return TokenSet{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return TokenSet{}, fmt.Errorf("read OAuth token response: %w", err)
	}
	var payload oauthTokenResponse
	_ = json.Unmarshal(raw, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code := payload.Error
		if code == "" {
			code = fmt.Sprintf("HTTP_%d", resp.StatusCode)
		}
		return TokenSet{}, &APIError{Status: resp.StatusCode, Code: code, Description: payload.Description}
	}
	if payload.AccessToken == "" {
		return TokenSet{}, fmt.Errorf("OAuth token endpoint returned no access token")
	}
	set := TokenSet{AccessToken: payload.AccessToken, RefreshToken: payload.RefreshToken}
	if payload.ExpiresIn > 0 {
		set.ExpiresAt = a.now().Add(time.Duration(payload.ExpiresIn) * time.Second).UTC()
	}
	return set, nil
}

func (a *API) ExchangeOAuthCode(ctx context.Context, reg OAuthRegistration, code, redirectURI, verifier string) (TokenSet, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	return a.oauthToken(ctx, reg, form)
}

func (a *API) RefreshOAuth(ctx context.Context, reg OAuthRegistration, refreshToken string) (TokenSet, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	return a.oauthToken(ctx, reg, form)
}
