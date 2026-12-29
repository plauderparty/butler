// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/pb"
)

func loadCryptoStatus(app core.App) (*core.Record, bool, error) {
	rec, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load crypto status: %w", err)
	}
	return rec, true, nil
}

func loadOrNewCryptoStatus(app core.App) (*core.Record, error) {
	rec, exists, err := loadCryptoStatus(app)
	if err != nil || exists {
		return rec, err
	}
	collection, err := app.FindCollectionByNameOrId(pb.CollectionCryptoStatus)
	if err != nil {
		return nil, fmt.Errorf("load crypto status collection: %w", err)
	}
	rec = core.NewRecord(collection)
	rec.Id = pb.CryptoStatusRecordID
	return rec, nil
}

// storedCryptoDeviceID reads the active E2EE device identity from the
// bot_crypto_status singleton. A missing row or an empty device_id intentionally
// means "no active E2EE identity": startup creates a fresh device.
func (b *Bot) storedCryptoDeviceID() (id.DeviceID, bool, error) {
	rec, exists, err := loadCryptoStatus(b.app)
	if err != nil || !exists {
		return "", false, err
	}
	raw := strings.TrimSpace(rec.GetString(pb.FieldDeviceID))
	if raw == "" {
		return "", false, nil
	}
	return id.DeviceID(raw), true, nil
}

// persistCryptoDeviceID is the single writer of the E2EE device identity. It
// clears status fields belonging to any previous identity; deleting the row
// requests a fresh identity on the next startup.
func (b *Bot) persistCryptoDeviceID(ctx context.Context, deviceID id.DeviceID) error {
	if deviceID == "" {
		return errors.New("crypto device ID must not be empty")
	}
	app := b.app.WithContext(ctx)
	rec, err := loadOrNewCryptoStatus(app)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldUserID, string(b.UserID()))
	rec.Set(pb.FieldDeviceID, string(deviceID))
	rec.Set(pb.FieldFingerprint, "")
	rec.Set(pb.FieldIdentityKey, "")
	rec.Set(pb.FieldSigningKey, "")
	rec.Set(pb.FieldOTKCount, 0)
	rec.Set(pb.FieldLastKeySync, nil)
	rec.Set(pb.FieldE2EEEnabled, false)
	rec.Set(pb.FieldLastError, "")
	if err := app.Save(rec); err != nil {
		return fmt.Errorf("save crypto device identity: %w", err)
	}
	return nil
}

// saveCryptoStatus updates diagnostic fields without touching the device
// identity. Device identity changes go through persistCryptoDeviceID.
func (b *Bot) saveCryptoStatus(ctx context.Context, helper *cryptohelper.CryptoHelper, lastErr string) error {
	app := b.app.WithContext(ctx)
	rec, err := loadOrNewCryptoStatus(app)
	if err != nil {
		return err
	}
	rec.Set(pb.FieldUserID, string(b.UserID()))
	rec.Set(pb.FieldE2EEEnabled, helper != nil)
	rec.Set(pb.FieldLastError, lastErr)
	if helper != nil {
		ident := helper.Machine().OwnIdentity()
		rec.Set(pb.FieldFingerprint, helper.Machine().Fingerprint())
		if ident != nil {
			rec.Set(pb.FieldIdentityKey, string(ident.IdentityKey))
			rec.Set(pb.FieldSigningKey, string(ident.SigningKey))
		}
		rec.Set(pb.FieldLastKeySync, time.Now().UTC())
	}
	return app.Save(rec)
}
