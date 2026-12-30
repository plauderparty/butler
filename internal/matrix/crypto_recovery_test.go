// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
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

func waitForCryptoConnection(t *testing.T, bot *Bot) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if bot.CryptoReady() && bot.Connected() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("bot did not initialise crypto: crypto=%v connected=%v err=%q",
		bot.CryptoReady(), bot.Connected(), bot.AuthError())
}

func cryptoStatusRecord(t *testing.T, app core.App) *core.Record {
	t.Helper()
	rec, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID)
	if err != nil {
		t.Fatalf("load crypto status: %v", err)
	}
	return rec
}

func persistedCryptoDeviceID(t *testing.T, app core.App) id.DeviceID {
	t.Helper()
	deviceID := id.DeviceID(cryptoStatusRecord(t, app).GetString(pb.FieldDeviceID))
	if deviceID == "" {
		t.Fatal("crypto status has no persisted device ID")
	}
	return deviceID
}

func requireGeneratedDeviceID(t *testing.T, deviceID id.DeviceID) {
	t.Helper()
	if len(deviceID) != 16 {
		t.Fatalf("generated device ID %q has length %d, want 16", deviceID, len(deviceID))
	}
	for _, char := range deviceID {
		if (char < 'A' || char > 'Z') && (char < '2' || char > '7') {
			t.Fatalf("generated device ID %q contains unexpected character %q", deviceID, char)
		}
	}
}

func newDirectCryptoClient(bot *Bot) *mautrix.Client {
	cli := bot.Appservice().NewClient(bot.cfg.Matrix.SyncTimeout)
	cli.Store = newPersistentSyncStore(bot.app)
	return cli
}

func TestFreshCryptoStoreGeneratesRandomDeviceIdentity(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	seedStaleBotDevice(hs)

	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, app := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer bot.Stop()
	waitForCryptoConnection(t, bot)

	deviceID := persistedCryptoDeviceID(t, app)
	requireGeneratedDeviceID(t, deviceID)
	if deviceID == testBotDeviceID {
		t.Fatalf("fresh crypto store reused stale device ID %q", deviceID)
	}
	if got := bot.Client().DeviceID; got != deviceID {
		t.Fatalf("client device ID = %q, want persisted %q", got, deviceID)
	}
	rec := cryptoStatusRecord(t, app)
	if !rec.GetBool(pb.FieldE2EEEnabled) || rec.GetString(pb.FieldFingerprint) == "" {
		t.Fatalf("crypto status was not updated after initialisation: %+v", rec)
	}

	deletes, creates, uploads := hs.counts()
	if deletes != 1 {
		t.Fatalf("stale device deletions = %d, want 1", deletes)
	}
	if creates != 1 {
		t.Fatalf("device creations = %d, want 1", creates)
	}
	if uploads == 0 {
		t.Fatal("replacement device keys were not uploaded")
	}
	if _, ok := hs.deviceKeys(testBotUserID, testBotDeviceID); ok {
		t.Fatal("stale homeserver device keys survived the fresh start")
	}
	keys, ok := hs.deviceKeys(testBotUserID, deviceID)
	if !ok {
		t.Fatal("generated device keys missing on homeserver")
	}
	own := bot.Crypto().Machine().OwnIdentity()
	if got := string(own.SigningKey); keys.Keys.GetEd25519(deviceID) != id.Ed25519(got) {
		t.Fatalf("uploaded signing key = %q, want local %q", keys.Keys.GetEd25519(deviceID), got)
	}
	if got := string(own.IdentityKey); keys.Keys.GetCurve25519(deviceID) != id.Curve25519(got) {
		t.Fatalf("uploaded identity key = %q, want local %q", keys.Keys.GetCurve25519(deviceID), got)
	}
	if got := hs.oneTimeKeyCount(testBotUserID, deviceID); got == 0 {
		t.Fatal("replacement device did not upload one-time keys")
	}

	requireDatabaseOpen(t, bot, "while connected")
	bot.Stop()
	requireDatabaseOpen(t, bot, "after stopping crypto")
}

