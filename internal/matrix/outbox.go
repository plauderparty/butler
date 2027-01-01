// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/recordutil"
)

const (
	outboxMaxAttempts = 12
	outboxBatch       = 20
)

// Outbox is a durable outgoing message queue. Sends survive restarts and
// homeserver downtime, and each row carries its own retry state.
type Outbox struct {
	bot  *Bot
	log  zerolog.Logger
	wake chan struct{}
	wg   sync.WaitGroup

	recoverOnce sync.Once

	callbacksMu sync.Mutex
	callbacks   map[string]func(DeliveryOutcome)
}

// DeliveryOutcome reports the terminal result of one outbox send to an
// in-process caller. Callbacks are deliberately not persisted: they represent
// observation-bound work, never a durable obligation.
type DeliveryOutcome struct {
	TxnID     string
	EventID   id.EventID
	Err       error
	Permanent bool
}

// NewOutbox creates the queue for a bot.
func NewOutbox(b *Bot) *Outbox {
	return &Outbox{
		bot:  b,
		log:  b.log.With().Str("component", "outbox").Logger(),
		wake: make(chan struct{}, 1),
	}
}

// EnqueueOptions marks a message whose delivery depends on current Matrix
// state. Ordinary command replies leave these empty.
type EnqueueOptions struct {
	Recipient  id.UserID
	Feature    string
	onDelivery func(DeliveryOutcome)
}

// Enqueue stores a message and wakes the sender. The returned transaction ID
// identifies the row for auditing.
func (o *Outbox) Enqueue(roomID id.RoomID, evtType event.Type, content any, origin string, opts ...EnqueueOptions) (string, error) {
	var opt EnqueueOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	txnID, err := o.EnqueueInTx(o.bot.app, roomID, evtType, content, origin, opt)
	if err != nil {
		return "", err
	}
	o.wakeUp()
	return txnID, nil
}

// EnqueueInTx inserts a message using the caller's transaction. It does not
// wake the sender because the row is not visible until that transaction
// commits.
func (o *Outbox) EnqueueInTx(
	app core.App,
	roomID id.RoomID,
	evtType event.Type,
	content any,
	origin string,
	opts EnqueueOptions,
) (string, error) {
	rec, err := o.newRecord(app, roomID, evtType, content, origin, pb.MessageSend)
	if err != nil {
		return "", err
	}
	rec.Set(pb.FieldDeliveryRecipient, string(opts.Recipient))
	rec.Set(pb.FieldDeliveryFeature, opts.Feature)
	txnID := rec.GetString(pb.FieldTxnID)
	if opts.onDelivery != nil {
		// Register before the row becomes visible to the dispatcher. A ticker
		// or a concurrent wake must never send it before its callback exists.
		o.callbacksMu.Lock()
		if o.callbacks == nil {
			o.callbacks = make(map[string]func(DeliveryOutcome))
		}
		o.callbacks[txnID] = opts.onDelivery
		o.callbacksMu.Unlock()
	}
	if err := app.Save(rec); err != nil {
		if opts.onDelivery != nil {
			o.callbacksMu.Lock()
			delete(o.callbacks, txnID)
			o.callbacksMu.Unlock()
		}
		return "", fmt.Errorf("queue message: %w", err)
	}
	return txnID, nil
}

// newRecord is the single constructor for outbox rows. Callers add lifecycle
// metadata and save through either the app or the current transaction.
func (o *Outbox) newRecord(
	app core.App,
	roomID id.RoomID,
	evtType event.Type,
	content any,
	origin, operation string,
) (*core.Record, error) {
	if origin == "" {
		origin = "bot"
	}
	collection, err := app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return nil, fmt.Errorf("outbox collection: %w", err)
	}
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, string(roomID))
	rec.Set(pb.FieldEventType, evtType.Type)
	if err := recordutil.SetJSON(rec, pb.FieldContent, content); err != nil {
		return nil, fmt.Errorf("encode outbox content: %w", err)
	}
	rec.Set(pb.FieldTxnID, o.newTxn())
	rec.Set(pb.FieldStatus, pb.OutboxPending)
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldNextAttemptAt, time.Now().UTC())
	rec.Set(pb.FieldCreatedBy, origin)
	rec.Set(pb.FieldMessageOperation, operation)
	return rec, nil
}

func (o *Outbox) newTxn() string {
	return fmt.Sprintf("%s-%d-%s", o.bot.UserID(), time.Now().UnixNano(), randomHex(6))
}

