// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"testing"

	"maunium.net/go/mautrix"
	mautrixas "maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestAppserviceTransactionExtensionPrecedence(t *testing.T) {
	stableEvent := &event.Event{ID: "$stable"}
	unstableEvent := &event.Event{ID: "$unstable"}
	stableLists := &mautrix.DeviceLists{Changed: []id.UserID{"@stable:test"}}
	unstableLists := &mautrix.DeviceLists{Changed: []id.UserID{"@unstable:test"}}
	stableOTK := mautrixas.OTKCountMap{"@stable:test": {"DEV": {SignedCurve25519: 1}}}
	unstableOTK := mautrixas.OTKCountMap{"@unstable:test": {"DEV": {SignedCurve25519: 2}}}
	stableFallback := mautrixas.FallbackKeyMap{"@stable:test": {"DEV": {id.KeyAlgorithmSignedCurve25519}}}
	unstableFallback := mautrixas.FallbackKeyMap{"@unstable:test": {"DEV": {id.KeyAlgorithmSignedCurve25519}}}

	ext := extractAppserviceTransactionExtensions(&mautrixas.Transaction{
		ToDeviceEvents:        []*event.Event{stableEvent},
		DeviceLists:           stableLists,
		DeviceOTKCount:        stableOTK,
		FallbackKeys:          stableFallback,
		MSC2409ToDeviceEvents: []*event.Event{unstableEvent},
		MSC3202DeviceLists:    unstableLists,
		MSC3202DeviceOTKCount: unstableOTK,
		MSC3202FallbackKeys:   unstableFallback,
	})
	if len(ext.toDevice) != 1 || ext.toDevice[0] != stableEvent {
		t.Fatalf("to-device precedence = %+v", ext.toDevice)
	}
	if ext.deviceLists != stableLists {
		t.Fatalf("device-list precedence = %+v", ext.deviceLists)
	}
	if got := ext.otkCounts["@stable:test"]["DEV"].SignedCurve25519; got != 1 {
		t.Fatalf("OTK precedence = %+v", ext.otkCounts)
	}
	if ext.fallbackKeys["@stable:test"] == nil {
		t.Fatalf("fallback precedence = %+v", ext.fallbackKeys)
	}

	unstable := extractAppserviceTransactionExtensions(&mautrixas.Transaction{
		MSC2409ToDeviceEvents: []*event.Event{unstableEvent},
		MSC3202DeviceLists:    unstableLists,
		MSC3202DeviceOTKCount: unstableOTK,
		MSC3202FallbackKeys:   unstableFallback,
	})
	if len(unstable.toDevice) != 1 || unstable.toDevice[0] != unstableEvent {
		t.Fatalf("MSC4203 unstable to-device = %+v", unstable.toDevice)
	}
	if unstable.deviceLists != unstableLists {
		t.Fatalf("MSC3202 unstable device lists = %+v", unstable.deviceLists)
	}
	if got := unstable.otkCounts["@unstable:test"]["DEV"].SignedCurve25519; got != 2 {
		t.Fatalf("MSC3202 unstable OTK = %+v", unstable.otkCounts)
	}
	if unstable.fallbackKeys["@unstable:test"] == nil {
		t.Fatalf("MSC3202 unstable fallback = %+v", unstable.fallbackKeys)
	}
}