func TestCryptoIdentityPersistsAndRowDeletionRotates(t *testing.T) {
	ctx := context.Background()
	hs := newFakeCryptoHomeserver(t)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, app := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)

	startCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := bot.Appservice().Start(startCtx); err != nil {
		t.Fatalf("start appservice: %v", err)
	}
	defer bot.Appservice().Stop()

	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	firstID := persistedCryptoDeviceID(t, app)
	requireGeneratedDeviceID(t, firstID)
	_, createsBefore, uploadsBefore := hs.counts()
	bot.closeCrypto()

	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("restart crypto init: %v", err)
	}
	if got := persistedCryptoDeviceID(t, app); got != firstID {
		t.Fatalf("restart changed device ID to %q, want %q", got, firstID)
	}
	deletesAfter, createsAfter, uploadsAfter := hs.counts()
	if createsAfter != createsBefore || deletesAfter != 0 || uploadsAfter < uploadsBefore {
		t.Fatalf("normal restart unexpectedly rotated identity: deletes=%d creates %d->%d uploads %d->%d",
			deletesAfter, createsBefore, createsAfter, uploadsBefore, uploadsAfter)
	}
	bot.closeCrypto()

	if _, err := bot.mdb.Database().RawDB.ExecContext(ctx,
		"INSERT INTO crypto_secrets (account_id, name, secret) VALUES ('', 'wipe-marker', ?)",
		[]byte("old-state")); err != nil {
		t.Fatalf("seed crypto state marker: %v", err)
	}
	rec := cryptoStatusRecord(t, app)
	if err := app.Delete(rec); err != nil {
		t.Fatalf("delete crypto status row: %v", err)
	}
	// Row deletion must still remove the known local device when listing
	// homeserver devices is temporarily unavailable.
	hs.failListDevice.Store(true)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("crypto init after row deletion: %v", err)
	}
	hs.failListDevice.Store(false)
	rotatedID := persistedCryptoDeviceID(t, app)
	requireGeneratedDeviceID(t, rotatedID)
	if rotatedID == firstID {
		t.Fatalf("row deletion reused device ID %q", rotatedID)
	}
	if _, ok := hs.deviceKeys(testBotUserID, firstID); ok {
		t.Fatal("old device keys remained on homeserver after row deletion")
	}
	if _, ok := hs.deviceKeys(testBotUserID, rotatedID); !ok {
		t.Fatal("new device keys were not uploaded after row deletion")
	}
	deletesRotated, createsRotated, uploadsRotated := hs.counts()
	if createsRotated != createsBefore+1 || deletesRotated != 1 || uploadsRotated <= uploadsAfter {
		t.Fatalf("row deletion rotation counts: deletes=%d creates %d->%d uploads %d->%d",
			deletesRotated, createsBefore, createsRotated, uploadsAfter, uploadsRotated)
	}
	store, err := bot.openCryptoStore(ctx)
	if err != nil {
		t.Fatalf("open crypto store after rotation: %v", err)
	}
	storedID, err := store.FindDeviceID(ctx)
	if err != nil {
		t.Fatalf("read rotated crypto device: %v", err)
	}
	if storedID != rotatedID {
		t.Fatalf("local crypto store device = %q, want %q", storedID, rotatedID)
	}
	var markerCount int
	if err := bot.mdb.Database().RawDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM crypto_secrets WHERE name = 'wipe-marker'").Scan(&markerCount); err != nil {
		t.Fatalf("count crypto state marker: %v", err)
	}
	if markerCount != 0 {
		t.Fatalf("old crypto table rows survived reset: %d marker rows", markerCount)
	}
	bot.closeCrypto()
	requireDatabaseOpen(t, bot, "after row-deletion rotation")
}