func (o *Outbox) wakeUp() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// Recover resets rows left sending by a crashed process and settles
// abandoned replaceable placeholders once before any new traffic starts.
func (o *Outbox) Recover(ctx context.Context) {
	o.recoverOnce.Do(func() {
		resetQuery := "UPDATE " + pb.CollectionOutbox +
			" SET " + pb.FieldStatus + " = {:failed}, " + pb.FieldNextAttemptAt + " = {:now}" +
			" WHERE " + pb.FieldStatus + " = {:sending}"
		if _, err := o.bot.app.DB().NewQuery(resetQuery).
			Bind(dbx.Params{
				"failed":  pb.OutboxFailed,
				"now":     pb.FilterDate(time.Now().UTC()),
				"sending": pb.OutboxSending,
			}).Execute(); err != nil {
			o.log.Warn().Err(err).Msg("failed to reset stale outbox rows")
		}
		o.reconcileOpenReplaceables(ctx)
	})
}

// Run processes the queue until the context is cancelled.
func (o *Outbox) Run(ctx context.Context) {
	o.Recover(ctx)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := o.dispatchDue(ctx); err != nil {
			o.log.Warn().Err(err).Msg("outbox dispatch failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-o.wake:
		}
	}
}

func (o *Outbox) dispatchDue(ctx context.Context) error {
	now := time.Now().UTC()
	records, err := o.bot.app.FindRecordsByFilter(
		pb.CollectionOutbox,
		"("+pb.Eq(pb.FieldStatus, "pending")+" || "+pb.Eq(pb.FieldStatus, "failed")+") && "+
			pb.FieldNextAttemptAt+" <= {:now}",
		pb.FieldNextAttemptAt+","+pb.FieldCreated,
		outboxBatch,
		0,
		map[string]any{
			"pending": pb.OutboxPending,
			"failed":  pb.OutboxFailed,
			"now":     pb.FilterDate(now),
		},
	)
	if err != nil {
		return err
	}
	for _, rec := range records {
		if ctx.Err() != nil {
			return nil
		}
		o.sendOne(ctx, rec)
	}
	return nil
}

func (o *Outbox) sendOne(ctx context.Context, rec *core.Record) {
	cli := o.bot.Client()
	if cli == nil || !o.bot.Ready() || (o.bot.cfg.Matrix.UsesTransactions() && !o.bot.TransactionsReady()) {
		// Leave the row pending/failed and retry when the client is ready.
		return
	}
	claimed, ok := o.claim(rec.Id)
	if !ok {
		return
	}
	rec = claimed

	roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
	sendCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if feature := rec.GetString(pb.FieldDeliveryFeature); feature != "" {
		guard := o.bot.deliveryGuard()
		if guard == nil {
			o.fail(rec.Id, fmt.Errorf("conditional delivery has no guard"), false)
			return
		}
		skip, reason, err := guard.CheckDelivery(sendCtx, roomID,
			id.UserID(rec.GetString(pb.FieldDeliveryRecipient)), feature)
		if err != nil {
			o.fail(rec.Id, fmt.Errorf("check delivery eligibility: %w", err), false)
			return
		}
		if skip {
			o.settle(rec.Id, reason)
			return
		}
	}
	// Re-check sealing live at delivery time: a retry may run long after the
	// row was queued and the room may have become protected meanwhile.
	if o.bot.IsProtectedUser(id.UserID(rec.GetString(pb.FieldDeliveryRecipient))) {
		o.settle(rec.Id, "recipient is protected")
		return
	}
	if protected, err := o.bot.HasProtectedMember(sendCtx, roomID); err != nil {
		o.fail(rec.Id, fmt.Errorf("verify room protection: %w", err), false)
		return
	} else if protected {
		o.settle(rec.Id, "room is protected")
		return
	}
	operation := rec.GetString(pb.FieldMessageOperation)
	if operation == pb.MessageEdit {
		kind, err := o.classifyEdit(o.bot.app, rec)
		if err != nil {
			o.fail(rec.Id, fmt.Errorf("check edit lifecycle: %w", err), false)
			return
		}
		if kind == editSuperseded {
			o.cancel(rec.Id, "progress update superseded by final response")
			return
		}
	}

	var eventID id.EventID
	switch operation {
	case pb.MessageRedact:
		target := id.EventID(rec.GetString(pb.FieldMessageTarget))
		if target == "" {
			o.fail(rec.Id, fmt.Errorf("redaction has no target event"), true)
			return
		}
		resp, err := cli.RedactEvent(sendCtx, roomID, target, mautrix.ReqRedact{TxnID: rec.GetString(pb.FieldTxnID)})
		if err != nil {
			o.fail(rec.Id, err, isPermanentSendError(err))
			return
		}
		eventID = resp.EventID
	default:
		evtType := event.Type{Type: rec.GetString(pb.FieldEventType), Class: event.MessageEventType}
		content := rec.Get(pb.FieldContent)
		if operation == pb.MessageEdit {
			target := id.EventID(rec.GetString(pb.FieldMessageTarget))
			if target == "" {
				o.fail(rec.Id, fmt.Errorf("edit has no target event"), true)
				return
			}
			var final event.MessageEventContent
			recordutil.DecodeJSON(rec, pb.FieldContent, &final)
			if final.Body == "" {
				o.fail(rec.Id, fmt.Errorf("edit has no final content"), true)
				return
			}
			content = editMessageContent(final, target)
			evtType = event.EventMessage
		}

		sendType := evtType
		sendContent := content
		if o.bot.IsEncrypted(roomID) {
			crypto := o.bot.Crypto()
			if crypto == nil {
				o.fail(rec.Id, fmt.Errorf("room is encrypted but E2EE is not available; refusing to send plaintext"), true)
				return
			}
			encrypted, err := crypto.Encrypt(sendCtx, roomID, evtType, content)
			if err != nil {
				o.fail(rec.Id, fmt.Errorf("encrypt message: %w", err), false)
				return
			}
			sendType = event.EventEncrypted
			sendContent = encrypted
		}
		resp, err := cli.SendMessageEvent(sendCtx, roomID, sendType, sendContent,
			mautrix.ReqSendEvent{TransactionID: rec.GetString(pb.FieldTxnID)})
		if err != nil {
			o.fail(rec.Id, err, isPermanentSendError(err))
			return
		}
		eventID = resp.EventID
	}

	if err := o.messageSent(rec.Id, eventID); err != nil {
		o.log.Warn().Err(err).Msg("failed to mark outbox row as sent")
		// Leave the row retryable instead of stuck in "sending" until restart.
		// The homeserver deduplicates the retry by the persisted transaction ID.
		o.fail(rec.Id, fmt.Errorf("record sent event: %w", err), false)
		return
	}
	o.complete(rec.GetString(pb.FieldTxnID), DeliveryOutcome{TxnID: rec.GetString(pb.FieldTxnID), EventID: eventID})
}

