// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"strings"
	"testing"

	"maunium.net/go/mautrix/id"
)

func TestRoomLabelNeverExposesRoomID(t *testing.T) {
	roomID := id.RoomID("!opaque-id:test")
	room := RoomInfo{RoomID: roomID, Type: RoomTypeRoom}
	if got := RoomLabel(room); got != "Unnamed room" || strings.Contains(got, string(roomID)) {
		t.Fatalf("unnamed room label = %q", got)
	}
	space := RoomInfo{RoomID: roomID, Type: RoomTypeSpace}
	if got := RoomLabel(space); got != "Unnamed Space" || strings.Contains(got, string(roomID)) {
		t.Fatalf("unnamed Space label = %q", got)
	}
	named := RoomInfo{RoomID: roomID, Name: "  Kandru\n Network  "}
	if got := RoomLabel(named); got != "Kandru Network" {
		t.Fatalf("named room label = %q", got)
	}
	aliased := RoomInfo{RoomID: roomID, Aliases: []id.RoomAlias{"#lobby:test"}}
	if got := RoomLabel(aliased); got != "#lobby:test" {
		t.Fatalf("aliased room label = %q", got)
	}
}
