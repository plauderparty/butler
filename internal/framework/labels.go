// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"github.com/plauderparty/butler/internal/plaintext"
)

const maxRoomLabelRunes = 80

// KindLabel is the neutral fallback label for an unnamed or unknown room/Space.
func KindLabel(kind Kind) string {
	if kind == KindSpace {
		return "Unnamed Space"
	}
	return "Unnamed room"
}

// RoomLabel returns the human-facing label for a room or Space without ever
// falling back to the opaque Matrix room ID. It prefers the room name, then a
// readable canonical alias, and finally the kind fallback label.
func RoomLabel(info RoomInfo) string {
	label := plaintext.Collapse(info.Name)
	if label == "" {
		label = plaintext.Collapse(string(info.CanonicalAlias()))
	}
	if label == "" {
		if info.IsSpace() {
			return KindLabel(KindSpace)
		}
		return KindLabel(KindRoom)
	}
	if len([]rune(label)) > maxRoomLabelRunes {
		label = plaintext.Truncate(label, maxRoomLabelRunes-1) + "…"
	}
	return label
}
