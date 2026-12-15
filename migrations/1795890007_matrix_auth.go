// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

	"github.com/plauderparty/butler/internal/pb"
)

func init() {
	m.Register(upMatrixAuth, downMatrixAuth, "1795890007_matrix_auth.go")
}

// upMatrixAuth creates the singleton that holds encrypted Matrix session
// credentials. The payload is sealed by the application; the collection only
// stores ciphertext and a revision used for optimistic concurrency.
func upMatrixAuth(app core.App) error {
	auth := core.NewBaseCollection(pb.CollectionMatrixAuth)
	auth.Fields.Add(
		longText(pb.FieldAuthPayload),
		integer(pb.FieldAuthRevision),
	)
	return createCollection(app, auth)
}

func downMatrixAuth(app core.App) error {
	return dropCollection(app, pb.CollectionMatrixAuth)
}
