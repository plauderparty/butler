// SPDX-License-Identifier: GPL-3.0-or-later

package framework

import (
	"context"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/framework/store"
)

const scheduledBatch = 200

// RunScheduled transfers due feature notifications to the durable outbox. The
// PocketBase cron job calls it once a minute; the database due time, not the
// tick, determines what is ready, so missed ticks are handled on the next run.
func (r *Registry) RunScheduled(ctx context.Context, now time.Time) error {
	r.mu.RLock()
	bot, st := r.bot, r.store
	r.mu.RUnlock()
	if bot == nil || st == nil {
		return nil
	}
	var result error
	dispatched := 0
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		due, err := st.DueScheduled(ctx, now, scheduledBatch)
		if err != nil {
			return errors.Join(result, err)
		}
		if len(due) == 0 {
			break
		}
		progress := 0
		for _, message := range due {
			ok, err := st.DispatchScheduled(ctx, message, now,
				func(tx core.App, current store.ScheduledMessage) error {
					return bot.QueueMentionInTx(tx, current.RoomID, current.Recipient,
						current.Feature, current.Lead, current.Text)
				})
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if ok {
				dispatched++
				progress++
			}
		}
		if len(due) < scheduledBatch || progress == 0 {
			break
		}
	}
	if dispatched > 0 {
		bot.WakeOutbox()
	}
	return result
}
