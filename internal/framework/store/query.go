// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const queryPageSize = 200

// listAllRecords pages through a PocketBase collection with a deterministic
// ordering. Store list APIs must never silently truncate durable intent.
func listAllRecords(
	ctx context.Context,
	app core.App,
	collection, filter, sort string,
	params dbx.Params,
) ([]*core.Record, error) {
	if sort == "" {
		sort = "id"
	} else {
		sort += ",id"
	}
	app = app.WithContext(ctx)
	var out []*core.Record
	for offset := 0; ; offset += queryPageSize {
		page, err := app.FindRecordsByFilter(collection, filter, sort, queryPageSize, offset, params)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < queryPageSize {
			return out, nil
		}
	}
}
