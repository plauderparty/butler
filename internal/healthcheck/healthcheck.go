// SPDX-License-Identifier: GPL-3.0-or-later

// Package healthcheck implements the container health probe. It deliberately
// depends only on the standard library so it can run in a scratch image
// without a shell or a download utility.
package healthcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultURL is used when neither BUTLER_HEALTHCHECK_URL nor PB_HTTP_ADDR
	// overrides it.
	DefaultURL = "http://127.0.0.1:8090/healthz"
	// DefaultTimeout bounds the complete probe, including connection setup.
	DefaultTimeout = 4 * time.Second
)

// URL resolves the health endpoint from the process environment.
//
// BUTLER_HEALTHCHECK_URL is authoritative when set. Otherwise the probe uses
// PB_HTTP_ADDR and converts wildcard listen addresses to loopback.
func URL(getenv func(string) string) (string, error) {
	if raw := strings.TrimSpace(getenv("BUTLER_HEALTHCHECK_URL")); raw != "" {
		return validateEndpoint(raw)
	}

	addr := strings.TrimSpace(getenv("PB_HTTP_ADDR"))
	if addr == "" {
		return DefaultURL, nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("PB_HTTP_ADDR must be host:port: %w", err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if port == "" {
		return "", errors.New("PB_HTTP_ADDR must contain a port")
	}
	return validateEndpoint("http://" + net.JoinHostPort(host, port) + "/healthz")
}

func validateEndpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid health URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("health URL must use http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("health URL %q has no host", raw)
	}
	if u.User != nil {
		return "", errors.New("health URL must not contain credentials")
	}
	return u.String(), nil
}

// Probe performs one GET request. Only a successful 2xx response counts as
// healthy; redirects are not followed so a proxy error page cannot pass.
func Probe(ctx context.Context, client *http.Client, endpoint string) error {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "butler-healthcheck")
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("health endpoint returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// Run resolves and probes the configured endpoint with DefaultTimeout.
func Run(ctx context.Context) error {
	endpoint, err := URL(os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	client := &http.Client{Timeout: DefaultTimeout}
	if err := Probe(ctx, client, endpoint); err != nil {
		return fmt.Errorf("probe %s: %w", endpoint, err)
	}
	return nil
}
