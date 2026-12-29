// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	testE2EERoomID   = id.RoomID("!e2ee-test:test")
	testBotUserID    = id.UserID("@butler:test")
	testBotDeviceID  = id.DeviceID("BUTLER")
	testPeerUserID   = id.UserID("@kalle:test")
	testPeerDeviceID = id.DeviceID("KALLE")
)

type testDeviceIdentity struct {
	userID   id.UserID
	deviceID id.DeviceID
}

type sentToDeviceRequest struct {
	eventType event.Type
	messages  map[id.UserID]map[id.DeviceID]*event.Content
}

// fakeCryptoHomeserver implements the client-server key and to-device
// endpoints needed by Olm/Megolm key sharing.
type fakeCryptoHomeserver struct {
	server *httptest.Server

	mu               sync.Mutex
	tokens           map[string]testDeviceIdentity
	devices          map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys
	deviceExists     map[id.UserID]map[id.DeviceID]bool
	oneTimeKeys      map[id.UserID]map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey
	sentToDevice     []sentToDeviceRequest
	claimRequests    int
	asToken          string
	logins           int
	deletes          int
	deviceCreates    int
	keyUploads       int
	deviceManagement bool
	failUpload       atomic.Bool
}

func newFakeCryptoHomeserver(t *testing.T) *fakeCryptoHomeserver {
	t.Helper()
	hs := &fakeCryptoHomeserver{
		tokens:           make(map[string]testDeviceIdentity),
		devices:          make(map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys),
		deviceExists:     make(map[id.UserID]map[id.DeviceID]bool),
		oneTimeKeys:      make(map[id.UserID]map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey),
		deviceManagement: true,
	}
	hs.server = httptest.NewServer(http.HandlerFunc(hs.handle))
	t.Cleanup(hs.server.Close)
	return hs
}

func (hs *fakeCryptoHomeserver) handle(w http.ResponseWriter, r *http.Request) {
	const clientPrefix = "/_matrix/client/v3"
	switch {
	case r.URL.Path == clientPrefix+"/register":
		writeTestJSON(w, map[string]any{"user_id": testBotUserID})
	case r.URL.Path == clientPrefix+"/login":
		hs.handleLogin(w, r)
	case r.URL.Path == clientPrefix+"/account/whoami":
		hs.handleWhoami(w, r)
	case r.URL.Path == clientPrefix+"/keys/upload":
		hs.handleUploadKeys(w, r)
	case r.URL.Path == clientPrefix+"/keys/query":
		hs.handleQueryKeys(w, r)
	case r.URL.Path == clientPrefix+"/keys/claim":
		hs.handleClaimKeys(w, r)
	case r.URL.Path == clientPrefix+"/joined_rooms":
		writeTestJSON(w, map[string]any{"joined_rooms": []string{}})
	case strings.HasSuffix(r.URL.Path, "/filter"):
		writeTestJSON(w, map[string]any{"filter_id": "1"})
	case strings.HasSuffix(r.URL.Path, "/sync"):
		writeTestJSON(w, map[string]any{
			"next_batch": "s1",
			"rooms": map[string]any{
				"join": map[string]any{}, "invite": map[string]any{}, "leave": map[string]any{},
			},
			"to_device":    map[string]any{"events": []any{}},
			"device_lists": map[string]any{"changed": []any{}, "left": []any{}},
			"presence":     map[string]any{"events": []any{}},
			"account_data": map[string]any{"events": []any{}},
		})
	case strings.HasPrefix(r.URL.Path, clientPrefix+"/devices/") && r.Method == http.MethodPut:
		hs.handlePutDevice(w, r)
	case strings.HasPrefix(r.URL.Path, clientPrefix+"/devices/") && r.Method == http.MethodDelete:
		hs.handleDeleteDevice(w, r)
	case strings.HasPrefix(r.URL.Path, clientPrefix+"/sendToDevice/"):
		hs.handleSendToDevice(w, r)
	default:
		http.Error(w, fmt.Sprintf("unexpected endpoint %s %s", r.Method, r.URL.Path), http.StatusNotFound)
	}
}

func (hs *fakeCryptoHomeserver) setAppserviceToken(token string) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.asToken = token
	hs.tokens[token] = testDeviceIdentity{userID: testBotUserID}
}

func (hs *fakeCryptoHomeserver) setDeviceManagement(enabled bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.deviceManagement = enabled
}