// complete removes and invokes one in-process delivery callback. Callback
// panics are contained so they can never stop outbox dispatch.
func (o *Outbox) complete(txnID string, outcome DeliveryOutcome) {
	o.callbacksMu.Lock()
	callback := o.callbacks[txnID]
	delete(o.callbacks, txnID)
	o.callbacksMu.Unlock()
	if callback == nil {
		return
	}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				o.log.Error().Interface("panic", rec).Str("txn_id", txnID).Msg("outbox delivery callback panicked")
			}
		}()
		callback(outcome)
	}()
}

// editMessageContent wraps the final content as a Matrix m.replace edit. The
// fallback body is only rendered by clients without edit support; supporting
// clients read m.new_content. Reply/thread metadata belongs to the original
// placeholder and is deliberately absent from the replacement content.
func editMessageContent(final event.MessageEventContent, target id.EventID) event.MessageEventContent {
	inner := final
	inner.RelatesTo = nil
	inner.NewContent = nil
	outer := inner
	outer.NewContent = &inner
	outer.Body = "* " + inner.Body
	outer.RelatesTo = &event.RelatesTo{Type: event.RelReplace, EventID: target}
	return outer
}

// claim atomically moves one due row to sending. Reloading inside the
// transaction is important: a response may settle a placeholder while the
// dispatcher is working through an earlier query snapshot.
func (o *Outbox) claim(recID string) (*core.Record, bool) {
	var claimed *core.Record
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, recID)
		if err != nil {
			return err
		}
		status := rec.GetString(pb.FieldStatus)
		if status != pb.OutboxPending && status != pb.OutboxFailed {
			return nil
		}
		rec.Set(pb.FieldStatus, pb.OutboxSending)
		if err := tx.Save(rec); err != nil {
			return err
		}
		claimed = rec
		return nil
	})
	if err != nil {
		o.log.Warn().Err(err).Msg("failed to mark outbox row as sending")
		return nil, false
	}
	return claimed, claimed != nil
}

