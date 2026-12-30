// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/features/botfollow"
	"github.com/plauderparty/butler/internal/features/channelpolicy"
	"github.com/plauderparty/butler/internal/features/memberfollow"
	"github.com/plauderparty/butler/internal/features/moderation"
	"github.com/plauderparty/butler/internal/features/publicdirectory"
	"github.com/plauderparty/butler/internal/features/reminder"
	"github.com/plauderparty/butler/internal/features/spacecleanup"
	"github.com/plauderparty/butler/internal/features/spacelinks"
	"github.com/plauderparty/butler/internal/features/voicerooms"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/publicsite"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

func TestProductionCommandsRegisterWithSharedGroups(t *testing.T) {
	fx := testsupport.NewBot(t)
	log := zerolog.Nop()
	reg := framework.NewRegistry()
	features := []framework.Feature{
		botfollow.New(), memberfollow.New(), moderation.New(), spacecleanup.New(), spacelinks.New(), channelpolicy.New(),
		voicerooms.New(8), reminder.New(), publicdirectory.New(publicsite.New(fx.Bot, t.TempDir(), log)),
	}
	for _, feature := range features {
		if err := reg.Add(feature); err != nil {
			t.Fatal(err)
		}
	}
	bus := events.New(log, 8)
	if err := reg.RegisterAll(fx.Bot, spaces.New(fx.Bot, log), forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatalf("register production commands: %v", err)
	}

	tests := []struct {
		input string
		id    string
	}{
		{"space room list", "space/room/list"},
		{"space subspace remove", "space/subspace/remove"},
		{"space bot enable", "space/bot/enable"},
		{"space member join", "space/member/join"},
		{"space member", "space/member/join"},
		{"space cleanup scan", "space/cleanup/scan"},
		{"space voice setup", "space/voice/setup"},
		{"voice room create", "voice/room/create"},
		{"voice room", "voice/room/create"},
		{"voice room mine", "voice/room/mine"},
		{"directory entry status", "directory/entry/status"},
		{"channel policy allow", "channel/policy/allow"},
		{"reminder set", "reminder/set"},
		{"reminder", "reminder/set"},
	}
	for _, tc := range tests {
		tokens := strings.Fields(tc.input)
		spec, _, _, ok := reg.MatchCommand(tokens)
		if !ok {
			if group, groupOK := reg.MatchGroup(tokens); groupOK {
				spec, _, ok = reg.DefaultCommandAt(group)
			}
		}
		if !ok || spec.ID() != tc.id {
			t.Fatalf("%q resolved to %q ok=%v, want %s", tc.input, spec.ID(), ok, tc.id)
		}
	}
	for _, old := range []string{"bot-follow enable", "voice-rooms setup", "timer set", "timers set", "space-links list"} {
		if spec, _, _, ok := reg.MatchCommand(strings.Fields(old)); ok {
			t.Fatalf("removed legacy path %q unexpectedly resolved to %q", old, spec.ID())
		}
	}
}
