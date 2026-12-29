// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
)

// AttachClientForTest installs a client without running the connection loop.
// It exists for framework integration tests that need a fake homeserver.
func (b *Bot) AttachClientForTest(cli *mautrix.Client) { b.setClient(cli) }

// RecordEvent feeds a synthetic event into the normal handler for tests.
func (b *Bot) RecordEvent(ctx context.Context, evt *event.Event) { b.handleEvent(ctx, evt) }

// RunJoinQueueForTest starts the rate-limited join worker used by features.
func (b *Bot) RunJoinQueueForTest(ctx context.Context) { go b.joins.Run(ctx) }

// SetReadyForTest marks the connection caches ready without running a
// connection loop.
func (b *Bot) SetReadyForTest(ready bool) { b.cacheReady.Store(ready) }
