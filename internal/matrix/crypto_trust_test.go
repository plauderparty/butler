// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"testing"

	"maunium.net/go/mautrix/id"
)

func startTrustTestBot(t *testing.T) (*Bot, *fakeCryptoHomeserver) {
	t.Helper()
	hs := newFakeCryptoHomeserver(t)
	cfg := newAppserviceTestConfig(t, hs.server.URL, true)
	bot, _ := newMatrixAppserviceBot(t, cfg)
	hs.setAppserviceToken(bot.Appservice().Registration().AppToken)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := bot.Appservice().Start(ctx); err != nil {
		t.Fatalf("start appservice: %v", err)
	}
	t.Cleanup(bot.Appservice().Stop)
	return bot, hs
}

func TestCryptoBootstrapSelfCrossSignsDevice(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	t.Cleanup(bot.closeCrypto)
	deviceID := persistedCryptoDeviceID(t, bot.app)

	master, selfSigning, userSigning, ok := hs.crossSigningState(testBotUserID)
	if !ok {
		t.Fatal("cross-signing keys were not uploaded")
	}
	if master.FirstKey() == "" || userSigning.FirstKey() == "" {
		t.Fatalf("incomplete cross-signing keys: master=%q self=%q user=%q",
			master.FirstKey(), selfSigning.FirstKey(), userSigning.FirstKey())
	}
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("cross-signing uploads = %d, want 1", got)
	}
	if got := hs.signatureUploadCount(); got == 0 {
		t.Fatal("self-signing signatures were not uploaded")
	}
	if !hs.deviceHasSignature(testBotUserID, deviceID, selfSigning.FirstKey()) {
		t.Fatal("active device is not signed by the owner self-signing key")
	}
	hasKeys, verified, err := bot.Crypto().Machine().GetOwnVerificationStatus(ctx)
	if err != nil {
		t.Fatalf("check own verification status: %v", err)
	}
	if !hasKeys || !verified {
		t.Fatalf("own verification status = hasKeys:%v verified:%v, want true/true", hasKeys, verified)
	}

	peer := hs.newMachine(t, testPeerUserID, testPeerDeviceID, nil)
	devices, err := peer.FetchKeys(ctx, []id.UserID{testBotUserID}, true)
	if err != nil {
		t.Fatalf("peer fetch bot keys: %v", err)
	}
	if devices[testBotUserID][deviceID] == nil {
		t.Fatalf("peer did not receive bot device %q", deviceID)
	}
	cached, err := peer.GetCachedDevices(ctx, testBotUserID)
	if err != nil {
		t.Fatalf("peer cached devices: %v", err)
	}
	var botDevice *id.Device
	for _, device := range cached.Devices {
		if device.DeviceID == deviceID {
			botDevice = device
			break
		}
	}
	if botDevice == nil {
		t.Fatalf("peer cached devices missing %q", deviceID)
	}
	if !cached.HasValidSelfSigningKey {
		t.Fatal("peer did not accept the owner self-signing key")
	}
	if botDevice.Trust != id.TrustStateCrossSignedTOFU {
		t.Fatalf("peer trust state = %v, want cross-signed TOFU", botDevice.Trust)
	}
	if !peer.IsDeviceTrusted(ctx, botDevice) {
		t.Fatal("peer does not trust the cross-signed bot device")
	}
}

func TestCryptoCrossSigningSurvivesDeviceRotation(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	oldID := persistedCryptoDeviceID(t, bot.app)
	masterBefore, selfBefore, userBefore, ok := hs.crossSigningState(testBotUserID)
	if !ok {
		t.Fatal("initial cross-signing keys missing")
	}
	masterKey := masterBefore.FirstKey()
	selfKey := selfBefore.FirstKey()
	userKey := userBefore.FirstKey()
	if !hs.deviceHasSignature(testBotUserID, oldID, selfKey) {
		t.Fatal("initial device is not signed by owner key")
	}
	signaturesBeforeRestart := hs.signatureUploadCount()

	bot.closeCrypto()
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("normal restart crypto init: %v", err)
	}
	if got := persistedCryptoDeviceID(t, bot.app); got != oldID {
		t.Fatalf("normal restart changed device ID to %q, want %q", got, oldID)
	}
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("normal restart re-uploaded cross-signing keys: uploads=%d, want 1", got)
	}
	if got := hs.signatureUploadCount(); got != signaturesBeforeRestart {
		t.Fatalf("normal restart re-uploaded signatures: %d -> %d", signaturesBeforeRestart, got)
	}

	rec := cryptoStatusRecord(t, bot.app)
	if err := bot.app.Delete(rec); err != nil {
		t.Fatalf("delete crypto status row: %v", err)
	}
	bot.closeCrypto()
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("rotated crypto init: %v", err)
	}
	t.Cleanup(bot.closeCrypto)
	newID := persistedCryptoDeviceID(t, bot.app)
	if newID == oldID {
		t.Fatalf("device rotation reused ID %q", oldID)
	}

	masterAfter, selfAfter, userAfter, ok := hs.crossSigningState(testBotUserID)
	if !ok {
		t.Fatal("cross-signing keys missing after rotation")
	}
	if masterAfter.FirstKey() != masterKey || selfAfter.FirstKey() != selfKey || userAfter.FirstKey() != userKey {
		t.Fatalf("cross-signing identity changed across device rotation: master %q->%q self %q->%q user %q->%q",
			masterKey, masterAfter.FirstKey(), selfKey, selfAfter.FirstKey(), userKey, userAfter.FirstKey())
	}
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("device rotation re-uploaded cross-signing keys: uploads=%d, want 1", got)
	}
	if !hs.deviceHasSignature(testBotUserID, newID, selfKey) {
		t.Fatal("replacement device is not signed by the existing owner key")
	}
	if _, ok := hs.deviceKeys(testBotUserID, oldID); ok {
		t.Fatal("old device keys remained after rotation")
	}
}

