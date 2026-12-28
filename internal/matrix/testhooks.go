// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import "maunium.net/go/mautrix"

// AttachClientForTest installs a client without running the connection loop.
// It exists for framework integration tests that need a fake homeserver.
func (b *Bot) AttachClientForTest(cli *mautrix.Client) { b.setClient(cli) }