func TestCryptoRotationRepairsMissingLocalOrServerState(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		damage func(t *testing.T, ctx context.Context, bot *Bot, hs *fakeCryptoHomeserver, deviceID id.DeviceID)
	}{
		{
			name: "local crypto tables missing",
			damage: func(t *testing.T, ctx context.Context, bot *Bot, _ *fakeCryptoHomeserver, _ id.DeviceID) {
				t.Helper()
				if _, err := bot.mdb.Database().RawDB.ExecContext(ctx, "DELETE FROM crypto_account"); err != nil {
					t.Fatalf("damage local crypto store: %v", err)
				}
			},
		},
		{
			name: "homeserver device missing",
			damage: func(t *testing.T, _ context.Context, _ *Bot, hs *fakeCryptoHomeserver, deviceID id.DeviceID) {
				t.Helper()
				hs.removeDevice(testBotUserID, deviceID)
			},
		},
		{
			name: "homeserver device keys mismatch",
			damage: func(t *testing.T, _ context.Context, _ *Bot, hs *fakeCryptoHomeserver, deviceID id.DeviceID) {
				t.Helper()
				hs.seedDeviceKeys(testBotUserID, deviceID, mautrix.DeviceKeys{
					UserID:     testBotUserID,
					DeviceID:   deviceID,
					Algorithms: []id.Algorithm{id.AlgorithmOlmV1, id.AlgorithmMegolmV1},
					Keys: mautrix.KeyMap{
						id.NewDeviceKeyID(id.KeyAlgorithmEd25519, deviceID):    "mismatch-ed25519",
						id.NewDeviceKeyID(id.KeyAlgorithmCurve25519, deviceID): "mismatch-curve25519",
					},
				})
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			hs := newFakeCryptoHomeserver(t)
			cfg := newAppserviceTestConfig(t, hs.server.URL, true)
			bot, app := newMatrixAppserviceBot(t, cfg)
			hs.setAppserviceToken(bot.Appservice().Registration().AppToken)
			startCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if err := bot.Appservice().Start(startCtx); err != nil {
				t.Fatalf("start appservice: %v", err)
			}
			defer bot.Appservice().Stop()

			if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
				t.Fatalf("initial crypto init: %v", err)
			}
			firstID := persistedCryptoDeviceID(t, app)
			bot.closeCrypto()
			testCase.damage(t, ctx, bot, hs, firstID)

			if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
				t.Fatalf("repair crypto init: %v", err)
			}
			repairedID := persistedCryptoDeviceID(t, app)
			requireGeneratedDeviceID(t, repairedID)
			if repairedID == firstID {
				t.Fatalf("repair reused device ID %q", firstID)
			}
			if _, ok := hs.deviceKeys(testBotUserID, repairedID); !ok {
				t.Fatal("repaired device keys were not uploaded")
			}
			bot.closeCrypto()
			requireDatabaseOpen(t, bot, "after repair")
		})
	}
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

	hs.failUpload.Store(true)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err == nil {
		t.Fatal("expected initial crypto setup to fail while key upload is unavailable")
	}
	requireDatabaseOpen(t, bot, "after failed crypto initialisation")

	hs.failUpload.Store(false)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("retry crypto initialisation on same database: %v", err)
	}
	if !bot.CryptoReady() {
		t.Fatal("crypto did not become ready after retry")
	}
	stableID := persistedCryptoDeviceID(t, bot.app)
	requireDatabaseOpen(t, bot, "after successful retry")

	bot.closeCrypto()
	requireDatabaseOpen(t, bot, "after closing crypto helper")
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("crypto reinitialisation after close: %v", err)
	}
	if !bot.CryptoReady() {
		t.Fatal("crypto did not become ready after reconnect")
	}
	if got := persistedCryptoDeviceID(t, bot.app); got != stableID {
		t.Fatalf("reconnect changed device ID to %q, want %q", got, stableID)
	}
	requireDatabaseOpen(t, bot, "after reconnect")
}

