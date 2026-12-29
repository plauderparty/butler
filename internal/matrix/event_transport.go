// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	mautrixas "maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

type liveEventContextKey struct{}

func withLiveEventContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveEventContextKey{}, true)
}

func hasLiveEventContext(ctx context.Context) bool {
	live, _ := ctx.Value(liveEventContextKey{}).(bool)
	return live
}

type asEventHandler = func(context.Context, *event.Event)
type asOTKHandler = func(context.Context, *mautrix.OTKCount)
type asDeviceListHandler = func(context.Context, *mautrix.DeviceLists, string)

// appserviceProcessor is the bridge between transaction pushes and the
// crypto machine/bot event handler. It implements crypto.ASEventProcessor so
// cryptohelper can register its to-device/device-list/OTK listeners without a
// /sync loop, while ordinary room events flow through the same Bot handler.
type appserviceProcessor struct {
	bot *Bot

	mu          sync.RWMutex
	handlers    map[event.Type][]asEventHandler
	otkHandlers []asOTKHandler
	dlHandlers  []asDeviceListHandler
}

func newAppserviceProcessor(bot *Bot) *appserviceProcessor {
	return &appserviceProcessor{
		bot:      bot,
		handlers: make(map[event.Type][]asEventHandler),
	}
}

// Reset removes all handlers so a reconnect can register a fresh crypto
// machine's listeners without duplicating them.
func (p *appserviceProcessor) Reset() {
	p.mu.Lock()
	p.handlers = make(map[event.Type][]asEventHandler)
	p.otkHandlers = nil
	p.dlHandlers = nil
	p.mu.Unlock()
}

func (p *appserviceProcessor) On(evtType event.Type, handler asEventHandler) {
	if handler == nil {
		return
	}
	p.mu.Lock()
	p.handlers[evtType] = append(p.handlers[evtType], handler)
	p.mu.Unlock()
}

func (p *appserviceProcessor) OnOTK(handler asOTKHandler) {
	if handler == nil {
		return
	}
	p.mu.Lock()
	p.otkHandlers = append(p.otkHandlers, handler)
	p.mu.Unlock()
}

func (p *appserviceProcessor) OnDeviceList(handler asDeviceListHandler) {
	if handler == nil {
		return
	}
	p.mu.Lock()
	p.dlHandlers = append(p.dlHandlers, handler)
	p.mu.Unlock()
}

// Dispatch runs registered crypto handlers (for example decryption or member
// state updates), updates the shared state store, then hands room events to
// the normal Bot event pipeline. To-device and ephemeral events only go to
// the crypto handlers.
func (p *appserviceProcessor) Dispatch(ctx context.Context, evt *event.Event) {
	if evt == nil {
		return
	}
	p.bot.stickyDecrypt.stash(evt)
	p.mu.RLock()
	handlers := append([]asEventHandler(nil), p.handlers[evt.Type]...)
	p.mu.RUnlock()
	for _, handler := range handlers {
		handler(ctx, evt)
	}
	if store := p.bot.service.AppService().StateStore; store != nil && evt.StateKey != nil {
		mautrix.UpdateStateStore(ctx, store, evt)
	}
	if evt.RoomID == "" || evt.Type.Class == event.ToDeviceEventType || evt.Type.Class == event.EphemeralEventType {
		return
	}
	p.bot.handleEvent(ctx, evt)
}

func (p *appserviceProcessor) DispatchOTK(ctx context.Context, otk *mautrix.OTKCount) {
	p.mu.RLock()
	handlers := append([]asOTKHandler(nil), p.otkHandlers...)
	p.mu.RUnlock()
	for _, handler := range handlers {
		handler(ctx, otk)
	}
}

func (p *appserviceProcessor) DispatchDeviceList(ctx context.Context, dl *mautrix.DeviceLists, since string) {
	p.mu.RLock()
	handlers := append([]asDeviceListHandler(nil), p.dlHandlers...)
	p.mu.RUnlock()
	for _, handler := range handlers {
		handler(ctx, dl, since)
	}
}

func prepareTransactionEvent(evt *event.Event, toDevice bool) {
	if evt == nil {
		return
	}
	evt.Mautrix.ReceivedAt = time.Now()
	if toDevice {
		evt.Type.Class = event.ToDeviceEventType
		evt.Mautrix.EventSource = event.SourceToDevice
	} else if evt.StateKey != nil {
		evt.Type.Class = event.StateEventType
		evt.Mautrix.EventSource = event.SourceTimeline | event.SourceJoin | event.SourceState
	} else {
		evt.Mautrix.EventSource = event.SourceTimeline | event.SourceJoin
	}
	_ = evt.Content.ParseRaw(evt.Type)
}

