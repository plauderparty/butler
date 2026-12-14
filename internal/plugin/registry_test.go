// SPDX-License-Identifier: GPL-3.0-or-later

package plugin

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/pb"
)

type testPlugin struct{ manifest Manifest }

func (p testPlugin) Manifest() Manifest                    { return p.manifest }
func (p testPlugin) Register(context.Context, *Host) error { return nil }

func TestClaimInviteIsPluginAndVisibilityAware(t *testing.T) {
	r := &Registry{
		plugins: []Plugin{testPlugin{manifest: Manifest{
			Key: "calls", InviteKinds: []string{pb.RoomTypeCall}, InvitePublicOnly: true,
		}}},
		enabled: map[string]bool{"calls": true},
	}
	if key, ok := r.ClaimInvite("!call:example.org", pb.RoomTypeCall, event.JoinRulePublic, "@a:example.org"); !ok || key != "calls" {
		t.Fatalf("public call not claimed: %q %t", key, ok)
	}
	if _, ok := r.ClaimInvite("!call:example.org", pb.RoomTypeCall, event.JoinRuleInvite, "@a:example.org"); ok {
		t.Fatal("private call must not be claimed by a public-only plugin")
	}
}

func TestDisabledPluginDoesNotClaimPrivateInvite(t *testing.T) {
	r := &Registry{
		plugins: []Plugin{testPlugin{manifest: Manifest{Key: "private", InviteKinds: []string{pb.RoomTypeRoom}}}},
		enabled: map[string]bool{"private": true},
	}
	if _, ok := r.ClaimInvite("!private:example.org", pb.RoomTypeRoom, event.JoinRuleInvite, "@a:example.org"); !ok {
		t.Fatal("enabled private plugin should claim")
	}
	r.enabled["private"] = false
	if _, ok := r.ClaimInvite("!private:example.org", pb.RoomTypeRoom, event.JoinRuleInvite, "@a:example.org"); ok {
		t.Fatal("disabled plugin must not claim an invite")
	}
}

func TestClaimInvitePublicDirectoryFallback(t *testing.T) {
	r := &Registry{enabled: map[string]bool{}}
	if key, ok := r.ClaimInvite("!room:example.org", pb.RoomTypeRoom, event.JoinRulePublic, "@a:example.org"); !ok || key != "directory" {
		t.Fatalf("public room fallback = %q %t", key, ok)
	}
	if _, ok := r.ClaimInvite("!room:example.org", pb.RoomTypeRoom, event.JoinRuleInvite, "@a:example.org"); ok {
		t.Fatal("private room must not be claimed by the directory fallback")
	}
}

func TestAllowedScopes(t *testing.T) {
	r := &Registry{
		enabled: map[string]bool{"p": true},
		scopes: map[string][]scope{
			"p": {{Type: pb.ScopeSpace, ID: "!space:example.org", Enabled: true}},
		},
		scopesAt: time.Now(),
	}
	sub := events.Subscription{Plugin: "p"}
	if !r.Allowed(sub, events.Event{RoomID: "!room:example.org", SpaceIDs: []id.RoomID{"!space:example.org"}}) {
		t.Fatal("space-scoped plugin should receive event")
	}
	if r.Allowed(sub, events.Event{RoomID: "!other:example.org"}) {
		t.Fatal("event outside scope must be filtered")
	}
}