func TestPeerAcceptsReplacementDeviceAndDecryptsBothDirections(t *testing.T) {
	ctx := context.Background()
	hs := newFakeCryptoHomeserver(t)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, app := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)
	startCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := bot.Appservice().Start(startCtx); err != nil {
		t.Fatalf("start appservice: %v", err)
	}
	defer bot.Appservice().Stop()

	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	oldID := persistedCryptoDeviceID(t, app)
	botMachine := bot.Crypto().Machine()

	peer := hs.newMachine(t, testPeerUserID, testPeerDeviceID, nil)
	shareInitialKeys(t, peer)
	devices, err := peer.FetchKeys(ctx, []id.UserID{testBotUserID}, true)
	if err != nil {
		t.Fatalf("peer fetch old bot device: %v", err)
	}
	if devices[testBotUserID][oldID] == nil {
		t.Fatalf("peer did not cache old bot device %q", oldID)
	}

	rec := cryptoStatusRecord(t, app)
	if err := app.Delete(rec); err != nil {
		t.Fatalf("delete crypto status row: %v", err)
	}
	bot.closeCrypto()
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("replacement crypto init: %v", err)
	}
	newID := persistedCryptoDeviceID(t, app)
	if newID == oldID {
		t.Fatalf("reset reused old device ID %q", oldID)
	}
	botMachine = bot.Crypto().Machine()

	devices, err = peer.FetchKeys(ctx, []id.UserID{testBotUserID}, true)
	if err != nil {
		t.Fatalf("peer fetch replacement bot device: %v", err)
	}
	if devices[testBotUserID][newID] == nil {
		t.Fatalf("peer did not accept replacement device %q", newID)
	}
	if _, ok := devices[testBotUserID][oldID]; ok {
		t.Fatalf("peer still has deleted bot device %q", oldID)
	}
	own := botMachine.OwnIdentity()
	if got := devices[testBotUserID][newID].IdentityKey; got != own.IdentityKey {
		t.Fatalf("peer replacement identity key = %q, want %q", got, own.IdentityKey)
	}

	if err := botMachine.ShareGroupSession(ctx, testE2EERoomID, []id.UserID{testPeerUserID}); err != nil {
		t.Fatalf("bot share group session: %v", err)
	}
	deliverToDevice(t, hs, testBotUserID, testPeerUserID, testPeerDeviceID, peer)
	plain := &event.MessageEventContent{MsgType: event.MsgText, Body: "hello from bot"}
	encrypted, err := botMachine.EncryptMegolmEvent(ctx, testE2EERoomID, event.EventMessage, plain)
	if err != nil {
		t.Fatalf("bot encrypt room event: %v", err)
	}
	decrypted, err := peer.DecryptMegolmEvent(ctx, encryptedRoomEvent(t, testBotUserID, encrypted))
	if err != nil {
		t.Fatalf("peer decrypt bot event: %v", err)
	}
	if got := decrypted.Content.AsMessage().Body; got != plain.Body {
		t.Fatalf("peer decrypted body = %q, want %q", got, plain.Body)
	}

	if err := peer.ShareGroupSession(ctx, testE2EERoomID, []id.UserID{testBotUserID}); err != nil {
		t.Fatalf("peer share group session: %v", err)
	}
	deliverToDevice(t, hs, testPeerUserID, testBotUserID, newID, botMachine)
	peerPlain := &event.MessageEventContent{MsgType: event.MsgText, Body: "hello from peer"}
	peerEncrypted, err := peer.EncryptMegolmEvent(ctx, testE2EERoomID, event.EventMessage, peerPlain)
	if err != nil {
		t.Fatalf("peer encrypt room event: %v", err)
	}
	decrypted, err = botMachine.DecryptMegolmEvent(ctx, encryptedRoomEvent(t, testPeerUserID, peerEncrypted))
	if err != nil {
		t.Fatalf("bot decrypt peer event: %v", err)
	}
	if got := decrypted.Content.AsMessage().Body; got != peerPlain.Body {
		t.Fatalf("bot decrypted body = %q, want %q", got, peerPlain.Body)
	}
	bot.closeCrypto()
}

func deliverToDevice(
	t *testing.T,
	hs *fakeCryptoHomeserver,
	sender id.UserID,
	toUser id.UserID,
	toDevice id.DeviceID,
	machine *crypto.OlmMachine,
) {
	t.Helper()
	requests := hs.sentRequests()
	var content *event.Content
	for i := len(requests) - 1; i >= 0; i-- {
		request := requests[i]
		if request.eventType != event.ToDeviceEncrypted {
			continue
		}
		if candidate := request.messages[toUser][toDevice]; candidate != nil {
			content = candidate
			break
		}
	}
	if content == nil {
		t.Fatalf("no encrypted to-device event for %s/%s", toUser, toDevice)
	}
	evt := &event.Event{
		Type:       event.ToDeviceEncrypted,
		Sender:     sender,
		ToUserID:   toUser,
		ToDeviceID: toDevice,
		Content:    *content,
	}
	if err := evt.Content.ParseRaw(event.ToDeviceEncrypted); err != nil {
		t.Fatalf("parse to-device event: %v", err)
	}
	machine.HandleToDeviceEvent(context.Background(), evt)
}

