// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type callbackResult struct {
	values url.Values
	err    error
}

type callbackServer struct {
	listener net.Listener
	server   *http.Server
	expected string
	result   chan callbackResult
}

func listenCallback(bind, redirectURI, state string) (*callbackServer, error) {
	listener, err := net.Listen("tcp", bind)
	if err != nil {
		return nil, err
	}
	cb := &callbackServer{
		listener: listener,
		expected: state,
		result:   make(chan callbackResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		u, _ := url.Parse(redirectURI)
		if u == nil || r.URL.Path != u.Path {
			http.NotFound(w, r)
			return
		}
		values := r.URL.Query()
		if values.Get("state") != cb.expected {
			http.Error(w, "Sign-in response did not match this request. Return to the terminal and start again.", http.StatusBadRequest)
			return
		}
		body := "<!doctype html><meta charset=utf-8><title>Butler sign-in</title><p>Sign-in received. You can close this window and return to the terminal.</p>"
		if errCode := values.Get("error"); errCode != "" {
			desc := values.Get("error_description")
			body = "<!doctype html><meta charset=utf-8><title>Butler sign-in</title><p>Sign-in failed: " + html.EscapeString(errCode) + "</p><p>" + html.EscapeString(desc) + "</p>"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, body)
		select {
		case cb.result <- callbackResult{values: values}:
		default:
		}
	})
	cb.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() { _ = cb.server.Serve(listener) }()
	return cb, nil
}

func (c *callbackServer) Close() {
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = c.server.Shutdown(ctx)
}

// waitCallback races the loopback callback with a pasted redirect URL. The
// paste path keeps headless/SSH sign-in working when the browser cannot reach
// the loopback port.
func waitCallback(ctx context.Context, cb *callbackServer, redirectURI, state string, prompt Prompter) (url.Values, error) {
	paste := make(chan callbackResult)
	var readPaste func(promptText string)
	readPaste = func(promptText string) {
		go func() {
			line, err := prompt.ReadLine(ctx, promptText)
			if err != nil {
				paste <- callbackResult{err: err}
				return
			}
			values, parseErr := parseCallbackURL(line, redirectURI, state)
			paste <- callbackResult{values: values, err: parseErr}
		}()
	}
	readPaste("\nIf the browser cannot reach this computer, paste the final redirect URL here: ")

	var callbackCh <-chan callbackResult
	if cb != nil {
		callbackCh = cb.result
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-callbackCh:
			if res.err != nil {
				return nil, res.err
			}
			return acceptedCallback(res.values)
		case res := <-paste:
			if res.err != nil {
				// EOF means stdin is not interactive; keep waiting for the
				// browser callback instead.
				if errors.Is(res.err, io.EOF) {
					paste = nil
					continue
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				prompt.Printf("That redirect URL could not be used: %v\n", res.err)
				readPaste("Paste the final redirect URL here: ")
				continue
			}
			return acceptedCallback(res.values)
		}
	}
}

func acceptedCallback(values url.Values) (url.Values, error) {
	if errCode := values.Get("error"); errCode != "" {
		return nil, fmt.Errorf("sign-in failed: %s %s", errCode, strings.TrimSpace(values.Get("error_description")))
	}
	return values, nil
}

func parseCallbackURL(input, redirectURI, state string) (url.Values, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, fmt.Errorf("empty redirect URL")
	}
	if strings.HasPrefix(input, "?") {
		input = strings.TrimSuffix(redirectURI, "?") + input
	}
	u, err := url.Parse(input)
	if err != nil {
		return nil, err
	}
	expected, err := url.Parse(redirectURI)
	if err != nil {
		return nil, err
	}
	if u.Scheme != expected.Scheme || u.Host != expected.Host || u.Path != expected.Path {
		return nil, fmt.Errorf("it does not point to %s", redirectURI)
	}
	q := u.Query()
	if q.Get("state") != state {
		return nil, fmt.Errorf("its state does not match this sign-in")
	}
	return q, nil
}

// DefaultRedirectURL derives the loopback redirect from a listen address.
func DefaultRedirectURL(bind string) (string, error) {
	host, port, err := net.SplitHostPort(bind)
	if err != nil {
		return "", fmt.Errorf("invalid callback listen address %q: %w", bind, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/callback", nil
}

func validateRedirectURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("login redirect URL must be an http loopback URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("login redirect URL must use localhost or a loopback address, got %q", host)
	}
	if u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return nil, fmt.Errorf("login redirect URL must not contain credentials, a query or a fragment")
	}
	return u, nil
}