func (hs *fakeCryptoHomeserver) handleLogin(w http.ResponseWriter, r *http.Request) {
	hs.mu.Lock()
	expectedToken := hs.asToken
	deviceManagement := hs.deviceManagement
	hs.mu.Unlock()
	if deviceManagement {
		writeTestJSONStatus(w, http.StatusForbidden, map[string]any{
			"errcode": "M_FORBIDDEN",
			"error":   "Appservice has MSC4190 device management enabled; appservice login is unsupported.",
		})
		return
	}
	if expectedToken != "" && r.Header.Get("Authorization") != "Bearer "+expectedToken {
		http.Error(w, "invalid appservice token", http.StatusUnauthorized)
		return
	}
	var req mautrix.ReqLogin
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode login request: %v", err), http.StatusBadRequest)
		return
	}
	if req.Type != mautrix.AuthTypeAppservice {
		http.Error(w, "expected appservice login", http.StatusForbidden)
		return
	}
	if req.DeviceID == "" {
		http.Error(w, "missing device_id", http.StatusBadRequest)
		return
	}
	hs.mu.Lock()
	hs.logins++
	token := fmt.Sprintf("device-token-%d", hs.logins)
	hs.tokens[token] = testDeviceIdentity{userID: testBotUserID, deviceID: req.DeviceID}
	hs.setDeviceExistsLocked(testBotUserID, req.DeviceID)
	hs.mu.Unlock()
	writeTestJSON(w, map[string]any{
		"user_id":      testBotUserID,
		"device_id":    req.DeviceID,
		"access_token": token,
	})
}

func (hs *fakeCryptoHomeserver) handleWhoami(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	payload := map[string]any{"user_id": identity.userID}
	if identity.deviceID != "" {
		payload["device_id"] = identity.deviceID
	}
	writeTestJSON(w, payload)
}

func (hs *fakeCryptoHomeserver) deviceIDFromPath(r *http.Request) (id.DeviceID, error) {
	const prefix = "/_matrix/client/v3/devices/"
	deviceID, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, prefix))
	if err != nil {
		return "", err
	}
	return id.DeviceID(deviceID), nil
}

func (hs *fakeCryptoHomeserver) setDeviceExistsLocked(userID id.UserID, deviceID id.DeviceID) {
	if hs.deviceExists[userID] == nil {
		hs.deviceExists[userID] = make(map[id.DeviceID]bool)
	}
	hs.deviceExists[userID][deviceID] = true
}

func (hs *fakeCryptoHomeserver) handlePutDevice(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	devID, err := hs.deviceIDFromPath(r)
	if err != nil {
		http.Error(w, "invalid device id", http.StatusBadRequest)
		return
	}
	hs.mu.Lock()
	if !hs.deviceManagement {
		hs.mu.Unlock()
		writeTestJSONStatus(w, http.StatusNotFound, map[string]any{"errcode": "M_NOT_FOUND", "error": "Device not found."})
		return
	}
	hs.deviceCreates++
	hs.setDeviceExistsLocked(identity.userID, devID)
	hs.mu.Unlock()
	writeTestJSON(w, map[string]any{})
}

func (hs *fakeCryptoHomeserver) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	devID, err := hs.deviceIDFromPath(r)
	if err != nil {
		http.Error(w, "invalid device id", http.StatusBadRequest)
		return
	}
	hs.mu.Lock()
	if !hs.deviceManagement {
		hs.mu.Unlock()
		writeTestJSONStatus(w, http.StatusUnauthorized, map[string]any{"flows": []any{}})
		return
	}
	hs.deletes++
	delete(hs.devices[identity.userID], devID)
	delete(hs.oneTimeKeys[identity.userID], devID)
	delete(hs.deviceExists[identity.userID], devID)
	for token, tokenIdentity := range hs.tokens {
		if tokenIdentity.userID == identity.userID && tokenIdentity.deviceID == devID {
			delete(hs.tokens, token)
		}
	}
	hs.mu.Unlock()
	writeTestJSON(w, map[string]any{})
}

