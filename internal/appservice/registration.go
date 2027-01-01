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

// DefaultSocketMode is the default permission mode for a Unix appservice
// socket. The homeserver process/group needs read/write access to connect.
const DefaultSocketMode os.FileMode = 0o660

// DefaultRegistrationMode keeps the registration file readable only by the
// Butler user. Group-readable mode (0640) is available for a dedicated shared
// group when a homeserver must read the same file.
const DefaultRegistrationMode os.FileMode = 0o600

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
		return ListenSpec{}, errors.New("appservice endpoint URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ListenSpec{}, fmt.Errorf("invalid appservice endpoint URL %q: %w", raw, err)
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return ListenSpec{}, fmt.Errorf("invalid unix endpoint URL %q: use unix:///absolute/path.sock", raw)
		}
		if !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return ListenSpec{}, fmt.Errorf("invalid unix endpoint URL %q: path must be absolute", raw)
		}
		return ListenSpec{
			Network:  "unix",
			Address:  u.Path,
			UnixPath: u.Path,
			URL:      "unix://" + u.Path,
		}, nil
	case "http":
		if u.Host == "" || u.Port() == "" {
			return ListenSpec{}, fmt.Errorf("invalid HTTP endpoint URL %q: use http://host:port", raw)
		}
		if u.Path != "" && u.Path != "/" {
			return ListenSpec{}, fmt.Errorf("invalid HTTP endpoint URL %q: a path is not allowed", raw)
		}
		if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return ListenSpec{}, fmt.Errorf("invalid HTTP endpoint URL %q", raw)
		}
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return ListenSpec{}, fmt.Errorf("invalid HTTP port in endpoint URL %q", raw)
		}
		host := u.Host
		return ListenSpec{
			Network: "tcp",
			Address: host,
			URL:     "http://" + host,
		}, nil
	case "https":
		return ListenSpec{}, errors.New("appservice endpoint URL must not use https; Butler does not handle TLS, use http:// or unix://")
	default:
		return ListenSpec{}, fmt.Errorf("appservice endpoint URL must use unix:// or http://, got %q", raw)
	}
}

// LoadRegistration reads and validates the appservice registration YAML.
// The bot MXID is derived from sender_localpart + serverName, so the
// registration is the single runtime source for the bot identity.
func LoadRegistration(path string, serverName string) (*appservice.Registration, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("MATRIX_APPSERVICE_REGISTRATION is required")
	}
	reg, err := appservice.LoadRegistration(path)
	if err != nil {
		return nil, fmt.Errorf("load appservice registration %q: %w", path, err)
	}
	if err := ValidateRegistration(reg, serverName); err != nil {
		return nil, fmt.Errorf("invalid appservice registration %q: %w", path, err)
	}
	return reg, nil
}

// ValidateRegistration ensures the registration is internally consistent and
// describes exactly the configured bot identity.
func ValidateRegistration(reg *appservice.Registration, serverName string) error {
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
	if _, err := ParseListen(reg.URL); err != nil {
		return fmt.Errorf("registration url: %w", err)
	}
	if strings.TrimSpace(serverName) == "" {
		return errors.New("MATRIX_SERVER_NAME is required")
	}
	if strings.TrimSpace(reg.SenderLocalpart) == "" {
		return errors.New("registration sender_localpart is required")
	}
	botUserID := id.NewUserID(reg.SenderLocalpart, serverName)
	if localpart, domain, err := botUserID.Parse(); err != nil {
		return fmt.Errorf("invalid registration sender_localpart %q: %w", reg.SenderLocalpart, err)
	} else if localpart != reg.SenderLocalpart || domain != serverName {
		return fmt.Errorf("registration sender_localpart does not form a valid bot user ID for %s", serverName)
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
	// MSC4190 device management lets the appservice token create and replace
	// its E2EE device without an application-service login token.
	if !reg.MSC4190 {
		return errors.New("registration must enable MSC4190 application-service device management with io.element.msc4190: true (regenerate it with `butler appservice registration`)")
	}
	return nil
}

// GenerateOptions describes the deterministic parts of a generated
// registration file. Existing tokens are preserved when the file already
// exists so regenerating after a localpart or URL change does not rotate keys.
type GenerateOptions struct {
	Path      string
	ID        string
	BotUserID id.UserID
	URL       string
	// Transactions enables transaction-pushed events and the encryption
	// bookkeeping flags needed for a sync-less E2EE client.
	Transactions bool
	// Mode is the registration file mode. Zero uses DefaultRegistrationMode.
	Mode os.FileMode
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
	localpart, _, err := opts.BotUserID.Parse()
	if err != nil {
		return nil, fmt.Errorf("invalid bot user ID %q: %w", opts.BotUserID, err)
	}
	spec, err := ParseListen(opts.URL)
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
		// MSC4190 device management lets the appservice token replace stale
		// E2EE device identities after a local crypto reset.
		MSC4190: true,
	}
	rateLimited := false
	reg.RateLimited = &rateLimited
	if opts.Transactions {
		// Stable MSC2409 ephemeral delivery is required for appservice
		// transactions. MSC3202 adds the encrypted-appservice transaction
		// extensions (device lists and one-time-key counts).
		reg.EphemeralEvents = true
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
	yamlText, err := reg.YAML()
	if err != nil {
		return nil, fmt.Errorf("encode appservice registration: %w", err)
	}
	mode := opts.Mode
	if mode == 0 {
		mode = DefaultRegistrationMode
	}
	if mode != 0o600 && mode != 0o640 {
		return nil, fmt.Errorf("registration mode must be 0600 or 0640, got %04o", mode)
	}
	dirPath := filepath.Dir(opts.Path)
	temp, err := os.CreateTemp(dirPath, ".registration-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary registration for %q: %w", opts.Path, err)
	}
	tempName := temp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempName)
		}
	}()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return nil, fmt.Errorf("set registration permissions %q: %w", opts.Path, err)
	}
	if _, err := temp.WriteString(yamlText); err != nil {
		_ = temp.Close()
		return nil, fmt.Errorf("write registration %q: %w", opts.Path, err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return nil, fmt.Errorf("sync registration %q: %w", opts.Path, err)
	}
	if err := temp.Close(); err != nil {
		return nil, fmt.Errorf("close registration %q: %w", opts.Path, err)
	}
	if err := os.Rename(tempName, opts.Path); err != nil {
		return nil, fmt.Errorf("replace registration %q: %w", opts.Path, err)
	}
	cleanup = false
	return reg, nil
}
