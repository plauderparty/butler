// SPDX-License-Identifier: GPL-3.0-or-later

package healthcheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestURL(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "defaults", env: map[string]string{}, want: DefaultURL},
		{name: "explicit wins", env: map[string]string{
			"BUTLER_HEALTHCHECK_URL": "https://health.example.test/ready",
			"PB_HTTP_ADDR":           "0.0.0.0:9999",
		}, want: "https://health.example.test/ready"},
		{name: "wildcard IPv4", env: map[string]string{
			"PB_HTTP_ADDR": "0.0.0.0:9000",
		}, want: "http://127.0.0.1:9000/healthz"},
		{name: "wildcard IPv6", env: map[string]string{
			"PB_HTTP_ADDR": "[::]:9001",
		}, want: "http://[::1]:9001/healthz"},
		{name: "loopback", env: map[string]string{
			"PB_HTTP_ADDR": "127.0.0.1:8090",
		}, want: "http://127.0.0.1:8090/healthz"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := URL(env(test.env))
			if err != nil {
				t.Fatalf("URL() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("URL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestURLRejectsUnsafeValues(t *testing.T) {
	for _, value := range []string{
		"ftp://example.test/healthz",
		"http://user:pass@example.test/healthz",
		"/relative",
	} {
		if _, err := URL(env(map[string]string{"BUTLER_HEALTHCHECK_URL": value})); err == nil {
			t.Errorf("URL(%q) unexpectedly succeeded", value)
		}
	}
	if _, err := URL(env(map[string]string{"PB_HTTP_ADDR": "no-port"})); err == nil {
		t.Error("URL() unexpectedly accepted PB_HTTP_ADDR without a port")
	}
}

func TestProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/healthz", http.StatusFound)
	}))
	defer server.Close()

	if err := Probe(context.Background(), server.Client(), server.URL+"/healthz"); err != nil {
		t.Fatalf("Probe(healthy) error = %v", err)
	}
	if err := Probe(context.Background(), server.Client(), server.URL+"/other"); err == nil {
		t.Fatal("Probe() followed a redirect, want failure")
	} else if !strings.Contains(err.Error(), "302") {
		t.Fatalf("Probe(redirect) error = %v, want HTTP status", err)
	}
}

func TestProbeRejectsErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	if err := Probe(context.Background(), server.Client(), server.URL); err == nil {
		t.Fatal("Probe() accepted an error status")
	}
}
