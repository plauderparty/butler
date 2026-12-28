// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const missingOlmSessionWarning = "Didn't find olm session to encrypt group session"

type shareTestEnv struct {
	hs         *fakeCryptoHomeserver
	logs       testLogBuffer
	bot        *crypto.OlmMachine
	peer       *crypto.OlmMachine
	peerDevice *id.Device
}

func newShareTestEnv(t *testing.T) *shareTestEnv {
	t.Helper()
	env := &shareTestEnv{hs: newFakeCryptoHomeserver(t)}
	botLog := zerolog.New(&env.logs).Level(zerolog.WarnLevel)
	env.bot = env.hs.newMachine(t, testBotUserID, testBotDeviceID, &botLog)
	env.peer = env.hs.newMachine(t, testPeerUserID, testPeerDeviceID, nil)
	shareInitialKeys(t, env.bot)
	shareInitialKeys(t, env.peer)

	devices, err := env.bot.FetchKeys(context.Background(), []id.UserID{testPeerUserID}, true)
	if err != nil {
		t.Fatalf("fetch peer device keys: %v", err)
	}
	env.peerDevice = devices[testPeerUserID][testPeerDeviceID]
	if env.peerDevice == nil {
		t.Fatal("peer device keys were not returned by the homeserver")
	}
	return env
}

func (env *shareTestEnv) requireMissingSessionWarning(t *testing.T) {
	t.Helper()
	if !strings.Contains(env.logs.String(), missingOlmSessionWarning) {
		t.Fatalf("expected missing-session warning in logs, got %q", env.logs.String())
	}
}

func TestShareGroupSessionRecoversFromMissingOlmSession(t *testing.T) {
	ctx := context.Background()
	env := newShareTestEnv(t)
	if env.bot.CryptoStore.HasSession(ctx, env.peerDevice.IdentityKey) {
		t.Fatal("test requires the bot to start without an Olm session for the peer")
	}
	otksBefore := env.hs.oneTimeKeyCount(testPeerUserID, testPeerDeviceID)
	if otksBefore == 0 {
		t.Fatal("peer did not upload any one-time keys")
	}

	if err := env.bot.ShareGroupSession(ctx, testE2EERoomID, []id.UserID{testPeerUserID}); err != nil {
		t.Fatalf("share group session: %v", err)
	}
	if !env.bot.CryptoStore.HasSession(ctx, env.peerDevice.IdentityKey) {
		t.Fatal("group session share did not establish an Olm session")
	}
	if got := env.hs.oneTimeKeyCount(testPeerUserID, testPeerDeviceID); got != otksBefore-1 {
		t.Fatalf("peer one-time keys = %d, want %d after claiming one", got, otksBefore-1)
	}
	if env.hs.claimCount() != 1 {
		t.Fatalf("key claim requests = %d, want 1", env.hs.claimCount())
	}
	// mautrix logs this warning during the first pass before claiming the
	// peer's one-time key. The same share must still succeed afterwards.
	env.requireMissingSessionWarning(t)

	sent := env.hs.sentRequests()
	if len(sent) != 1 {
		t.Fatalf("to-device requests = %d, want 1", len(sent))
	}
	if sent[0].eventType != event.ToDeviceEncrypted {
		t.Fatalf("to-device event type = %s, want %s", sent[0].eventType, event.ToDeviceEncrypted)
	}
	roomKeyContent := sent[0].messages[testPeerUserID][testPeerDeviceID]
	if roomKeyContent == nil {
		t.Fatal("bot did not send the encrypted room key to the peer device")
	}

	roomKeyEvent := &event.Event{
		Type:       event.ToDeviceEncrypted,
		Sender:     testBotUserID,
		ToUserID:   testPeerUserID,
		ToDeviceID: testPeerDeviceID,
		Content:    *roomKeyContent,
	}
	if err := roomKeyEvent.Content.ParseRaw(event.ToDeviceEncrypted); err != nil {
		t.Fatalf("parse room key to-device event: %v", err)
	}
	env.peer.HandleToDeviceEvent(ctx, roomKeyEvent)

	plaintext := &event.MessageEventContent{MsgType: event.MsgText, Body: "encrypted hello"}
	encrypted, err := env.bot.EncryptMegolmEvent(ctx, testE2EERoomID, event.EventMessage, plaintext)
	if err != nil {
		t.Fatalf("encrypt Megolm event: %v", err)
	}
	encryptedEvent := &event.Event{
		ID:      "$encrypted",
		RoomID:  testE2EERoomID,
		Sender:  testBotUserID,
		Type:    event.EventEncrypted,
		Content: event.Content{Parsed: encrypted},
	}
	decrypted, err := env.peer.DecryptMegolmEvent(ctx, encryptedEvent)
	if err != nil {
		t.Fatalf("decrypt Megolm event: %v", err)
	}
	message, ok := decrypted.Content.Parsed.(*event.MessageEventContent)
	if !ok {
		t.Fatalf("decrypted content type = %T, want *event.MessageEventContent", decrypted.Content.Parsed)
	}
	if message.Body != plaintext.Body {
		t.Fatalf("decrypted body = %q, want %q", message.Body, plaintext.Body)
	}
}

func TestShareGroupSessionWithholdsWhenPeerHasNoOneTimeKey(t *testing.T) {
	ctx := context.Background()
	env := newShareTestEnv(t)
	env.hs.clearOneTimeKeys(testPeerUserID, testPeerDeviceID)

	if err := env.bot.ShareGroupSession(ctx, testE2EERoomID, []id.UserID{testPeerUserID}); err != nil {
		t.Fatalf("share group session: %v", err)
	}
	if env.bot.CryptoStore.HasSession(ctx, env.peerDevice.IdentityKey) {
		t.Fatal("Olm session created without a peer one-time key")
	}

	var withheld *event.RoomKeyWithheldEventContent
	for _, sent := range env.hs.sentRequests() {
		content := sent.messages[testPeerUserID][testPeerDeviceID]
		if content == nil {
			continue
		}
		switch sent.eventType {
		case event.ToDeviceRoomKeyWithheld:
			withheldEvent := &event.Event{Type: sent.eventType, Content: *content}
			if err := withheldEvent.Content.ParseRaw(sent.eventType); err != nil {
				t.Fatalf("parse %s event: %v", sent.eventType, err)
			}
			var ok bool
			withheld, ok = withheldEvent.Content.Parsed.(*event.RoomKeyWithheldEventContent)
			if !ok {
				t.Fatalf("%s content type = %T, want *event.RoomKeyWithheldEventContent", sent.eventType, withheldEvent.Content.Parsed)
			}
		case event.ToDeviceEncrypted:
			t.Fatal("bot sent encrypted room key to a device without an Olm session")
		}
	}
	if withheld == nil {
		t.Fatal("bot did not send m.room_key.withheld to the device without an Olm session")
	}
	if withheld.Code != event.RoomKeyWithheldNoOlmSession {
		t.Errorf("withheld code = %q, want %q", withheld.Code, event.RoomKeyWithheldNoOlmSession)
	}
	if withheld.SessionID == "" || withheld.SenderKey == "" {
		t.Errorf("withheld event is missing session metadata: %+v", withheld)
	}
	env.requireMissingSessionWarning(t)
}

func shareInitialKeys(t *testing.T, machine *crypto.OlmMachine) {
	t.Helper()
	if err := machine.ShareKeys(context.Background(), -1); err != nil {
		t.Fatalf("share initial device keys for %s: %v", machine.Client.UserID, err)
	}
}
