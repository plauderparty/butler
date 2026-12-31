// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"encoding/json"
)

const (
	markerType    = "de.plauderparty.butler.auto_voice_channel"
	markerVersion = 1
)

// roomMarker is placed in a room's initial state. It is the immutable identity
// of a managed channel; display names, parents and order are observations and
// may be changed manually by the owner.
type roomMarker struct {
	Version int    `json:"version"`
	Ladder  string `json:"ladder"`
	Number  int    `json:"number"`
}

func (m roomMarker) content() map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func parseMarker(content map[string]any) (roomMarker, bool) {
	if content == nil {
		return roomMarker{}, false
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return roomMarker{}, false
	}
	var m roomMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return roomMarker{}, false
	}
	if m.Version != markerVersion || m.Ladder == "" || m.Number < 1 || m.Number > maxNumber {
		return roomMarker{}, false
	}
	return m, true
}