// appserviceTransactionExtensions contains the encrypted-appservice fields of
// an appservice transaction. MSC4203 defines to-device delivery; MSC3202
// defines device-list, one-time-key and fallback-key bookkeeping. Stable field
// names win when a homeserver sends them, with the currently specified
// unstable fields as the fallback.
type appserviceTransactionExtensions struct {
	toDevice     []*event.Event
	deviceLists  *mautrix.DeviceLists
	otkCounts    mautrixas.OTKCountMap
	fallbackKeys mautrixas.FallbackKeyMap
}

func extractAppserviceTransactionExtensions(txn *mautrixas.Transaction) appserviceTransactionExtensions {
	if txn == nil {
		return appserviceTransactionExtensions{}
	}
	ext := appserviceTransactionExtensions{
		toDevice:     txn.ToDeviceEvents,
		deviceLists:  txn.DeviceLists,
		otkCounts:    txn.DeviceOTKCount,
		fallbackKeys: txn.FallbackKeys,
	}
	if ext.toDevice == nil {
		// MSC4203 kept the de.sorunome.msc2409 prefix when it was split out
		// of MSC2409; it is still the unstable wire name for to-device events.
		ext.toDevice = txn.MSC2409ToDeviceEvents
	}
	if ext.deviceLists == nil {
		ext.deviceLists = txn.MSC3202DeviceLists
	}
	if ext.otkCounts == nil {
		ext.otkCounts = txn.MSC3202DeviceOTKCount
	}
	if ext.fallbackKeys == nil {
		ext.fallbackKeys = txn.MSC3202FallbackKeys
	}
	return ext
}

// processTransaction is called synchronously by the appservice HTTP endpoint
// before acknowledging a transaction. It processes encryption bookkeeping and
// room events in order; an error makes the homeserver retry the transaction.
func (b *Bot) processTransaction(ctx context.Context, txn *mautrixas.Transaction) error {
	if txn == nil {
		return nil
	}
	if b.Client() == nil || !b.transactionsReady.Load() {
		return errors.New("matrix client is not ready for transactions")
	}
	ctx = withLiveEventContext(ctx)
	ext := extractAppserviceTransactionExtensions(txn)

	for _, evt := range ext.toDevice {
		prepareTransactionEvent(evt, true)
		b.processor.Dispatch(ctx, evt)
	}
	if ext.deviceLists != nil {
		b.processor.DispatchDeviceList(ctx, ext.deviceLists, "")
	}
	for userID, devices := range ext.otkCounts {
		for deviceID, counts := range devices {
			otk := counts
			otk.UserID = userID
			otk.DeviceID = deviceID
			b.processor.DispatchOTK(ctx, &otk)
		}
	}
	if len(ext.fallbackKeys) > 0 {
		// MSC3202 also reports unused fallback-key algorithms. Butler does not
		// publish fallback keys, and mautrix's crypto helper exposes no handler
		// for this signal, so there is no state to update.
		b.log.Debug().Int("users", len(ext.fallbackKeys)).Msg("received MSC3202 fallback key usage")
	}

	for _, evt := range txn.Events {
		if evt == nil {
			continue
		}
		prepareTransactionEvent(evt, false)
		b.processor.Dispatch(ctx, evt)
		if err := b.takeSyncErr(); err != nil {
			return fmt.Errorf("process appservice event %s: %w", evt.ID, err)
		}
	}
	b.lastSyncAt.Store(time.Now().UnixMilli())
	return nil
}

const hydrationBlockedPrefix = "room state hydration failed"

// HydrationBlockedReason formats the fail-closed block reason used when room
// state could not be fetched after a join. The outbox treats such rooms as
// encrypted-unknown until a full state stream clears the marker.
func HydrationBlockedReason(err error) string {
	if err == nil {
		return ""
	}
	return hydrationBlockedPrefix + ": " + err.Error()
}

// IsHydrationBlocked reports whether a joined room still lacks fetched state
// and must be treated as fail-closed until a full state stream clears it.
func IsHydrationBlocked(info RoomInfo) bool {
	return strings.HasPrefix(info.BlockedReason, hydrationBlockedPrefix)
}

// hydrateRoomState fetches full state for a newly joined room. It is used in
// transaction mode (no /sync join state) and immediately after a direct join
// so policy checks never depend on the next sync batch arriving first.
func (b *Bot) hydrateRoomState(ctx context.Context, roomID id.RoomID) error {
	events, err := b.fetchRoomState(ctx, roomID)
	if err != nil {
		return err
	}
	stateCtx := withLiveEventContext(ctx)
	for _, evt := range events {
		b.processor.Dispatch(stateCtx, evt)
	}
	b.mutateRoom(roomID, func(info *RoomInfo) {
		if IsHydrationBlocked(*info) {
			info.BlockedReason = ""
		}
	})
	b.markRoomMetadataFresh(roomID)
	b.bootstrapRoomRTC(ctx, roomID)
	return nil
}

