// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/config"
)

// LoginResult is printed by the `login` subcommand.
type LoginResult struct {
	UserID      id.UserID
	DeviceID    id.DeviceID
	AccessToken string
}

// Login creates (or reuses) a dedicated bot device and returns its access
// token. Reusing the same device ID is what keeps the E2EE identity stable.
func Login(ctx context.Context, cfg *config.Config) (*LoginResult, error) {
	if cfg.Matrix.HomeserverURL == "" {
		return nil, errors.New("MATRIX_HOMESERVER_URL is required")
	}
	if cfg.Matrix.UserID == "" {
		return nil, errors.New("MATRIX_USER_ID is required")
	}
	if cfg.Matrix.Password == "" {
		return nil, errors.New("MATRIX_PASSWORD is required for `butler login`")
	}
	if cfg.Matrix.DeviceID == "" {
		return nil, errors.New("MATRIX_DEVICE_ID is required")
	}

	cli, err := mautrix.NewClient(cfg.Matrix.HomeserverURL, id.UserID(cfg.Matrix.UserID), "")
	if err != nil {
		return nil, fmt.Errorf("create client: %w", err)
	}

	loginCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	resp, err := cli.Login(loginCtx, &mautrix.ReqLogin{
		Type: mautrix.AuthTypePassword,
		Identifier: mautrix.UserIdentifier{
			Type: mautrix.IdentifierTypeUser,
			User: cfg.Matrix.UserID,
		},
		Password:                 cfg.Matrix.Password,
		DeviceID:                 id.DeviceID(cfg.Matrix.DeviceID),
		InitialDeviceDisplayName: cfg.Matrix.DeviceName,
	})
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	if resp.DeviceID != "" {
		cli.DeviceID = resp.DeviceID
	}
	cli.AccessToken = resp.AccessToken

	who, err := cli.Whoami(loginCtx)
	if err != nil {
		return nil, fmt.Errorf("whoami after login: %w", err)
	}
	if who.UserID != id.UserID(cfg.Matrix.UserID) {
		return nil, fmt.Errorf("logged in as %s, expected %s", who.UserID, cfg.Matrix.UserID)
	}

	return &LoginResult{
		UserID:      who.UserID,
		DeviceID:    who.DeviceID,
		AccessToken: resp.AccessToken,
	}, nil
}
