// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/matrix"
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
	bot     *matrix.Bot
	store   *store.Store
	feature string
}

func (a *ScheduledMessagesAPI) Put(ctx context.Context, message ScheduledMessage) error {
	message.Feature = a.feature
	if message.RoomID == "" || message.Recipient == "" {
		return errors.New("scheduled message requires room and recipient")
	}
	if a.bot != nil && (a.bot.IsProtectedRoom(message.RoomID) || a.bot.IsProtectedUser(message.Recipient)) {
		return ErrProtectedRoom
	}
	if a.bot != nil && a.bot.Ready() {
		if protected, err := a.bot.HasProtectedMember(ctx, message.RoomID); err != nil {
			return err
		} else if protected {
			return ErrProtectedRoom
		}
	}
	if len(message.Text) > 4000 || len(message.Lead) > 200 {
		return errors.New("scheduled message text is too long")
	}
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
