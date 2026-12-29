// SPDX-License-Identifier: GPL-3.0-or-later

// Package pbutil owns the second SQLite connection to PocketBase's data.db.
//
// PocketBase and mautrix both use modernc.org/sqlite. Sharing one file keeps
// the deployment to a single database, which means PocketBase's VACUUM INTO
// backups automatically include the Matrix state and E2EE key material.
package pbutil

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"
	"time"

	"go.mau.fi/util/dbutil"

	_ "modernc.org/sqlite"
)

// DB wraps the mautrix database handle so it can be closed before PocketBase
// restores a backup over the live file.
type DB struct {
	mu  sync.RWMutex
	raw *sql.DB
	db  *dbutil.Database
}

// Open connects to <dataDir>/data.db using the same driver and pragmas as
// PocketBase, with a small connection pool to limit write contention.
func Open(dataDir string) (*DB, error) {
	path, err := filepath.Abs(filepath.Join(dataDir, "data.db"))
	if err != nil {
		return nil, fmt.Errorf("resolve data.db path: %w", err)
	}

	q := url.Values{}
	q.Set("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "journal_size_limit(200000000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")

	dsn := "file:" + path + "?" + q.Encode()

	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	raw.SetMaxOpenConns(8)
	raw.SetMaxIdleConns(4)
	raw.SetConnMaxIdleTime(3 * time.Minute)

	if err := raw.Ping(); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("ping %s: %w", path, err)
	}

	db, err := dbutil.NewWithDB(raw, "sqlite3")
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("wrap mautrix database: %w", err)
	}

	return &DB{raw: raw, db: db}, nil
}

// Database returns the borrowed mautrix-compatible handle. Callers must not
// close it; only Close on the owning pbutil.DB releases the connection. It is
// nil after Close.
func (d *DB) Database() *dbutil.Database {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.db
}

// Close releases the connection. It is safe to call more than once.
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.raw == nil {
		return nil
	}
	err := d.raw.Close()
	d.raw = nil
	d.db = nil
	if err != nil {
		return fmt.Errorf("close mautrix database: %w", err)
	}
	return nil
}

// Closed reports whether the handle has been released.
func (d *DB) Closed() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.raw == nil
}
