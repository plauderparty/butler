// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const defaultQueryPageSize = 200

// findAllByFilter loads every matching record using stable pagination. It is
// used for maintenance workers where silently dropping rows beyond an
// arbitrary limit would strand invites or enrollment work.
func findAllByFilter(app core.App, collection, filter, sort string, params map[string]any) ([]*core.Record, error) {
	var out []*core.Record
	offset := 0
	for {
		page, err := app.FindRecordsByFilter(collection, filter, sort, defaultQueryPageSize, offset, params)
		if err != nil {
			return out, err
		}
		out = append(out, page...)
		if len(page) < defaultQueryPageSize {
			return out, nil
		}
		offset += len(page)
	}
}
