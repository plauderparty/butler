// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"encoding/json"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestCanonicalAliasRetainsAdvertisedOrder(t *testing.T) {
	b, _ := newMatrixTestBot(t, "http://127.0.0.1")
	roomID := id.RoomID("!aliases:test")
	content := map[string]any{
		"alias":       "#first:test",
		"alt_aliases": []string{"#second:test", "#first:test", "", "#third:test"},
	}
	raw, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	evtContent := event.Content{Raw: content, VeryRaw: raw}
	if err := evtContent.ParseRaw(event.StateCanonicalAlias); err != nil {
		t.Fatal(err)
	}
	key := ""
	b.applyStateGuarded(&event.Event{
		ID: "$aliases", RoomID: roomID, Type: event.StateCanonicalAlias, StateKey: &key, Content: evtContent,
	})
	info, ok := b.RoomInfo(roomID)
	if !ok {
		t.Fatal("room missing after alias state")
	}
	want := []id.RoomAlias{"#first:test", "#second:test", "#third:test"}
	if len(info.Aliases) != len(want) {
		t.Fatalf("aliases = %v, want %v", info.Aliases, want)
	}
	for i := range want {
		if info.Aliases[i] != want[i] {
			t.Fatalf("alias %d = %q, want %q", i, info.Aliases[i], want[i])
		}
	}
}