func encryptedRoomEvent(t *testing.T, sender id.UserID, content *event.EncryptedEventContent) *event.Event {
	t.Helper()
	return &event.Event{
		ID:      "$encrypted",
		RoomID:  testE2EERoomID,
		Sender:  sender,
		Type:    event.EventEncrypted,
		Content: event.Content{Parsed: content},
	}
}

func TestLegacyFixedDeviceIsRemovedWithoutTouchingActiveDevice(t *testing.T) {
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
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("init crypto: %v", err)
	}
	active := persistedCryptoDeviceID(t, bot.app)
	legacy := legacyCryptoDeviceID
	hs.seedDeviceKeys(testBotUserID, legacy, mautrix.DeviceKeys{
		UserID: testBotUserID, DeviceID: legacy,
		Algorithms: []id.Algorithm{id.AlgorithmOlmV1, id.AlgorithmMegolmV1},
		Keys: mautrix.KeyMap{
			id.NewDeviceKeyID(id.KeyAlgorithmEd25519, legacy):    "legacy-ed25519",
			id.NewDeviceKeyID(id.KeyAlgorithmCurve25519, legacy): "legacy-curve25519",
		},
	})
	bot.legacyCryptoCleanupDone.Store(false)
	bot.removeLegacyCryptoDevice(ctx, newDirectCryptoClient(bot), active)
	if _, ok := hs.deviceKeys(testBotUserID, legacy); ok {
		t.Fatal("legacy fixed E2EE device survived cleanup")
	}
	if _, ok := hs.deviceKeys(testBotUserID, active); !ok {
		t.Fatal("active random E2EE device was removed")
	}
}

func TestLegacyFixedActiveDeviceIsReplaced(t *testing.T) {
	hs := newFakeCryptoHomeserver(t)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, app := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bot.Appservice().Start(ctx); err != nil {
		t.Fatalf("start appservice: %v", err)
	}
	defer bot.Appservice().Stop()
	legacy := legacyCryptoDeviceID
	if err := bot.persistCryptoDeviceID(ctx, legacy); err != nil {
		t.Fatalf("seed legacy device status: %v", err)
	}
	hs.seedDeviceKeys(testBotUserID, legacy, mautrix.DeviceKeys{
		UserID: testBotUserID, DeviceID: legacy,
		Algorithms: []id.Algorithm{id.AlgorithmOlmV1, id.AlgorithmMegolmV1},
		Keys: mautrix.KeyMap{
			id.NewDeviceKeyID(id.KeyAlgorithmEd25519, legacy):    "legacy-ed25519",
			id.NewDeviceKeyID(id.KeyAlgorithmCurve25519, legacy): "legacy-curve25519",
		},
	})
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("init crypto with legacy identity: %v", err)
	}
	replacement := persistedCryptoDeviceID(t, app)
	requireGeneratedDeviceID(t, replacement)
	if replacement == legacy {
		t.Fatalf("legacy fixed device ID %q was preserved", replacement)
	}
	if _, ok := hs.deviceKeys(testBotUserID, legacy); ok {
		t.Fatal("legacy fixed E2EE device survived replacement")
	}
	if _, ok := hs.deviceKeys(testBotUserID, replacement); !ok {
		t.Fatalf("replacement device %q missing on homeserver", replacement)
	}
}

func TestGenerateCryptoDeviceIDProducesUniqueOpaqueIDs(t *testing.T) {
	seen := make(map[id.DeviceID]struct{}, 64)
	for range 64 {
		deviceID, err := generateCryptoDeviceID(nil)
		if err != nil {
			t.Fatalf("generate device ID: %v", err)
		}
		requireGeneratedDeviceID(t, deviceID)
		if _, exists := seen[deviceID]; exists {
			t.Fatalf("duplicate generated device ID %q", deviceID)
		}
		seen[deviceID] = struct{}{}
	}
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
