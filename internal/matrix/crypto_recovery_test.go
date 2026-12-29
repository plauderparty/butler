// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func seedStaleBotDevice(hs *fakeCryptoHomeserver) {
	hs.seedDeviceKeys(testBotUserID, testBotDeviceID, mautrix.DeviceKeys{
		UserID:     testBotUserID,
		DeviceID:   testBotDeviceID,
		Algorithms: []id.Algorithm{id.AlgorithmOlmV1, id.AlgorithmMegolmV1},
		Keys: mautrix.KeyMap{
			id.NewDeviceKeyID(id.KeyAlgorithmEd25519, testBotDeviceID):    "stale-ed25519",
			id.NewDeviceKeyID(id.KeyAlgorithmCurve25519, testBotDeviceID): "stale-curve25519",
		},
	})
}

func requireDatabaseOpen(t *testing.T, bot *Bot, when string) {
	t.Helper()
	db := bot.mdb.Database()
	if db == nil {
		t.Fatalf("shared mautrix database handle is nil %s", when)
	}
	if err := db.RawDB.PingContext(context.Background()); err != nil {
		t.Fatalf("shared mautrix database is closed %s: %v", when, err)
	}
}

func TestFreshCryptoStoreReplacesStaleDeviceIdentity(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	seedStaleBotDevice(hs)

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
		if bot.CryptoReady() && bot.Connected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !bot.CryptoReady() || !bot.Connected() {
		t.Fatalf("bot did not initialise after fresh crypto store: crypto=%v connected=%v err=%q",
			bot.CryptoReady(), bot.Connected(), bot.AuthError())
	}

	logins, deletes, creates, uploads := hs.counts()
	if deletes != 1 {
		t.Fatalf("stale device deletions = %d, want 1", deletes)
	}
	if creates != 1 {
		t.Fatalf("replacement device creations = %d, want 1", creates)
	}
	if logins != 0 {
		t.Fatalf("appservice device logins = %d, want 0 with MSC4190 device management", logins)
	}
	if uploads == 0 {
		t.Fatal("replacement device keys were not uploaded")
	}
	keys, ok := hs.deviceKeys(testBotUserID, testBotDeviceID)
	if !ok {
		t.Fatal("replacement device keys missing on homeserver")
	}
	if keys.Keys.GetEd25519(testBotDeviceID) == "stale-ed25519" ||
		keys.Keys.GetCurve25519(testBotDeviceID) == "stale-curve25519" {
		t.Fatal("stale homeserver device keys were not replaced")
	}
	own := bot.Crypto().Machine().OwnIdentity()
	if got := string(own.SigningKey); keys.Keys.GetEd25519(testBotDeviceID) != id.Ed25519(got) {
		t.Fatalf("uploaded signing key = %q, want local %q", keys.Keys.GetEd25519(testBotDeviceID), got)
	}
	if got := string(own.IdentityKey); keys.Keys.GetCurve25519(testBotDeviceID) != id.Curve25519(got) {
		t.Fatalf("uploaded identity key = %q, want local %q", keys.Keys.GetCurve25519(testBotDeviceID), got)
	}
	if got := bot.DeviceID(); got != testBotDeviceID {
		t.Fatalf("device ID changed to %q, want %q", got, testBotDeviceID)
	}
	if got := hs.oneTimeKeyCount(testBotUserID, testBotDeviceID); got == 0 {
		t.Fatal("replacement device did not upload one-time keys")
	}

	requireDatabaseOpen(t, bot, "while connected")
	bot.Stop()
	requireDatabaseOpen(t, bot, "after stopping crypto")
}

