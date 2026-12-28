// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
}

// NewOutbox creates the queue for a bot.
func NewOutbox(b *Bot) *Outbox {
	return &Outbox{
		bot:  b,
		log:  b.log.With().Str("component", "outbox").Logger(),
		wake: make(chan struct{}, 1),
	}
}

// Enqueue stores a message and wakes the sender. The returned transaction ID
// identifies the row for auditing.
func (o *Outbox) Enqueue(roomID id.RoomID, evtType event.Type, content any, origin string) (string, error) {
	obj, err := recordutil.JSONValue(content)
	if err != nil {
		return "", fmt.Errorf("encode outbox content: %w", err)
	}

	collection, err := o.bot.app.FindCollectionByNameOrId(pb.CollectionOutbox)
	if err != nil {
		return "", fmt.Errorf("outbox collection: %w", err)
	}
	txnID := fmt.Sprintf("%s-%d-%s", o.bot.UserID(), time.Now().UnixNano(), randomHex(6))
	rec := core.NewRecord(collection)
	rec.Set(pb.FieldRoomID, string(roomID))
	rec.Set(pb.FieldEventType, evtType.Type)
	rec.Set(pb.FieldContent, obj)
	rec.Set(pb.FieldTxnID, txnID)
	rec.Set(pb.FieldStatus, pb.OutboxPending)
	rec.Set(pb.FieldAttempts, 0)
	rec.Set(pb.FieldNextAttemptAt, time.Now().UTC())
	rec.Set(pb.FieldCreatedBy, origin)

	if err := o.bot.app.Save(rec); err != nil {
		return "", fmt.Errorf("queue message: %w", err)
	}
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return txnID, nil
}

// Run processes the queue until the context is cancelled.
func (o *Outbox) Run(ctx context.Context) {
	defer o.wg.Wait()
	// Single-replica deployment: any row still marked "sending" is from a
	// previous process that died mid-send and must be retried.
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
	if cli == nil {
		// Leave the row pending/failed and retry when the client reconnects.
		return
	}
	rec.Set(pb.FieldStatus, pb.OutboxSending)
	if err := o.bot.app.Save(rec); err != nil {
		o.log.Warn().Err(err).Msg("failed to mark outbox row as sending")
		return
	}

	roomID := id.RoomID(rec.GetString(pb.FieldRoomID))
	evtType := event.Type{Type: rec.GetString(pb.FieldEventType), Class: event.MessageEventType}
	content := rec.Get(pb.FieldContent)

	sendType := evtType
	sendContent := content
	if o.bot.IsEncrypted(roomID) {
		crypto := o.bot.Crypto()
		if crypto == nil {
			o.fail(ctx, rec, fmt.Errorf("room is encrypted but E2EE is not available; refusing to send plaintext"), true)
			return
		}
		encrypted, err := crypto.Encrypt(ctx, roomID, evtType, content)
		if err != nil {
			o.fail(ctx, rec, fmt.Errorf("encrypt message: %w", err), false)
			return
		}
		sendType = event.EventEncrypted
		sendContent = encrypted
	}

	sendCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := cli.SendMessageEvent(sendCtx, roomID, sendType, sendContent,
		mautrix.ReqSendEvent{TransactionID: rec.GetString(pb.FieldTxnID)})
	if err != nil {
		o.fail(ctx, rec, err, isPermanentSendError(err))
		return
	}

	rec.Set(pb.FieldStatus, pb.OutboxSent)
	rec.Set(pb.FieldSentEventID, string(resp.EventID))
	rec.Set(pb.FieldLastError, "")
	if err := o.bot.app.Save(rec); err != nil {
		o.log.Warn().Err(err).Msg("failed to mark outbox row as sent")
	}
}

func (o *Outbox) fail(ctx context.Context, rec *core.Record, err error, permanent bool) {
	if isAuthError(err) && o.bot.cfg.Matrix.E2EE {
		// Appservice re-authentication is automatic. Do not consume delivery
		// attempts or dead-letter messages while the token is being replaced.
		if cli := o.bot.Client(); cli != nil {
			o.wg.Add(1)
			go func() {
				defer o.wg.Done()
				retryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				if rerr := o.bot.recoverAuth(retryCtx, cli); rerr != nil {
					o.log.Warn().Err(rerr).Msg("appservice re-authentication failed")
				}
			}()
		}
		rec.Set(pb.FieldStatus, pb.OutboxFailed)
		rec.Set(pb.FieldLastError, "Matrix appservice authentication rejected: "+err.Error())
		rec.Set(pb.FieldNextAttemptAt, time.Now().UTC().Add(5*time.Second))
		if serr := o.bot.app.Save(rec); serr != nil {
			o.log.Warn().Err(serr).Msg("failed to park outbox row during appservice re-authentication")
		}
		return
	}
	attempts := rec.GetInt(pb.FieldAttempts) + 1
	rec.Set(pb.FieldAttempts, attempts)
	rec.Set(pb.FieldLastError, err.Error())

	if permanent || attempts >= outboxMaxAttempts {
		rec.Set(pb.FieldStatus, pb.OutboxDead)
		o.log.Error().Err(err).
			Str("room_id", rec.GetString(pb.FieldRoomID)).
			Int("attempts", attempts).
			Msg("outbox message dead-lettered")
		if saveErr := o.bot.app.Save(rec); saveErr != nil {
			o.log.Warn().Err(saveErr).Msg("failed to persist dead-lettered outbox row")
		}
		return
	}

	backoff := time.Duration(1<<min(attempts, 10)) * 2 * time.Second
	if delay, ok := retryAfter(err); ok {
		backoff = delay
	}
	rec.Set(pb.FieldStatus, pb.OutboxFailed)
	rec.Set(pb.FieldNextAttemptAt, time.Now().UTC().Add(backoff))
	if serr := o.bot.app.Save(rec); serr != nil {
		o.log.Warn().Err(serr).Msg("failed to reschedule outbox row")
	}
}

func isPermanentSendError(err error) bool {
	if errors.Is(err, mautrix.MForbidden) {
		return true
	}
	var httpErr *mautrix.HTTPError
	if errors.As(err, &httpErr) && httpErr.Response != nil {
		switch httpErr.Response.StatusCode {
		case 400, 403, 404, 413:
			return true
		}
	}
	return false
}

func retryAfter(err error) (time.Duration, bool) {
	var httpErr *mautrix.HTTPError
	if !errors.As(err, &httpErr) {
		return 0, false
	}
	if httpErr.Response == nil || httpErr.Response.StatusCode != 429 {
		return 0, false
	}
	var body struct {
		RetryAfterMS int `json:"retry_after_ms"`
	}
	if json.Unmarshal([]byte(httpErr.ResponseBody), &body) == nil && body.RetryAfterMS > 0 {
		return time.Duration(body.RetryAfterMS) * time.Millisecond, true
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
