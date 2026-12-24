// SPDX-License-Identifier: GPL-3.0-or-later

// Package appservice owns Butler's Matrix application-service registration,
// HTTP transaction endpoint and bot client construction.
package appservice

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/id"
)

// ListenSpec is the parsed local listener address for the appservice endpoint.
type ListenSpec struct {
	Network  string
	Address  string
	UnixPath string
	URL      string
}

// ParseListen parses a Unix socket or plain HTTP listen address.
//
// TLS is deliberately not handled by Butler: use unix:///absolute/path.sock
// or http://host:port. The URL returned is suitable for the registration file.
func ParseListen(raw string) (ListenSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ListenSpec{}, errors.New("MATRIX_APPSERVICE_LISTEN is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ListenSpec{}, fmt.Errorf("invalid appservice listen address %q: %w", raw, err)
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return ListenSpec{}, fmt.Errorf("invalid unix listen address %q: use unix:///absolute/path.sock", raw)
		}
		if !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return ListenSpec{}, fmt.Errorf("invalid unix listen address %q: path must be absolute", raw)
		}
		return ListenSpec{
			Network:  "unix",
			Address:  u.Path,
			UnixPath: u.Path,
			URL:      "unix://" + u.Path,
		}, nil
	case "http":
		if u.Host == "" || u.Port() == "" {
			return ListenSpec{}, fmt.Errorf("invalid HTTP listen address %q: use http://host:port", raw)
		}
		if u.Path != "" && u.Path != "/" {
			return ListenSpec{}, fmt.Errorf("invalid HTTP listen address %q: a path is not allowed", raw)
		}
		if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return ListenSpec{}, fmt.Errorf("invalid HTTP listen address %q", raw)
		}
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return ListenSpec{}, fmt.Errorf("invalid HTTP port in %q", raw)
		}
		host := u.Host
		return ListenSpec{
			Network: "tcp",
			Address: host,
			URL:     "http://" + host,
		}, nil
	case "https":
		return ListenSpec{}, errors.New("MATRIX_APPSERVICE_LISTEN must not use https; Butler does not handle TLS, terminate it outside or use http:///unix://")
	default:
		return ListenSpec{}, fmt.Errorf("MATRIX_APPSERVICE_LISTEN must use unix:// or http://, got %q", raw)
	}
}

// ValidateRegistrationURL checks that a registration URL points at a plain
// HTTP or Unix-socket endpoint, matching Butler's no-TLS listener policy.
func ValidateRegistrationURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("registration url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("registration url is invalid: %w", err)
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return fmt.Errorf("registration url %q is not a valid unix:///absolute/path.sock URL", raw)
		}
	case "http":
		if u.Host == "" || u.Port() == "" {
			return fmt.Errorf("registration url %q must include host and port", raw)
		}
	default:
		return fmt.Errorf("registration url %q must use http:// or unix://; Butler does not serve TLS", raw)
	}
	return nil
}

// LoadRegistration reads and validates the appservice registration YAML.
func LoadRegistration(path string, botUserID id.UserID, serverName string) (*appservice.Registration, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	reg, err := appservice.LoadRegistration(path)
	if err != nil {
		return nil, fmt.Errorf("load appservice registration %q: %w", path, err)
	}
	if err := ValidateRegistration(reg, botUserID, serverName); err != nil {
		return nil, fmt.Errorf("invalid appservice registration %q: %w", path, err)
	}
	return reg, nil
}

