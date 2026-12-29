// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrixid validates Matrix identifiers, resolves their homeserver
// parts and extracts identifiers from matrix: URIs and matrix.to links.
package matrixid

import (
	"net/url"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/id"
)

// Kind classifies a Matrix identifier.
type Kind uint8

const (
	KindUnknown Kind = iota
	KindRoomAlias
	KindRoomID
	KindUserID
)

// Identifier is a validated Matrix room alias, room ID or user ID.
type Identifier struct {
	Kind   Kind
	Raw    string
	Server string
}

// Parse validates raw as a complete Matrix identifier and splits its
// localpart and homeserver (including an optional port). Matrix room IDs may
// omit the homeserver part; Server is then empty. Room aliases and user IDs
// still require a homeserver.
func Parse(raw string) (Identifier, bool) {
	if len(raw) < 2 {
		return Identifier{}, false
	}
	var kind Kind
	switch raw[0] {
	case '#':
		kind = KindRoomAlias
	case '!':
		kind = KindRoomID
	case '@':
		kind = KindUserID
	default:
		return Identifier{}, false
	}
	rest := raw[1:]
	local, server, hasServer := strings.Cut(rest, ":")
	if !hasServer {
		if kind != KindRoomID {
			return Identifier{}, false
		}
	} else if local == "" || server == "" {
		return Identifier{}, false
	}
	for _, r := range local {
		if unicode.IsSpace(r) || unicode.IsControl(r) || (kind == KindUserID && r == '@') {
			return Identifier{}, false
		}
	}
	if hasServer && !id.ValidateServerName(server) {
		return Identifier{}, false
	}
	return Identifier{Kind: kind, Raw: raw, Server: server}, true
}

// ServerName returns the homeserver of a valid Matrix identifier, including
// an optional port, or an empty string when raw is malformed or has no
// homeserver part (as with serverless room IDs).
func ServerName(raw string) string {
	identifier, ok := Parse(raw)
	if !ok {
		return ""
	}
	return identifier.Server
}

// NormalizeUserID accepts a full MXID, an @localpart with the default server,
// or a bare localpart or localpart:server. When the server is omitted, the
// supplied default server is used.
func NormalizeUserID(raw, defaultServer string) (id.UserID, bool) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "@")
	if raw == "" {
		return "", false
	}
	candidate := raw
	if !strings.ContainsRune(raw, ':') {
		candidate = raw + ":" + defaultServer
	}
	identifier, ok := Parse("@" + candidate)
	if !ok || identifier.Kind != KindUserID {
		return "", false
	}
	return id.UserID(identifier.Raw), true
}

// UniqueServerNames returns trimmed, non-empty server names in first-seen
// order with duplicates removed.
func UniqueServerNames(servers []string) []string {
	if len(servers) == 0 {
		return nil
	}
	out := make([]string, 0, len(servers))
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		if _, ok := seen[server]; ok {
			continue
		}
		seen[server] = struct{}{}
		out = append(out, server)
	}
	return out
}

// FromLink resolves a matrix: URI or http(s) matrix.to link to its primary
// Matrix room alias, room ID or user ID. Event suffixes are ignored because
// command arguments address the containing room or user.
func FromLink(href string) (string, bool) {
	href = strings.TrimSpace(href)
	if href == "" {
		return "", false
	}
	parsed, err := url.Parse(href)
	if err != nil {
		return "", false
	}
	var uri *id.MatrixURI
	switch strings.ToLower(parsed.Scheme) {
	case "matrix":
		parsed.Scheme = "matrix"
		uri, err = id.ProcessMatrixURI(parsed)
	case "http", "https":
		if !strings.EqualFold(parsed.Hostname(), "matrix.to") {
			return "", false
		}
		uri, err = id.ProcessMatrixToURL(parsed)
	default:
		return "", false
	}
	if err != nil || uri == nil {
		return "", false
	}
	for _, candidate := range []string{
		string(uri.RoomAlias()),
		string(uri.RoomID()),
		string(uri.UserID()),
	} {
		if candidate == "" {
			continue
		}
		if _, ok := Parse(candidate); ok {
			return candidate, true
		}
	}
	return "", false
}
