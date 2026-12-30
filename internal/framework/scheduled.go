// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework/store"
)

// ErrScheduledExists means the feature already has a pending obligation with
// that key.
var ErrScheduledExists = store.ErrScheduledExists

// ScheduledMessage is a pending recipient notification owned by one feature.
// Keys are unique within the feature, allowing a feature to use a user ID as
// the key and make "one pending item per user" a database invariant.
type ScheduledMessage struct {
	Key       string
	RoomID    id.RoomID
	Recipient id.UserID
	DueAt     time.Time
	Lead      string
	Text      string
}

// ScheduledMessagesAPI is the feature-scoped durable schedule. The framework
// wakes due rows, builds the Matrix mention and transfers them to the outbox.
type ScheduledMessagesAPI struct {
	store   *store.Store
	feature string
}

func (a *ScheduledMessagesAPI) Put(ctx context.Context, message ScheduledMessage) error {
	return a.store.PutScheduled(ctx, store.ScheduledMessage{
		Feature: a.feature, Key: message.Key, RoomID: message.RoomID,
		Recipient: message.Recipient, DueAt: message.DueAt, Lead: message.Lead, Text: message.Text,
	})
}

func (a *ScheduledMessagesAPI) List(ctx context.Context) ([]ScheduledMessage, error) {
	items, err := a.store.ListScheduled(ctx, a.feature)
	if err != nil {
		return nil, err
	}
	out := make([]ScheduledMessage, 0, len(items))
	for _, item := range items {
		out = append(out, ScheduledMessage{
			Key: item.Key, RoomID: item.RoomID, Recipient: item.Recipient,
			DueAt: item.DueAt, Lead: item.Lead, Text: item.Text,
		})
	}
	return out, nil
}

func (a *ScheduledMessagesAPI) Delete(ctx context.Context, key string) (bool, error) {
	return a.store.DeleteScheduled(ctx, a.feature, key)
}

func (a *ScheduledMessagesAPI) DeleteExact(ctx context.Context, message ScheduledMessage) (bool, error) {
	return a.store.DeleteScheduledExact(ctx, store.ScheduledMessage{
		Feature: a.feature, Key: message.Key, RoomID: message.RoomID,
		Recipient: message.Recipient, DueAt: message.DueAt, Lead: message.Lead, Text: message.Text,
	})
}