// ValidateRegistration ensures the registration is internally consistent and
// describes exactly the configured bot identity.
func ValidateRegistration(reg *appservice.Registration, botUserID id.UserID, serverName string) error {
	if reg == nil {
		return errors.New("registration is nil")
	}
	if strings.TrimSpace(reg.ID) == "" {
		return errors.New("registration id is required")
	}
	if strings.TrimSpace(reg.AppToken) == "" {
		return errors.New("registration as_token is required")
	}
	if strings.TrimSpace(reg.ServerToken) == "" {
		return errors.New("registration hs_token is required")
	}
	if err := ValidateRegistrationURL(reg.URL); err != nil {
		return err
	}
	localpart, domain, err := botUserID.Parse()
	if err != nil {
		return fmt.Errorf("invalid bot user ID %q: %w", botUserID, err)
	}
	if serverName != "" && domain != serverName {
		return fmt.Errorf("bot user ID %s is on %s, not configured server %s", botUserID, domain, serverName)
	}
	if reg.SenderLocalpart == "" {
		return errors.New("registration sender_localpart is required")
	}
	if reg.SenderLocalpart != localpart {
		return fmt.Errorf("registration sender_localpart %q does not match bot localpart %q", reg.SenderLocalpart, localpart)
	}

	foundExclusive := false
	for _, ns := range reg.Namespaces.UserIDs {
		re, err := regexp.Compile(ns.Regex)
		if err != nil {
			return fmt.Errorf("invalid users namespace regex %q: %w", ns.Regex, err)
		}
		if re.MatchString(string(botUserID)) && ns.Exclusive {
			foundExclusive = true
		}
	}
	if !foundExclusive {
		return fmt.Errorf("registration users namespaces do not exclusively include %s", botUserID)
	}
	return nil
}

// GenerateOptions describes the deterministic parts of a generated
// registration file. Existing tokens are preserved when the file already
// exists so regenerating after a localpart or URL change does not rotate keys.
type GenerateOptions struct {
	Path       string
	ID         string
	BotUserID  id.UserID
	Listen     string
	ServerName string
	// Transactions enables transaction-pushed events and the encryption
	// bookkeeping flags needed for a sync-less E2EE client.
	Transactions bool
}

// GeneratedRegistration returns the registration for a bot identity and
// listener URL, preserving tokens from the existing file when available.
func GeneratedRegistration(opts GenerateOptions) (*appservice.Registration, error) {
	if strings.TrimSpace(opts.Path) == "" {
		return nil, errors.New("registration path is required")
	}
	if strings.TrimSpace(opts.ID) == "" {
		return nil, errors.New("appservice id is required")
	}
	localpart, domain, err := opts.BotUserID.Parse()
	if err != nil {
		return nil, fmt.Errorf("invalid bot user ID %q: %w", opts.BotUserID, err)
	}
	if opts.ServerName != "" && domain != opts.ServerName {
		return nil, fmt.Errorf("bot user ID %s is on %s, not configured server %s", opts.BotUserID, domain, opts.ServerName)
	}
	spec, err := ParseListen(opts.Listen)
	if err != nil {
		return nil, err
	}

	var appToken, serverToken string
	if existing, err := appservice.LoadRegistration(opts.Path); err == nil {
		if len(existing.AppToken) > 0 && len(existing.ServerToken) > 0 {
			appToken = existing.AppToken
			serverToken = existing.ServerToken
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read existing registration %q: %w", opts.Path, err)
	}
	if appToken == "" || serverToken == "" {
		created := appservice.CreateRegistration()
		appToken = created.AppToken
		serverToken = created.ServerToken
	}

	reg := &appservice.Registration{
		ID:              opts.ID,
		URL:             spec.URL,
		AppToken:        appToken,
		ServerToken:     serverToken,
		SenderLocalpart: localpart,
	}
	rateLimited := false
	reg.RateLimited = &rateLimited
	if opts.Transactions {
		reg.EphemeralEvents = true
		reg.SoruEphemeralEvents = true
		reg.MSC3202 = true
	}
	reg.Namespaces.UserIDs = appservice.NamespaceList{{
		Regex:     "^" + regexp.QuoteMeta(string(opts.BotUserID)) + "$",
		Exclusive: true,
	}}
	return reg, nil
}

// WriteRegistration writes the generated registration YAML with owner-only
// permissions. The file contains the appservice shared secrets.
func WriteRegistration(opts GenerateOptions) (*appservice.Registration, error) {
	reg, err := GeneratedRegistration(opts)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(opts.Path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create registration directory: %w", err)
		}
	}
	if err := os.WriteFile(opts.Path, []byte(mustYAML(reg)), 0o600); err != nil {
		return nil, fmt.Errorf("write registration %q: %w", opts.Path, err)
	}
	if err := os.Chmod(opts.Path, 0o600); err != nil {
		return nil, fmt.Errorf("set registration permissions %q: %w", opts.Path, err)
	}
	return reg, nil
}

func mustYAML(reg *appservice.Registration) string {
	data, err := reg.YAML()
	if err != nil {
		panic(fmt.Sprintf("encode appservice registration: %v", err))
	}
	return data
}
