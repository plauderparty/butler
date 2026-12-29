// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"testing"

	"maunium.net/go/mautrix/event"
)

func TestFoldRoomAvatarStateTracksMediaAndEvent(t *testing.T) {
	evt := testStateEvent("!room:test", "@alice:test", "", event.StateRoomAvatar, map[string]any{
		"url": "mxc://test/avatar-one",
	}, 1)
	evt.ID = "$avatar-one"
	evt.Content.Parsed = &event.RoomAvatarEventContent{URL: "mxc://test/avatar-one"}
	info := &RoomInfo{}
	dirty, _ := (&Bot{}).foldStateEvent(info, evt, "")
	if !dirty || info.AvatarURL != "mxc://test/avatar-one" {
		t.Fatalf("avatar state = %q, dirty=%v", info.AvatarURL, dirty)
	}
	clear := testStateEvent("!room:test", "@alice:test", "", event.StateRoomAvatar, map[string]any{}, 2)
	clear.Content.Parsed = &event.RoomAvatarEventContent{}
	(&Bot{}).foldStateEvent(info, clear, "")
	if info.AvatarURL != "" {
		t.Fatalf("cleared avatar state = %q", info.AvatarURL)
	}
}
