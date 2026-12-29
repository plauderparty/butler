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
	"maunium.net/go/mautrix/crypto/signatures"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	testE2EERoomID   = id.RoomID("!e2ee-test:test")
	testBotUserID    = id.UserID("@butler:test")
	testBotDeviceID  = id.DeviceID("TESTBOTDEVICE234")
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
	crossMaster      map[id.UserID]mautrix.CrossSigningKeys
	crossSelf        map[id.UserID]mautrix.CrossSigningKeys
	crossUser        map[id.UserID]mautrix.CrossSigningKeys
	sentToDevice     []sentToDeviceRequest
	claimRequests    int
	asToken          string
	deletes          int
	deviceCreates    int
	keyUploads       int
	crossUploads     int
	signatureUploads int
	failUpload       atomic.Bool
	failListDevice   atomic.Bool
	requireDummyUIA  atomic.Bool
	requirePassword  atomic.Bool
}

func newFakeCryptoHomeserver(t *testing.T) *fakeCryptoHomeserver {
	t.Helper()
	hs := &fakeCryptoHomeserver{
		tokens:       make(map[string]testDeviceIdentity),
		devices:      make(map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys),
		deviceExists: make(map[id.UserID]map[id.DeviceID]bool),
		oneTimeKeys:  make(map[id.UserID]map[id.DeviceID]map[id.KeyID]mautrix.OneTimeKey),
		crossMaster:  make(map[id.UserID]mautrix.CrossSigningKeys),
		crossSelf:    make(map[id.UserID]mautrix.CrossSigningKeys),
		crossUser:    make(map[id.UserID]mautrix.CrossSigningKeys),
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
	case r.URL.Path == clientPrefix+"/account/whoami":
		hs.handleWhoami(w, r)
	case r.URL.Path == clientPrefix+"/keys/upload":
		hs.handleUploadKeys(w, r)
	case r.URL.Path == clientPrefix+"/keys/query":
		hs.handleQueryKeys(w, r)
	case r.URL.Path == clientPrefix+"/keys/claim":
		hs.handleClaimKeys(w, r)
	case r.URL.Path == clientPrefix+"/keys/device_signing/upload":
		hs.handleUploadCrossSigning(w, r)
	case r.URL.Path == clientPrefix+"/keys/signatures/upload":
		hs.handleUploadSignatures(w, r)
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
	case r.URL.Path == clientPrefix+"/devices" && r.Method == http.MethodGet:
		hs.handleDevicesInfo(w, r)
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

func (hs *fakeCryptoHomeserver) handleDevicesInfo(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	if hs.failListDevice.Load() {
		http.Error(w, `{"errcode":"M_UNKNOWN","error":"temporary device list failure"}`, http.StatusInternalServerError)
		return
	}
	hs.mu.Lock()
	devices := make([]mautrix.RespDeviceInfo, 0, len(hs.deviceExists[identity.userID]))
	for deviceID, exists := range hs.deviceExists[identity.userID] {
		if exists {
			devices = append(devices, mautrix.RespDeviceInfo{DeviceID: deviceID})
		}
	}
	hs.mu.Unlock()
	slices.SortFunc(devices, func(a, b mautrix.RespDeviceInfo) int {
		if a.DeviceID < b.DeviceID {
			return -1
		}
		if a.DeviceID > b.DeviceID {
			return 1
		}
		return 0
	})
	writeTestJSON(w, &mautrix.RespDevicesInfo{Devices: devices})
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
		hs.devices[identity.userID][identity.deviceID] = cloneDeviceKeys(*req.DeviceKeys)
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

func (hs *fakeCryptoHomeserver) handleUploadCrossSigning(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	var req mautrix.UploadCrossSigningKeysReq[map[string]any]
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode cross-signing upload: %v", err), http.StatusBadRequest)
		return
	}
	if hs.requirePassword.Load() {
		writeTestJSONStatus(w, http.StatusUnauthorized, &mautrix.RespUserInteractive{
			Session: "password-session",
			Flows:   []mautrix.UIAFlow{{Stages: []mautrix.AuthType{mautrix.AuthTypePassword}}},
		})
		return
	}
	if hs.requireDummyUIA.Load() {
		authType, _ := req.Auth["type"].(string)
		session, _ := req.Auth["session"].(string)
		if authType != string(mautrix.AuthTypeDummy) || session != "dummy-session" {
			writeTestJSONStatus(w, http.StatusUnauthorized, &mautrix.RespUserInteractive{
				Session: "dummy-session",
				Flows:   []mautrix.UIAFlow{{Stages: []mautrix.AuthType{mautrix.AuthTypeDummy}}},
			})
			return
		}
	}
	if req.Master.UserID != identity.userID ||
		req.SelfSigning.UserID != identity.userID ||
		req.UserSigning.UserID != identity.userID {
		http.Error(w, "cross-signing keys do not match authenticated user", http.StatusBadRequest)
		return
	}
	hs.mu.Lock()
	hs.crossMaster[identity.userID] = cloneCrossSigningKeys(req.Master)
	hs.crossSelf[identity.userID] = cloneCrossSigningKeys(req.SelfSigning)
	hs.crossUser[identity.userID] = cloneCrossSigningKeys(req.UserSigning)
	hs.crossUploads++
	hs.mu.Unlock()
	writeTestJSON(w, map[string]any{})
}

func (hs *fakeCryptoHomeserver) handleUploadSignatures(w http.ResponseWriter, r *http.Request) {
	identity, ok := hs.identityForRequest(r)
	if !ok {
		http.Error(w, "unknown access token", http.StatusUnauthorized)
		return
	}
	var req mautrix.ReqUploadSignatures
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode signature upload: %v", err), http.StatusBadRequest)
		return
	}
	for userID, items := range req {
		if userID != identity.userID {
			http.Error(w, "cannot upload another user's signatures", http.StatusForbidden)
			return
		}
		for _, signed := range items {
			if signed.UserID != identity.userID {
				http.Error(w, "signature target does not match authenticated user", http.StatusBadRequest)
				return
			}
		}
	}
	hs.mu.Lock()
	hs.signatureUploads++
	for userID, items := range req {
		for target, signed := range items {
			if signed.DeviceID != "" {
				if deviceKeys, exists := hs.devices[userID][signed.DeviceID]; exists {
					deviceKeys.Signatures = mergeSignatures(deviceKeys.Signatures, signed.Signatures)
					hs.devices[userID][signed.DeviceID] = deviceKeys
					continue
				}
			}
			if deviceID := id.DeviceID(target); deviceID != "" {
				if deviceKeys, exists := hs.devices[userID][deviceID]; exists {
					deviceKeys.Signatures = mergeSignatures(deviceKeys.Signatures, signed.Signatures)
					hs.devices[userID][deviceID] = deviceKeys
					continue
				}
			}
			if key, exists := hs.crossMaster[userID]; exists && crossSigningKeyMatches(key, target) {
				key.Signatures = mergeSignatures(key.Signatures, signed.Signatures)
				hs.crossMaster[userID] = key
				continue
			}
			if key, exists := hs.crossSelf[userID]; exists && crossSigningKeyMatches(key, target) {
				key.Signatures = mergeSignatures(key.Signatures, signed.Signatures)
				hs.crossSelf[userID] = key
				continue
			}
			if key, exists := hs.crossUser[userID]; exists && crossSigningKeyMatches(key, target) {
				key.Signatures = mergeSignatures(key.Signatures, signed.Signatures)
				hs.crossUser[userID] = key
			}
		}
	}
	hs.mu.Unlock()
	writeTestJSON(w, &mautrix.RespUploadSignatures{})
}

func (hs *fakeCryptoHomeserver) handleQueryKeys(w http.ResponseWriter, r *http.Request) {
	var req mautrix.ReqQueryKeys
	if err := json.UnmarshalRead(r.Body, &req); err != nil {
		http.Error(w, fmt.Sprintf("decode key query: %v", err), http.StatusBadRequest)
		return
	}

	hs.mu.Lock()
	resp := &mautrix.RespQueryKeys{
		Failures:        map[string]any{},
		DeviceKeys:      make(map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys),
		MasterKeys:      make(map[id.UserID]mautrix.CrossSigningKeys),
		SelfSigningKeys: make(map[id.UserID]mautrix.CrossSigningKeys),
		UserSigningKeys: make(map[id.UserID]mautrix.CrossSigningKeys),
	}
	for userID, requested := range req.DeviceKeys {
		selected := make(map[id.DeviceID]mautrix.DeviceKeys)
		for deviceID, deviceKeys := range hs.devices[userID] {
			if len(requested) == 0 || slices.Contains(requested, deviceID) {
				selected[deviceID] = cloneDeviceKeys(deviceKeys)
			}
		}
		if len(selected) > 0 {
			resp.DeviceKeys[userID] = selected
		}
		if key, ok := hs.crossMaster[userID]; ok {
			resp.MasterKeys[userID] = cloneCrossSigningKeys(key)
		}
		if key, ok := hs.crossSelf[userID]; ok {
			resp.SelfSigningKeys[userID] = cloneCrossSigningKeys(key)
		}
		if key, ok := hs.crossUser[userID]; ok {
			resp.UserSigningKeys[userID] = cloneCrossSigningKeys(key)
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

func (hs *fakeCryptoHomeserver) removeDevice(userID id.UserID, deviceID id.DeviceID) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	delete(hs.devices[userID], deviceID)
	delete(hs.oneTimeKeys[userID], deviceID)
	delete(hs.deviceExists[userID], deviceID)
	for token, tokenIdentity := range hs.tokens {
		if tokenIdentity.userID == userID && tokenIdentity.deviceID == deviceID {
			delete(hs.tokens, token)
		}
	}
}

func (hs *fakeCryptoHomeserver) deviceKeys(userID id.UserID, deviceID id.DeviceID) (mautrix.DeviceKeys, bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	keys, ok := hs.devices[userID][deviceID]
	return keys, ok
}

func (hs *fakeCryptoHomeserver) counts() (deletes, creates, uploads int) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.deletes, hs.deviceCreates, hs.keyUploads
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

func (hs *fakeCryptoHomeserver) crossSigningState(userID id.UserID) (master, self, user mautrix.CrossSigningKeys, ok bool) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	master, hasMaster := hs.crossMaster[userID]
	self, hasSelf := hs.crossSelf[userID]
	user, hasUser := hs.crossUser[userID]
	return master, self, user, hasMaster && hasSelf && hasUser
}

func (hs *fakeCryptoHomeserver) crossUploadCount() int {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.crossUploads
}

func (hs *fakeCryptoHomeserver) signatureUploadCount() int {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return hs.signatureUploads
}

func (hs *fakeCryptoHomeserver) deviceHasSignature(
	userID id.UserID,
	deviceID id.DeviceID,
	signerKey id.Ed25519,
) bool {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	deviceKeys, ok := hs.devices[userID][deviceID]
	if !ok {
		return false
	}
	signaturesForUser := deviceKeys.Signatures[userID]
	_, ok = signaturesForUser[id.NewKeyID(id.KeyAlgorithmEd25519, signerKey.String())]
	return ok
}

func cloneSignatures(in signatures.Signatures) signatures.Signatures {
	if in == nil {
		return nil
	}
	out := make(signatures.Signatures, len(in))
	for userID, keys := range in {
		copied := make(map[id.KeyID]string, len(keys))
		for keyID, signature := range keys {
			copied[keyID] = signature
		}
		out[userID] = copied
	}
	return out
}

func mergeSignatures(base, extra signatures.Signatures) signatures.Signatures {
	out := cloneSignatures(base)
	if out == nil {
		out = make(signatures.Signatures, len(extra))
	}
	for userID, keys := range extra {
		target := out[userID]
		if target == nil {
			target = make(map[id.KeyID]string, len(keys))
			out[userID] = target
		}
		for keyID, signature := range keys {
			target[keyID] = signature
		}
	}
	return out
}

func cloneDeviceKeys(in mautrix.DeviceKeys) mautrix.DeviceKeys {
	out := in
	out.Keys = make(mautrix.KeyMap, len(in.Keys))
	for keyID, key := range in.Keys {
		out.Keys[keyID] = key
	}
	out.Signatures = cloneSignatures(in.Signatures)
	if in.Unsigned != nil {
		out.Unsigned = make(map[string]any, len(in.Unsigned))
		for key, value := range in.Unsigned {
			out.Unsigned[key] = value
		}
	}
	if in.Extra != nil {
		out.Extra = make(map[string]any, len(in.Extra))
		for key, value := range in.Extra {
			out.Extra[key] = value
		}
	}
	return out
}

func cloneCrossSigningKeys(in mautrix.CrossSigningKeys) mautrix.CrossSigningKeys {
	out := in
	out.Usage = slices.Clone(in.Usage)
	out.Keys = make(map[id.KeyID]id.Ed25519, len(in.Keys))
	for keyID, key := range in.Keys {
		out.Keys[keyID] = key
	}
	out.Signatures = cloneSignatures(in.Signatures)
	return out
}

func crossSigningKeyMatches(keys mautrix.CrossSigningKeys, target string) bool {
	for keyID, key := range keys.Keys {
		if key.String() == target || keyID.String() == target {
			return true
		}
	}
	return false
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