// fail records a failed attempt. It returns true when the row is permanently
// abandoned and a lifecycle fallback may be required. The update reloads the
// row so a concurrently recorded final response is never overwritten.
func (o *Outbox) fail(recID string, err error, permanent bool) bool {
	dead := false
	txnID := ""
	txErr := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, loadErr := tx.FindRecordById(pb.CollectionOutbox, recID)
		if loadErr != nil {
			return loadErr
		}
		txnID = rec.GetString(pb.FieldTxnID)
		attempts := rec.GetInt(pb.FieldAttempts) + 1
		rec.Set(pb.FieldAttempts, attempts)
		rec.Set(pb.FieldLastError, truncateErrorMessage(err.Error()))
		if permanent || attempts >= outboxMaxAttempts {
			rec.Set(pb.FieldStatus, pb.OutboxDead)
			dead = true
			return tx.Save(rec)
		}
		backoff := time.Duration(1<<min(attempts, 10)) * 2 * time.Second
		if delay, ok := retryAfter(err); ok {
			backoff = delay
		}
		rec.Set(pb.FieldStatus, pb.OutboxFailed)
		rec.Set(pb.FieldNextAttemptAt, time.Now().UTC().Add(backoff))
		return tx.Save(rec)
	})
	if txErr != nil {
		o.log.Warn().Err(txErr).Msg("failed to persist outbox failure")
		return false
	}
	if !dead {
		return false
	}
	o.log.Error().Err(err).
		Str("outbox_id", recID).
		Msg("outbox message dead-lettered")
	o.messageDead(recID)
	o.complete(txnID, DeliveryOutcome{TxnID: txnID, Err: err, Permanent: true})
	return true
}

// settle removes a conditional notification that no longer has a destination.
// Unlike a failed send it has no retry or lifecycle fallback to preserve.
func (o *Outbox) settle(recID, reason string) {
	txnID := ""
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, recID)
		if err != nil {
			return err
		}
		txnID = rec.GetString(pb.FieldTxnID)
		return tx.Delete(rec)
	})
	if err != nil {
		o.log.Warn().Err(err).Str("outbox_id", recID).Msg("failed to settle undeliverable notification")
		return
	}
	o.log.Info().Str("outbox_id", recID).Str("reason", reason).Msg("notification skipped")
	o.complete(txnID, DeliveryOutcome{TxnID: txnID, Err: errors.New(reason), Permanent: true})
}

func (o *Outbox) cancel(recID, reason string) {
	txnID := ""
	err := o.bot.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById(pb.CollectionOutbox, recID)
		if err != nil {
			return err
		}
		txnID = rec.GetString(pb.FieldTxnID)
		rec.Set(pb.FieldStatus, pb.OutboxDead)
		rec.Set(pb.FieldLastError, reason)
		return tx.Save(rec)
	})
	if err != nil {
		o.log.Warn().Err(err).Str("outbox_id", recID).Msg("failed to cancel superseded outbox row")
		return
	}
	o.complete(txnID, DeliveryOutcome{TxnID: txnID, Err: errors.New(reason), Permanent: true})
}

// asHTTPError extracts the HTTP response metadata from a protocol client error.
func asHTTPError(err error) (mautrix.HTTPError, bool) {
	var httpErr mautrix.HTTPError
	if err == nil || !errors.As(err, &httpErr) {
		return mautrix.HTTPError{}, false
	}
	return httpErr, true
}

func isPermanentSendError(err error) bool {
	if errors.Is(err, mautrix.MForbidden) {
		return true
	}
	httpErr, ok := asHTTPError(err)
	if ok && httpErr.Response != nil {
		switch httpErr.Response.StatusCode {
		case 400, 403, 404, 413:
			return true
		}
	}
	return false
}

func retryAfter(err error) (time.Duration, bool) {
	httpErr, ok := asHTTPError(err)
	if !ok || httpErr.Response == nil || httpErr.Response.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	var body struct {
		RetryAfterMS int `json:"retry_after_ms"`
	}
	if json.Unmarshal([]byte(httpErr.ResponseBody), &body) == nil && body.RetryAfterMS > 0 {
		return time.Duration(body.RetryAfterMS) * time.Millisecond, true
	}
	if value := strings.TrimSpace(httpErr.Response.Header.Get("Retry-After")); value != "" {
		if seconds, parseErr := strconv.Atoi(value); parseErr == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second, true
		}
		if at, parseErr := http.ParseTime(value); parseErr == nil {
			if delay := time.Until(at); delay > 0 {
				return delay, true
			}
		}
	}
	return 5 * time.Second, true
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// truncateErrorMessage bounds error text before it reaches the validation layer.
func truncateErrorMessage(message string) string {
	const max = 8 << 10
	if len(message) <= max {
		return message
	}
	return message[:max]
}
