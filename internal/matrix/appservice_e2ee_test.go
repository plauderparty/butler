// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"testing"
	"time"
)

func TestAppserviceE2EEInitializesDeviceThroughAppserviceLogin(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	hs.setDeviceManagement(false)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, _ := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		logins, _, _, _ := hs.counts()
		if logins > 0 && bot.CryptoReady() && bot.AppserviceStatus().Connected {
			if got := bot.DeviceID(); got != "BUTLER" {
				t.Fatalf("device ID = %q", got)
			}
			inbox, _ := bot.App().FindFirstRecordByFilter("bot_crypto_status", "id = {:id}", map[string]any{"id": "cryptostatus001"})
			if inbox == nil {
				t.Fatal("crypto status record missing")
			}
			if !inbox.GetBool("e2ee_enabled") {
				t.Fatal("crypto status not marked enabled")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("appservice E2EE did not initialise: crypto=%v status=%+v auth_error=%q",
		bot.CryptoReady(), bot.AppserviceStatus(), bot.AuthError())
}
