// SPDX-License-Identifier: GPL-3.0-or-later

// Package store owns all PocketBase persistence used by the feature framework:
// feature settings, channel policies, feature state documents and durable
// jobs. Collections are superuser-only and defined in the baseline migration.
package store

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

type Store struct {
	app core.App
}

func New(app core.App) *Store {
	return &Store{app: app}
}

func (s *Store) App() core.App { return s.app }