func TestFreshCryptoStoreFallsBackToLoginWhenDeviceManagementUnavailable(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	hs.setDeviceManagement(false)
	seedStaleBotDevice(hs)
	hs.seedOneTimeKey(testBotUserID, testBotDeviceID, id.NewKeyID(id.KeyAlgorithmSignedCurve25519, "stale"))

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
		if bot.CryptoReady() && bot.Connected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !bot.CryptoReady() || !bot.Connected() {
		t.Fatalf("bot did not initialise with legacy fallback: crypto=%v connected=%v err=%q",
			bot.CryptoReady(), bot.Connected(), bot.AuthError())
	}

	logins, deletes, creates, uploads := hs.counts()
	if logins != 1 {
		t.Fatalf("appservice device logins = %d, want 1", logins)
	}
	if deletes != 0 || creates != 0 {
		t.Fatalf("device delete/create = %d/%d, want 0/0 in login fallback", deletes, creates)
	}
	if uploads == 0 {
		t.Fatal("replacement device keys were not uploaded in login fallback")
	}
	if hs.claimCount() == 0 {
		t.Fatal("stale one-time keys were not drained before replacing device keys")
	}
	keys, ok := hs.deviceKeys(testBotUserID, testBotDeviceID)
	if !ok {
		t.Fatal("replacement device keys missing on homeserver")
	}
	own := bot.Crypto().Machine().OwnIdentity()
	if got := keys.Keys.GetEd25519(testBotDeviceID); got != own.SigningKey {
		t.Fatalf("uploaded signing key = %q, want local %q", got, own.SigningKey)
	}
	if got := bot.DeviceID(); got != testBotDeviceID {
		t.Fatalf("device ID changed to %q, want %q", got, testBotDeviceID)
	}
	requireDatabaseOpen(t, bot, "after login fallback")
}

func TestCryptoInitFailureAndReconnectKeepSharedDatabaseOpen(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, _ := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Appservice().Start(ctx); err != nil {
		t.Fatalf("start appservice: %v", err)
	}
	defer bot.Appservice().Stop()

	newClient := func() *mautrix.Client {
		cli := bot.Appservice().NewClient(cfg.Matrix.SyncTimeout)
		cli.DeviceID = id.DeviceID(cfg.Matrix.DeviceID)
		cli.Store = newPersistentSyncStore(bot.app)
		return cli
	}

	hs.failUpload.Store(true)
	if err := bot.initCrypto(ctx, newClient()); err == nil {
		t.Fatal("expected initial crypto setup to fail while key upload is unavailable")
	}
	requireDatabaseOpen(t, bot, "after failed crypto initialisation")

	hs.failUpload.Store(false)
	if err := bot.initCrypto(ctx, newClient()); err != nil {
		t.Fatalf("retry crypto initialisation on same database: %v", err)
	}
	if !bot.CryptoReady() {
		t.Fatal("crypto did not become ready after retry")
	}
	requireDatabaseOpen(t, bot, "after successful retry")

	bot.closeCrypto()
	requireDatabaseOpen(t, bot, "after closing crypto helper")
	if err := bot.initCrypto(ctx, newClient()); err != nil {
		t.Fatalf("crypto reinitialisation after close: %v", err)
	}
	if !bot.CryptoReady() {
		t.Fatal("crypto did not become ready after reconnect")
	}
	requireDatabaseOpen(t, bot, "after reconnect")
}

func TestDecryptErrorIgnoresEventsFromBeforeCryptoReset(t *testing.T) {
	resetAt := time.Now()
	var oldLogs testLogBuffer
	oldBot := &Bot{log: zerolog.New(&oldLogs).Level(zerolog.DebugLevel)}
	oldEvt := &event.Event{
		ID:        "$old",
		RoomID:    "!room:test",
		Sender:    "@alice:test",
		Timestamp: resetAt.Add(-time.Minute).UnixMilli(),
	}
	oldBot.handleDecryptError(oldEvt, errors.New("missing megolm session"), resetAt)
	if strings.Contains(oldLogs.String(), `"level":"warn"`) {
		t.Fatalf("old undecryptable event produced a warning: %s", oldLogs.String())
	}
	if !strings.Contains(oldLogs.String(), "ignoring undecryptable event from before local E2EE state reset") {
		t.Fatalf("old undecryptable event was not logged as ignored: %s", oldLogs.String())
	}

	var newLogs testLogBuffer
	newBot := &Bot{log: zerolog.New(&newLogs).Level(zerolog.DebugLevel)}
	newEvt := &event.Event{
		ID:        "$new",
		RoomID:    "!room:test",
		Sender:    "@alice:test",
		Timestamp: resetAt.Add(time.Minute).UnixMilli(),
	}
	newBot.handleDecryptError(newEvt, errors.New("missing megolm session"), resetAt)
	if !strings.Contains(newLogs.String(), "failed to decrypt event") ||
		!strings.Contains(newLogs.String(), `"level":"warn"`) {
		t.Fatalf("current undecryptable event was not warned: %s", newLogs.String())
	}
}