// bootstrapRoomRTC performs a bounded initial-sync read for one newly joined
// room. MatrixRTC memberships are sticky events rather than room state, so
// /state cannot restore existing participants; the sticky section of an
// initial sync can. Only sticky events are processed and the stored sync
// token is not advanced.
func (b *Bot) bootstrapRoomRTC(ctx context.Context, roomID id.RoomID) {
	cli := b.Client()
	if cli == nil || roomID == "" {
		return
	}
	filterJSON, err := json.Marshal(map[string]any{
		"room": map[string]any{
			"rooms":        []string{string(roomID)},
			"timeline":     map[string]any{"limit": 0},
			"state":        map[string]any{"limit": 0},
			"ephemeral":    map[string]any{"limit": 0},
			"account_data": map[string]any{"limit": 0},
		},
		"presence":     map[string]any{"limit": 0},
		"account_data": map[string]any{"limit": 0},
	})
	if err != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := cli.SyncRequest(syncCtx, 0, "", string(filterJSON), false, "")
	if err != nil {
		b.log.Debug().Err(err).Str("room_id", string(roomID)).Msg("failed to bootstrap MatrixRTC presence")
		return
	}
	if resp == nil {
		return
	}
	roomData, ok := resp.Rooms.Join[roomID]
	if !ok {
		return
	}
	for _, evt := range roomData.Sticky.Events {
		if evt == nil {
			continue
		}
		if evt.RoomID == "" {
			evt.RoomID = roomID
		}
		prepareTransactionEvent(evt, false)
		b.handleEvent(ctx, evt)
	}
}

// fetchRoomState downloads the complete current state snapshot of one room.
// Every event is prepared so callers can fold it without additional parsing.
func (b *Bot) fetchRoomState(ctx context.Context, roomID id.RoomID) ([]*event.Event, error) {
	if roomID == "" {
		return nil, errors.New("empty room id")
	}
	cli := b.Client()
	if cli == nil {
		return nil, errors.New("matrix client is not connected")
	}
	stateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var events []*event.Event
	urlPath := cli.BuildClientURL("v3", "rooms", roomID, "state")
	if _, err := cli.MakeRequest(stateCtx, http.MethodGet, urlPath, nil, &events); err != nil {
		b.markRoomMetadataStale(roomID)
		b.log.Warn().Err(err).Str("room_id", string(roomID)).Msg("failed to fetch room state")
		return nil, err
	}
	for _, evt := range events {
		if evt == nil {
			continue
		}
		if evt.RoomID == "" {
			evt.RoomID = roomID
		}
		prepareTransactionEvent(evt, false)
	}
	return events, nil
}

func (b *Bot) prepareSyncFilter(ctx context.Context, cli *mautrix.Client) (string, error) {
	for {
		filterID, err := cli.Store.LoadFilterID(ctx, cli.UserID)
		if err == nil && filterID == "" {
			var resFilter *mautrix.RespCreateFilter
			resFilter, err = cli.CreateFilter(ctx, cli.Syncer.GetFilterJSON(cli.UserID))
			if err == nil {
				filterID = resFilter.FilterID
				err = cli.Store.SaveFilterID(ctx, cli.UserID, filterID)
			}
		}
		if err == nil {
			return filterID, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		b.log.Warn().Err(err).Msg("cannot prepare sync filter; retrying")
		if isAuthError(err) {
			if rerr := b.recoverAuth(ctx, cli); rerr != nil {
				return "", fmt.Errorf("sync filter authentication: %w", rerr)
			}
			continue
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// catchUpSync performs one /sync pass to hydrate state and catch events missed
// while disconnected. Transaction mode then relies on appservice pushes for
// live events and does not run a long-polling sync loop.
func (b *Bot) catchUpSync(ctx context.Context, cli *mautrix.Client) error {
	filterID, err := b.prepareSyncFilter(ctx, cli)
	if err != nil {
		return err
	}
	since, err := cli.Store.LoadNextBatch(ctx, cli.UserID)
	if err != nil {
		return fmt.Errorf("load sync token: %w", err)
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := cli.SyncRequest(ctx, 0, since, filterID, false, cli.SyncPresence)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if isAuthError(err) {
				if rerr := b.recoverAuth(ctx, cli); rerr != nil {
					return fmt.Errorf("catch-up sync authentication: %w", rerr)
				}
				continue
			}
			wait, fatal := b.failedSyncWait(cli, resp, err)
			if fatal != nil {
				return fatal
			}
			if wait <= 0 {
				wait = backoff
			}
			b.log.Warn().Err(err).Dur("retry_in", wait).Msg("catch-up sync failed")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
			continue
		}
		if err := b.processSyncBatch(ctx, cli, resp, since); err != nil {
			return fmt.Errorf("process catch-up sync batch: %w", err)
		}
		if err := cli.Store.SaveNextBatch(ctx, cli.UserID, resp.NextBatch); err != nil {
			return fmt.Errorf("save catch-up sync token: %w", err)
		}
		b.lastSyncAt.Store(time.Now().UnixMilli())
		b.log.Info().Str("since", since).Msg("transaction mode catch-up sync complete")
		return nil
	}
}
