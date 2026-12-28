// SPDX-License-Identifier: GPL-3.0-or-later

package memberfollow

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

type coreRecord = core.Record

func newRecord(collection *core.Collection) *core.Record { return core.NewRecord(collection) }
