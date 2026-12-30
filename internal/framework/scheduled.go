// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"

	"github.com/plauderparty/butler/internal/framework/store"
)

// ErrScheduledExists means the feature already has a pending obligation with
// that key.
var ErrScheduledExists = store.ErrScheduledExists

// ScheduledMessage is a pending recipient notification owned by one feature.
// Keys are unique within the feature, allowing a feature to use a user ID as
// the key and make "one pending item per user" a database invariant.
type ScheduledMessage = store.ScheduledMessage

// ScheduledMessagesAPI is the feature-scoped durable schedule. The framework
// wakes due rows, builds the Matrix mention and transfers them to the outbox.
type ScheduledMessagesAPI struct {
	store   *store.Store
	feature string
}

func (a *ScheduledMessagesAPI) Put(ctx context.Context, message ScheduledMessage) error {
	message.Feature = a.feature
	return a.store.PutScheduled(ctx, message)
}

func (a *ScheduledMessagesAPI) Get(ctx context.Context, key string) (ScheduledMessage, bool, error) {
	return a.store.GetScheduled(ctx, a.feature, key)
}

func (a *ScheduledMessagesAPI) List(ctx context.Context) ([]ScheduledMessage, error) {
	return a.store.ListScheduled(ctx, a.feature)
}

func (a *ScheduledMessagesAPI) Delete(ctx context.Context, key string) (bool, error) {
	return a.store.DeleteScheduled(ctx, a.feature, key)
}

func (a *ScheduledMessagesAPI) DeleteExact(ctx context.Context, message ScheduledMessage) (bool, error) {
	message.Feature = a.feature
	return a.store.DeleteScheduledExact(ctx, message)
}
