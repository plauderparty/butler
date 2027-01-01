// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

// openCryptoStore returns a crypto store over PocketBase's data.db connection
// pool. Only protocol key material and device state live here; Matrix room
// observations stay in the disposable in-memory projection.
func (b *Bot) openCryptoStore(ctx context.Context) (*crypto.SQLCryptoStore, error) {
	raw, err := pocketBaseSQLDB(b.app)
	if err != nil {
		return nil, err
	}
	db, err := dbutil.NewWithDB(raw, "sqlite3")
	if err != nil {
		return nil, fmt.Errorf("wrap protocol database: %w", err)
	}
	store := crypto.NewSQLCryptoStore(
		db,
		dbutil.ZeroLogger(b.log.With().Str("db_section", "crypto").Logger()),
		"",
		"",
		b.cfg.Matrix.PickleKey,
	)
	if err := store.DB.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("upgrade crypto state store: %w", err)
	}
	return store, nil
}

func pocketBaseSQLDB(app core.App) (*sql.DB, error) {
	builder := app.NonconcurrentDB()
	if builder == nil {
		return nil, errors.New("PocketBase database is unavailable")
	}
	if unwrapped := builder.Unwrap(); unwrapped != nil {
		builder = unwrapped
	}
	db, ok := builder.(*dbx.DB)
	if !ok {
		return nil, fmt.Errorf("unexpected PocketBase database builder %T", builder)
	}
	raw := db.DB()
	if raw == nil {
		return nil, errors.New("PocketBase database connection is closed")
	}
	return raw, nil
}

// resetCryptoStore clears every local protocol crypto table while preserving
// the schema/version table, the account-level cross-signing seeds and all
// PocketBase/application tables. The store handle is then prepared for a
// brand-new Olm account under deviceID.
func (b *Bot) resetCryptoStore(ctx context.Context, store *crypto.SQLCryptoStore, deviceID id.DeviceID) error {
	if store == nil || store.DB == nil || store.DB.RawDB == nil {
		return errors.New("crypto state store is unavailable")
	}
	raw := store.DB.RawDB
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin clear crypto state: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	rows, err := tx.QueryContext(ctx, `
		SELECT name
		FROM sqlite_master
		WHERE type = 'table' AND name LIKE 'crypto_%' AND name <> 'crypto_version'
		ORDER BY name
	`)
	if err != nil {
		return fmt.Errorf("list crypto state tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan crypto state table: %w", err)
		}
		if !strings.HasPrefix(name, "crypto_") || name == "crypto_version" {
			_ = rows.Close()
			return fmt.Errorf("refuse to clear unexpected crypto table %q", name)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate crypto state tables: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close crypto state table list: %w", err)
	}
	for _, table := range tables {
		if table == "crypto_secrets" {
			if _, err := tx.ExecContext(
				ctx,
				`DELETE FROM "crypto_secrets" WHERE NOT (account_id = ? AND name = ?)`,
				"",
				string(crossSigningSecretsName),
			); err != nil {
				return fmt.Errorf("clear crypto table %s: %w", table, err)
			}
			continue
		}
		query := `DELETE FROM "` + strings.ReplaceAll(table, `"`, `""`) + `"`
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("clear crypto table %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit clear crypto state: %w", err)
	}
	committed = true

	store.DeviceID = deviceID
	store.Account = nil
	store.SyncToken = ""
	store.InitFields()
	return nil
}
