// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/config"
)

func TestTransactionModeProcessesPushedEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON := func(payload any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		}
		switch r.URL.Path {
		case "/_matrix/client/v3/register":
			writeJSON(map[string]any{"user_id": "@butler:test"})
		case "/_matrix/client/v3/account/whoami":
			writeJSON(map[string]any{"user_id": "@butler:test"})
		case "/_matrix/client/v3/joined_rooms":
			writeJSON(map[string]any{"joined_rooms": []string{}})
		case "/_matrix/client/v3/user/@butler:test/filter":
			writeJSON(map[string]any{"filter_id": "1"})
		case "/_matrix/client/v3/sync":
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
		default:
			writeJSON(map[string]any{})
		}
	}))
	defer server.Close()

	cfg := newAppserviceTestConfigMode(t, server.URL, false, config.EventModeTransactions)
	bot, _ := newMatrixAppserviceBot(t, cfg)
	sink := &recordingSink{ch: make(chan *event.Event, 4)}
	bot.SetSink(sink)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bot.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if bot.Connected() && bot.TransactionsReady() && !bot.LastSync().IsZero() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !bot.Connected() || !bot.TransactionsReady() || bot.LastSync().IsZero() {
		t.Fatalf("transaction bot did not catch up: connected=%v ready=%v sync=%v err=%q",
			bot.Connected(), bot.TransactionsReady(), bot.LastSync(), bot.AuthError())
	}

	reg, err := appservice.LoadRegistration(cfg.Matrix.AppserviceRegistration, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !reg.EphemeralEvents || !reg.MSC3202 || reg.SoruEphemeralEvents {
		t.Fatalf("transaction registration must use MSC2409 receive_ephemeral and MSC3202 only: %+v", reg)
	}
	socketPath := strings.TrimPrefix(cfg.Matrix.AppserviceURL, "unix://")
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}
	payload := `{"events":[{"type":"m.room.message","room_id":"!tx:test","sender":"@alice:test","event_id":"$live","origin_server_ts":1000,"content":{"msgtype":"m.text","body":"hello"}}]}`
	req, err := http.NewRequest(http.MethodPut, "http://appservice/_matrix/app/v1/transactions/live1", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+reg.ServerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("transaction status = %d body=%s", resp.StatusCode, body)
	}
	select {
	case evt := <-sink.ch:
		if evt.ID != "$live" {
			t.Fatalf("delivered event %s, want $live", evt.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transaction event was not delivered to the bot handler")
	}

	// Stable MSC4354 sticky fields in appservice transactions are adapted for
	// protocol client and validated against stable MatrixRTC slot state.
	rtcPayload := `{"events":[
		{"type":"m.room.member","room_id":"!rtc:test","sender":"@alice:test","state_key":"@alice:test","origin_server_ts":1001,"event_id":"$mc","content":{"membership":"join","displayname":"Alice"}},
		{"type":"m.rtc.slot","room_id":"!rtc:test","sender":"@admin:test","state_key":"m.call#room","origin_server_ts":1002,"event_id":"$slot","content":{"status":"open","application":{"type":"m.call"}}},
		{"type":"m.rtc.member","room_id":"!rtc:test","sender":"@alice:test","origin_server_ts":1003,"event_id":"$rtc","sticky":{"duration_ms":600000},"unsigned":{"sticky_duration_remaining_ms":600000},"content":{"slot_id":"m.call#room","sticky_key":"m1","application":{"type":"m.call"},"member":{"id":"m1","membership":"join"}}}
	]}`
	rtcReq, err := http.NewRequest(http.MethodPut, "http://appservice/_matrix/app/v1/transactions/live2", strings.NewReader(rtcPayload))
	if err != nil {
		t.Fatal(err)
	}
	rtcReq.Header.Set("Authorization", "Bearer "+reg.ServerToken)
	rtcReq.Header.Set("Content-Type", "application/json")
	rtcResp, err := client.Do(rtcReq)
	if err != nil {
		t.Fatal(err)
	}
	rtcBody, _ := io.ReadAll(rtcResp.Body)
	_ = rtcResp.Body.Close()
	if rtcResp.StatusCode != http.StatusOK {
		t.Fatalf("RTC transaction status = %d body=%s", rtcResp.StatusCode, rtcBody)
	}
	active := bot.ActiveCallMembers(id.RoomID("!rtc:test"), time.Now())
	if len(active) != 1 {
		t.Fatalf("RTC transaction participants = %+v", active)
	}

	// Tuwunel/Element Call emit the pre-standard sticky field names and the
	// unstable slot event type; transactions must accept them as-is.
	oldRTCPayload := `{"events":[
		{"type":"m.room.member","room_id":"!rtc-old:test","sender":"@alice:test","state_key":"@alice:test","origin_server_ts":2001,"event_id":"$mc-old","content":{"membership":"join","displayname":"Alice"}},
		{"type":"org.matrix.msc4143.rtc.slot","room_id":"!rtc-old:test","sender":"@admin:test","state_key":"m.call#ROOM","origin_server_ts":2002,"event_id":"$slot-old","content":{"status":"open","application":{"type":"m.call"}}},
		{"type":"m.rtc.member","room_id":"!rtc-old:test","sender":"@alice:test","origin_server_ts":2003,"event_id":"$rtc-old","msc4354_sticky":{"duration_ms":600000},"unsigned":{"msc4354_sticky_duration_ttl_ms":300000},"content":{"slot_id":"m.call#ROOM","msc4354_sticky_key":"m-old","application":{"type":"m.call"},"member":{"user_id":"@alice:test","device_id":"DEVICE","id":"m-old","membership":"join"}}}
	]}`
	oldRTCReq, err := http.NewRequest(http.MethodPut, "http://appservice/_matrix/app/v1/transactions/live3", strings.NewReader(oldRTCPayload))
	if err != nil {
		t.Fatal(err)
	}
	oldRTCReq.Header.Set("Authorization", "Bearer "+reg.ServerToken)
	oldRTCReq.Header.Set("Content-Type", "application/json")
	oldRTCResp, err := client.Do(oldRTCReq)
	if err != nil {
		t.Fatal(err)
	}
	oldRTCBody, _ := io.ReadAll(oldRTCResp.Body)
	_ = oldRTCResp.Body.Close()
	if oldRTCResp.StatusCode != http.StatusOK {
		t.Fatalf("old RTC transaction status = %d body=%s", oldRTCResp.StatusCode, oldRTCBody)
	}
	if active := bot.ActiveCallMembers(id.RoomID("!rtc-old:test"), time.Now()); len(active) != 1 {
		t.Fatalf("old-wire MatrixRTC transaction participants = %+v", active)
	}
}
