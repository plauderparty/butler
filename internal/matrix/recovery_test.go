// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

func TestStartupRecoversJoinedSpacesAndChannelsAfterDatabaseReset(t *testing.T) {
	const (
		spaceID   = id.RoomID("!space:test")
		channelID = id.RoomID("!channel:test")
		butler    = "@butler:test"
	)
	var failChannel atomic.Bool
	failChannel.Store(true)

	stateFor := func(roomID id.RoomID) []map[string]any {
		if roomID == spaceID {
			return []map[string]any{
				{"type": "m.room.create", "state_key": "", "sender": "@owner:test", "event_id": "$sc", "origin_server_ts": 1,
					"content": map[string]any{"room_version": "10", "type": "m.space"}},
				{"type": "m.room.name", "state_key": "", "sender": "@owner:test", "event_id": "$sn", "origin_server_ts": 2,
					"content": map[string]any{"name": "Recovered Space"}},
				{"type": "m.room.join_rules", "state_key": "", "sender": "@owner:test", "event_id": "$sj", "origin_server_ts": 3,
					"content": map[string]any{"join_rule": "public"}},
				{"type": "m.space.child", "state_key": string(channelID), "sender": "@owner:test", "event_id": "$schid", "origin_server_ts": 4,
					"content": map[string]any{"via": []string{"test"}}},
				{"type": "m.room.member", "state_key": butler, "sender": butler, "event_id": "$sm", "origin_server_ts": 5,
					"content": map[string]any{"membership": "join"}},
			}
		}
		return []map[string]any{
			{"type": "m.room.create", "state_key": "", "sender": "@owner:test", "event_id": "$cc", "origin_server_ts": 1,
				"content": map[string]any{"room_version": "10"}},
			{"type": "m.room.name", "state_key": "", "sender": "@owner:test", "event_id": "$cn", "origin_server_ts": 2,
				"content": map[string]any{"name": "Recovered Channel"}},
			{"type": "m.room.join_rules", "state_key": "", "sender": "@owner:test", "event_id": "$cj", "origin_server_ts": 3,
				"content": map[string]any{"join_rule": "restricted", "allow": []map[string]any{{"type": "m.room_membership", "room_id": string(spaceID)}}}},
			{"type": "m.space.parent", "state_key": string(spaceID), "sender": "@owner:test", "event_id": "$cp", "origin_server_ts": 4,
				"content": map[string]any{"via": []string{"test"}, "canonical": true}},
			{"type": "m.room.member", "state_key": butler, "sender": butler, "event_id": "$cm", "origin_server_ts": 5,
				"content": map[string]any{"membership": "join"}},
		}
	}
	roomFromPath := func(path, suffix string) id.RoomID {
		trimmed := strings.TrimSuffix(path, suffix)
		parts := strings.Split(trimmed, "/")
		roomID, err := url.PathUnescape(parts[len(parts)-1])
		if err != nil {
			return id.RoomID(parts[len(parts)-1])
		}
		return id.RoomID(roomID)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(payload any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		}
		path := r.URL.Path
		switch {
		case path == "/_matrix/client/v3/register":
			writeJSON(map[string]any{"user_id": butler})
		case path == "/_matrix/client/v3/account/whoami":
			writeJSON(map[string]any{"user_id": butler, "device_id": string(testBotDeviceID)})
		case path == "/_matrix/client/v3/joined_rooms":
			writeJSON(map[string]any{"joined_rooms": []string{string(spaceID), string(channelID)}})
		case strings.HasSuffix(path, "/filter"):
			writeJSON(map[string]any{"filter_id": "1"})
		case strings.HasSuffix(path, "/sync"):
			writeJSON(map[string]any{
				"next_batch": "s1",
				"rooms": map[string]any{
					"join": map[string]any{}, "invite": map[string]any{}, "leave": map[string]any{},
				},
				"to_device":    map[string]any{"events": []any{}},
				"device_lists": map[string]any{"changed": []any{}, "left": []any{}},
				"presence":     map[string]any{"events": []any{}},
				"account_data": map[string]any{"events": []any{}},
			})
		case strings.HasSuffix(path, "/state"):
			roomID := roomFromPath(path, "/state")
			if roomID == channelID && failChannel.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				writeJSON(map[string]string{"errcode": "M_UNKNOWN", "error": "temporary state failure"})
				return
			}
			writeJSON(stateFor(roomID))
		case strings.HasSuffix(path, "/members"):
			writeJSON(map[string]any{"chunk": []map[string]any{
				{"type": "m.room.member", "state_key": butler, "sender": butler, "content": map[string]any{"membership": "join"}},
				{"type": "m.room.member", "state_key": "@alice:test", "sender": "@alice:test", "content": map[string]any{"membership": "join"}},
			}})
		default:
			writeJSON(map[string]any{})
		}
	}))
	defer server.Close()

	cfg := newAppserviceTestConfigMode(t, server.URL, false, config.EventModeTransactions)
	bot, app := newMatrixAppserviceBot(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bot.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !bot.Ready() {
		time.Sleep(20 * time.Millisecond)
	}
	if !bot.Ready() {
		t.Fatalf("bot did not become ready: connected=%v err=%q", bot.Connected(), bot.AuthError())
	}

	space, ok := bot.RoomInfo(spaceID)
	if !ok || !space.IsSpace() || space.Name != "Recovered Space" || !bot.RoomMetadataFresh(spaceID) {
		t.Fatalf("recovered space = %+v ok=%v fresh=%v", space, ok, bot.RoomMetadataFresh(spaceID))
	}
	if _, ok := bot.RoomInfo(channelID); !ok {
		t.Fatal("joined channel was not registered in the room cache")
	}
	if bot.RoomMetadataFresh(channelID) {
		t.Fatal("channel with failed metadata hydration must be stale")
	}
	if _, err := app.FindFirstRecordByFilter(pb.CollectionRooms,
		pb.Eq(pb.FieldRoomID, "id"), map[string]any{"id": string(spaceID)}); err != nil {
		t.Fatalf("recovered space was not persisted: %v", err)
	}

	// Retrying stale metadata recovers the room once the homeserver responds.
	failChannel.Store(false)
	bot.refreshStaleRoomMetadata(ctx)
	if !bot.RoomMetadataFresh(channelID) {
		t.Fatal("channel did not become fresh after metadata retry")
	}
	channel, ok := bot.RoomInfo(channelID)
	if !ok || channel.JoinRules.Rule != event.JoinRuleRestricted || len(channel.JoinRules.Allows) != 1 || channel.JoinRules.Allows[0] != spaceID {
		t.Fatalf("recovered channel = %+v ok=%v", channel, ok)
	}
}