func TestCryptoCrossSigningUsesDummyUIA(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	hs.requireDummyUIA.Store(true)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init with dummy UIA: %v", err)
	}
	t.Cleanup(bot.closeCrypto)
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("cross-signing uploads = %d, want 1", got)
	}
	_, verified, err := bot.Crypto().Machine().GetOwnVerificationStatus(ctx)
	if err != nil {
		t.Fatalf("check own verification status: %v", err)
	}
	if !verified {
		t.Fatal("device was not self-signed after dummy UIA")
	}
}

func TestCryptoCrossSigningFailureIsNonFatalAndRetried(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	hs.requirePassword.Store(true)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("E2EE startup must continue when cross-signing upload fails: %v", err)
	}
	if got := hs.crossUploadCount(); got != 0 {
		t.Fatalf("cross-signing uploads = %d, want 0 while password UIA is required", got)
	}
	if !bot.CryptoReady() {
		t.Fatal("crypto is not ready after non-fatal cross-signing failure")
	}
	bot.closeCrypto()

	hs.requirePassword.Store(false)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("retry crypto init: %v", err)
	}
	t.Cleanup(bot.closeCrypto)
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("cross-signing uploads after retry = %d, want 1", got)
	}
	_, verified, err := bot.Crypto().Machine().GetOwnVerificationStatus(ctx)
	if err != nil {
		t.Fatalf("check own verification status: %v", err)
	}
	if !verified {
		t.Fatal("device was not self-signed after retry")
	}
}

func TestCryptoCrossSigningMissingSeedsDoesNotOverwriteServerKeys(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	masterBefore, selfBefore, userBefore, ok := hs.crossSigningState(testBotUserID)
	if !ok {
		t.Fatal("initial cross-signing keys missing")
	}
	store, err := bot.openCryptoStore(ctx)
	if err != nil {
		t.Fatalf("open crypto store: %v", err)
	}
	if err := store.DeleteSecret(ctx, crossSigningSecretsName); err != nil {
		t.Fatalf("delete cross-signing seeds: %v", err)
	}
	bot.closeCrypto()

	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("E2EE startup must continue without local cross-signing seeds: %v", err)
	}
	t.Cleanup(bot.closeCrypto)
	masterAfter, selfAfter, userAfter, ok := hs.crossSigningState(testBotUserID)
	if !ok {
		t.Fatal("server cross-signing keys disappeared")
	}
	if masterAfter.FirstKey() != masterBefore.FirstKey() ||
		selfAfter.FirstKey() != selfBefore.FirstKey() ||
		userAfter.FirstKey() != userBefore.FirstKey() {
		t.Fatal("Butler overwrote existing server cross-signing keys without local seeds")
	}
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("cross-signing uploads = %d, want 1 (no overwrite)", got)
	}
}

func TestCrossSigningManagerReportsMissingIdentity(t *testing.T) {
	ctx := context.Background()
	bot, hs := startTrustTestBot(t)
	if err := bot.initCrypto(ctx, newDirectCryptoClient(bot)); err != nil {
		t.Fatalf("initial crypto init: %v", err)
	}
	mach := bot.Crypto().Machine()
	cli := bot.Client()
	if cli == nil {
		// Direct init does not attach the client to Bot; use the machine client.
		cli = mach.Client
	}
	store, err := bot.openCryptoStore(ctx)
	if err != nil {
		t.Fatalf("open crypto store: %v", err)
	}
	if err := store.DeleteSecret(ctx, crossSigningSecretsName); err != nil {
		t.Fatalf("delete cross-signing seeds: %v", err)
	}
	err = newCrossSigningManager(bot, cli, store, mach).Ensure(ctx)
	if !errors.Is(err, errCrossSigningIdentityMissing) {
		t.Fatalf("cross-signing Ensure error = %v, want missing seeds error", err)
	}
	if got := hs.crossUploadCount(); got != 1 {
		t.Fatalf("cross-signing uploads = %d, want 1", got)
	}
}