func (hs *fakeCryptoHomeserver) handleUploadKeys(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	var req mautrix.ReqUploadKeys
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode upload request: %v", err), http.StatusBadRequest)
		return
	}

	if req.DeviceKeys != nil && (req.DeviceKeys.UserID != identity.userID || req.DeviceKeys.DeviceID != identity.deviceID) {
		http.Error(w, "device keys do not match authenticated device", http.StatusBadRequest)
		return
	}
	if hs.failUpload.Load() {
		http.Error(w, `{"errcode":"M_UNKNOWN","error":"temporary key upload failure"}`, http.StatusInternalServerError)
		return
	}

	hs.mu.Lock()
	hs.keyUploads++
	if req.DeviceKeys != nil {
		if hs.devices[identity.userID] == nil {
			hs.devices[identity.userID] = make(map[id.DeviceID]mautrix.DeviceKeys)
		}
		hs.devices[identity.userID][identity.deviceID] = *req.DeviceKeys
	}
	if len(req.OneTimeKeys) > 0 {
		if hs.oneTimeKeys[identity.userID] == nil {
			hs.oneTimeKeys[identity.userID] = make(map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey)
		}
		keys := hs.oneTimeKeys[identity.userID][identity.deviceID]
		if keys == nil {
			keys = make(map[id.KeyID]mautrix.OneTimeKey)
			hs.oneTimeKeys[identity.userID][identity.deviceID] = keys
		}
		for keyID, key := range req.OneTimeKeys {
			keys[keyID] = key
		}
	}
	count := len(hs.oneTimeKeys[identity.userID][identity.deviceID])
	hs.mu.Unlock()
	writeTestJSON(w, &mautrix.RespUploadKeys{
		OneTimeKeyCounts: mautrix.OTKCount{SignedCurve25519: count},
	})
}

func (hs *fakeCryptoHomeserver) handleQueryKeys(w http.ResponseWriter, r *http.Request) {
	var req mautrix.ReqQueryKeys
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode key query: %v", err), http.StatusBadRequest)
		return
	}

	hs.mu.Lock()
	resp := &mautrix.RespQueryKeys{
		Failures:   map[string]any{},
		DeviceKeys: make(map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys),
	}
	for userID, requested := range req.DeviceKeys {
		selected := make(map[id.DeviceID]mautrix.DeviceKeys)
		for deviceID, deviceKeys := range hs.devices[userID] {
			if len(requested) == 0 || slices.Contains(requested, deviceID) {
				selected[deviceID] = deviceKeys
			}
		}
		if len(selected) > 0 {
			resp.DeviceKeys[userID] = selected
		}
	}
	hs.mu.Unlock()
	writeTestJSON(w, resp)
}

func (hs *fakeCryptoHomeserver) handleClaimKeys(w http.ResponseWriter, r *http.Request) {
	var req mautrix.ReqClaimKeys
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode key claim: %v", err), http.StatusBadRequest)
		return
	}

	hs.mu.Lock()
	hs.claimRequests++
	resp := &mautrix.RespClaimKeys{
		Failures:    map[string]any{},
		OneTimeKeys: make(map[id.UserID]map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey),
	}
	for userID, devices := range req.OneTimeKeys {
		claimed := make(map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey)
		for deviceID, algorithm := range devices {
			if keyID, key, ok := hs.popOneTimeKeyLocked(userID, deviceID, algorithm); ok {
				claimed[deviceID] = map[id.KeyID]mautrix.OneTimeKey{keyID: key}
			}
		}
		if len(claimed) > 0 {
			resp.OneTimeKeys[userID] = claimed
		}
	}
	hs.mu.Unlock()
	writeTestJSON(w, resp)
}

func (hs *fakeCryptoHomeserver) popOneTimeKeyLocked(
	userID id.UserID,
	deviceID id.DeviceID,
	algorithm id.KeyAlgorithm,
) (id.KeyID, mautrix.OneTimeKey, bool) {
	keys := hs.oneTimeKeys[userID][deviceID]
	for keyID, key := range keys {
		keyAlgorithm, _ := keyID.Parse()
		if keyAlgorithm != algorithm {
			continue
		}
		delete(keys, keyID)
		return keyID, key, true
	}
	return "", mautrix.OneTimeKey{}, false
}

func (hs *fakeCryptoHomeserver) handleSendToDevice(w http.ResponseWriter, r *http.Request) {
	const prefix = "/_matrix/client/v3/sendToDevice/"
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 {
		http.Error(w, "invalid sendToDevice path", http.StatusBadRequest)
		return
	}
	eventTypeName, err := url.PathUnescape(parts[0])
	if err != nil {
		http.Error(w, fmt.Sprintf("decode event type: %v", err), http.StatusBadRequest)
		return
	}
	var req mautrix.ReqSendToDevice
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode to-device request: %v", err), http.StatusBadRequest)
		return
	}

	hs.mu.Lock()
	hs.sentToDevice = append(hs.sentToDevice, sentToDeviceRequest{
		eventType: event.Type{Type: eventTypeName, Class: event.ToDeviceEventType},
		messages:  req.Messages,
	})
	hs.mu.Unlock()
	writeTestJSON(w, &mautrix.RespSendToDevice{})
}

