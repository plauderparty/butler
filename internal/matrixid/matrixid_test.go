// SPDX-License-Identifier: GPL-3.0-or-later

package matrixid

import (
	"slices"
	"testing"
)

func TestParseIdentifiers(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		want       Kind
		wantServer string
		ok         bool
	}{
		{"alias", "#kandru:plauder.party", KindRoomAlias, "plauder.party", true},
		{"alias with port", "#kandru:plauder.party:8448", KindRoomAlias, "plauder.party:8448", true},
		{"alias uppercase localpart", "#Kandru.Network:plauder.party", KindRoomAlias, "plauder.party", true},
		{"alias missing server", "#Kandru.Network", KindUnknown, "", false},
		{"alias empty localpart", "#:plauder.party", KindUnknown, "", false},
		{"alias empty server", "#kandru:", KindUnknown, "", false},
		{"alias space", "#kan dru:plauder.party", KindUnknown, "", false},
		{"alias bad server", "#kandru:bad/server", KindUnknown, "", false},
		{"room ID", "!room:plauder.party", KindRoomID, "plauder.party", true},
		{"serverless room ID", "!opaque-room_123", KindRoomID, "", true},
		{"room ID bare sigil", "!", KindUnknown, "", false},
		{"room ID empty localpart", "!:plauder.party", KindUnknown, "", false},
		{"room ID empty server", "!room:", KindUnknown, "", false},
		{"room ID whitespace", "!bad room", KindUnknown, "", false},
		{"room ID control", "!bad\x00room", KindUnknown, "", false},
		{"room ID bad server", "!room:bad/server", KindUnknown, "", false},
		{"user ID", "@kalle:plauder.party", KindUserID, "plauder.party", true},
		{"user ID missing server", "@kalle", KindUnknown, "", false},
		{"user ID extra at", "@ka@lle:plauder.party", KindUnknown, "", false},
		{"unknown sigil", "$event:plauder.party", KindUnknown, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Parse(tc.raw)
			if ok != tc.ok || got.Kind != tc.want || got.Server != tc.wantServer {
				t.Fatalf("Parse(%q) = %+v, %v; want kind=%v server=%q ok=%v", tc.raw, got, ok, tc.want, tc.wantServer, tc.ok)
			}
		})
	}
}

func TestServerName(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"#kandru:plauder.party", "plauder.party"},
		{"!room:plauder.party:8448", "plauder.party:8448"},
		{"!serverless-room", ""},
		{"@kalle:plauder.party", "plauder.party"},
		{"#malformed", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ServerName(tc.raw); got != tc.want {
			t.Errorf("ServerName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestNormalizeUserID(t *testing.T) {
	cases := []struct {
		raw, server, want string
		ok                bool
	}{
		{"kalle", "plauder.party", "@kalle:plauder.party", true},
		{"@kalle", "plauder.party", "@kalle:plauder.party", true},
		{"@kalle:plauder.party", "ignored", "@kalle:plauder.party", true},
		{"kalle:other.org", "plauder.party", "@kalle:other.org", true},
		{"", "plauder.party", "", false},
		{"@", "plauder.party", "", false},
		{"kalle:", "plauder.party", "", false},
		{"ka@lle", "plauder.party", "", false},
		{"kalle", "", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeUserID(tc.raw, tc.server)
		if ok != tc.ok || string(got) != tc.want {
			t.Errorf("NormalizeUserID(%q, %q) = %q, %v; want %q, %v", tc.raw, tc.server, got, ok, tc.want, tc.ok)
		}
	}
}

func TestUniqueServerNames(t *testing.T) {
	got := UniqueServerNames([]string{" remote.test ", "", "other.test", "remote.test", "   "})
	if want := []string{"remote.test", "other.test"}; !slices.Equal(got, want) {
		t.Fatalf("UniqueServerNames() = %#v, want %#v", got, want)
	}
	if got := UniqueServerNames(nil); got != nil {
		t.Fatalf("UniqueServerNames(nil) = %#v, want nil", got)
	}
}

func TestFromLink(t *testing.T) {
	cases := []struct {
		name string
		href string
		want string
		ok   bool
	}{
		{"matrix alias", "matrix:r/kandru:plauder.party", "#kandru:plauder.party", true},
		{"matrix encoded alias", "matrix:r/kandru%3Aplauder.party", "#kandru:plauder.party", true},
		{"matrix room ID with via", "matrix:roomid/room:example.org?via=example.org", "!room:example.org", true},
		{"matrix serverless room ID", "matrix:roomid/opaque-room", "!opaque-room", true},
		{"matrix event link", "matrix:roomid/room:example.org/e/eventid?via=example.org", "!room:example.org", true},
		{"matrix user", "matrix:u/kalle:plauder.party", "@kalle:plauder.party", true},
		{"matrix.to alias", "https://matrix.to/#/#kandru:plauder.party", "#kandru:plauder.party", true},
		{"matrix.to encoded alias", "https://matrix.to/#/%23kandru%3Aplauder.party", "#kandru:plauder.party", true},
		{"matrix.to room ID with via", "https://matrix.to/#/!room:example.org?via=example.org", "!room:example.org", true},
		{"matrix.to serverless room ID", "https://matrix.to/#/!opaque-room", "!opaque-room", true},
		{"matrix.to user", "https://matrix.to/#/@kalle:plauder.party", "@kalle:plauder.party", true},
		{"matrix.to event", "https://matrix.to/#/!room:example.org/$event?via=example.org", "!room:example.org", true},
		{"deep link host", "https://deep.matrix.to/#/#kandru:plauder.party", "", false},
		{"spoofed host", "https://evilmatrix.to/#/#kandru:plauder.party", "", false},
		{"unsupported scheme", "ftp://matrix.to/#/#kandru:plauder.party", "", false},
		{"malformed URI", "matrix:r/kandru", "", false},
		{"malformed matrix.to", "https://matrix.to/#/#kandru", "", false},
		{"ordinary link", "https://example.org/#kandru:plauder.party", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := FromLink(tc.href)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("FromLink(%q) = %q, %v; want %q, %v", tc.href, got, ok, tc.want, tc.ok)
			}
		})
	}
}