func (hs *fakeCryptoHomeserver) newMachine(
	t *testing.T,
	userID id.UserID,
	deviceID id.DeviceID,
	log *zerolog.Logger,
) *crypto.OlmMachine {
	t.Helper()
	token := "token:" + string(userID) + ":" + string(deviceID)
	hs.mu.Lock()
	hs.tokens[token] = testDeviceIdentity{userID: userID, deviceID: deviceID}
	hs.mu.Unlock()

	cli, err := mautrix.NewClient(hs.server.URL, userID, token)
	if err != nil {
		t.Fatalf("create Matrix client: %v", err)
	}
	cli.DeviceID = deviceID
	cli.Log = zerolog.Nop()
	mach := crypto.NewOlmMachine(cli, log, crypto.NewMemoryStore(nil), testCryptoStateStore{})
	if err := mach.Load(context.Background()); err != nil {
		t.Fatalf("load Olm machine for %s/%s: %v", userID, deviceID, err)
	}
	t.Cleanup(mach.Destroy)
	return mach
}

func (hs *fakeCryptoHomeserver) identityForRequest(r *http.Request) (testDeviceIdentity, bool) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	hs.mu.Lock()
	defer hs.mu.Unlock()
	identity, ok := hs.tokens[token]
	if ok && identity.deviceID == "" {
		if devID := id.DeviceID(r.URL.Query().Get("device_id")); devID != "" && hs.deviceExists[identity.userID][devID] {
			identity.deviceID = devID
		}
	}
	return identity, ok
}

func (hs *fakeCryptoHomeserver) seedDeviceKeys(userID id.UserID, deviceID id.DeviceID, keys mautrix.DeviceKeys) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if hs.devices[userID] == nil {
		hs.devices[userID] = make(map[id.DeviceID]mautrix.DeviceKeys)
	}
	hs.devices[userID][deviceID] = keys
	hs.setDeviceExistsLocked(userID, deviceID)
}

func (hs *fakeCryptoHomeserver) seedOneTimeKey(userID id.UserID, deviceID id.DeviceID, keyID id.KeyID) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if hs.oneTimeKeys[userID] == nil {
		hs.oneTimeKeys[userID] = make(map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey)
	}
	if hs.oneTimeKeys[userID][deviceID] == nil {
		hs.oneTimeKeys[userID][deviceID] = make(map[id.KeyID]mautrix.OneTimeKey)
	}
	hs.oneTimeKeys[userID][deviceID][keyID] = mautrix.OneTimeKey{}
}

func (hs *fakeCryptoHomeserver) deviceKeys(userID id.UserID, deviceID id.DeviceID) (mautrix.DeviceKeys, bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	keys, ok := hs.devices[userID][deviceID]
	return keys, ok
}

func (hs *fakeCryptoHomeserver) counts() (logins, deletes, creates, uploads int) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.logins, hs.deletes, hs.deviceCreates, hs.keyUploads
}

func (hs *fakeCryptoHomeserver) oneTimeKeyCount(userID id.UserID, deviceID id.DeviceID) int {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return len(hs.oneTimeKeys[userID][deviceID])
}

func (hs *fakeCryptoHomeserver) clearOneTimeKeys(userID id.UserID, deviceID id.DeviceID) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	delete(hs.oneTimeKeys[userID], deviceID)
}

func (hs *fakeCryptoHomeserver) sentRequests() []sentToDeviceRequest {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	out := make([]sentToDeviceRequest, len(hs.sentToDevice))
	copy(out, hs.sentToDevice)
	return out
}

func (hs *fakeCryptoHomeserver) claimCount() int {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.claimRequests
}

type testCryptoStateStore struct{}

func (testCryptoStateStore) IsEncrypted(context.Context, id.RoomID) (bool, error) {
	return true, nil
}

func (testCryptoStateStore) GetEncryptionEvent(context.Context, id.RoomID) (*event.EncryptionEventContent, error) {
	return &event.EncryptionEventContent{
		Algorithm:              id.AlgorithmMegolmV1,
		RotationPeriodMessages: 100,
		RotationPeriodMillis:   int64(time.Hour / time.Millisecond),
	}, nil
}

func (testCryptoStateStore) GetHistoryVisibility(context.Context, id.RoomID) (*event.HistoryVisibilityEventContent, error) {
	return &event.HistoryVisibilityEventContent{HistoryVisibility: event.HistoryVisibilityShared}, nil
}

func (testCryptoStateStore) FindSharedRooms(context.Context, id.UserID) ([]id.RoomID, error) {
	return []id.RoomID{testE2EERoomID}, nil
}

func writeTestJSON(w http.ResponseWriter, payload any) {
	writeTestJSONStatus(w, http.StatusOK, payload)
}

func writeTestJSONStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	if err := json.MarshalWrite(w, payload); err != nil {
		http.Error(w, fmt.Sprintf("encode response: %v", err), http.StatusInternalServerError)
	}
}

type testLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *testLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *testLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
