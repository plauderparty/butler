// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"
)

var (
	// ErrNotServerAdmin means the homeserver accepted the request but refused
	// it because Butler is not a server administrator.
	ErrNotServerAdmin = errors.New("butler is not a homeserver administrator")
	// ErrAdminUnsupported means the homeserver does not serve the admin API
	// Butler needs. Features requiring forced joins must stay inactive.
	ErrAdminUnsupported = errors.New("homeserver does not support the admin join API")
)

// AdminJoiner is the narrow privileged capability used by Space enrollment.
// Implementations must never expose generic account administration to tools.
type AdminJoiner interface {
	Check(context.Context) error
	JoinLocalUser(ctx context.Context, roomID id.RoomID, userID id.UserID) error
}

type tuwunelAdminJoiner struct {
	bot *Bot
}

func newTuwunelAdminJoiner(b *Bot) AdminJoiner { return &tuwunelAdminJoiner{bot: b} }

func (a *tuwunelAdminJoiner) Check(ctx context.Context) error {
	cli := a.bot.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	values := url.Values{"limit": {"1"}, "deactivated": {"false"}}
	endpoint := a.adminURL("/_synapse/admin/v2/users", values.Encode())
	_, err := cli.MakeRequest(ctx, http.MethodGet, endpoint, nil, nil)
	if err == nil {
		return nil
	}
	var httpErr mautrix.HTTPError
	if errors.As(err, &httpErr) {
		status := 0
		if httpErr.Response != nil {
			status = httpErr.Response.StatusCode
		}
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: %v", ErrNotServerAdmin, err)
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return fmt.Errorf("%w: %v", ErrAdminUnsupported, err)
		}
	}
	return err
}

func (a *tuwunelAdminJoiner) JoinLocalUser(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	cli := a.bot.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	endpoint := a.adminURL("/_synapse/admin/v1/join/"+url.PathEscape(string(roomID)), "")
	body := struct {
		UserID string `json:"user_id"`
	}{UserID: string(userID)}
	_, err := cli.MakeFullRequest(ctx, mautrix.FullRequest{
		Method:          http.MethodPost,
		URL:             endpoint,
		RequestJSON:     body,
		MaxAttempts:     1,
		BackoffDuration: 0,
	})
	if err == nil {
		return nil
	}
	var httpErr mautrix.HTTPError
	if errors.As(err, &httpErr) {
		status := 0
		if httpErr.Response != nil {
			status = httpErr.Response.StatusCode
		}
		switch {
		case status == http.StatusUnauthorized:
			return fmt.Errorf("%w: %v", ErrNotServerAdmin, err)
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			return fmt.Errorf("%w: %v", ErrAdminUnsupported, err)
		case status == http.StatusForbidden:
			return fmt.Errorf("admin join refused: %w", err)
		}
	}
	return err
}

func (a *tuwunelAdminJoiner) adminURL(path, query string) string {
	cli := a.bot.Client()
	base := a.bot.cfg.Matrix.HomeserverURL
	if cli != nil && cli.HomeserverURL != nil {
		base = cli.HomeserverURL.String()
	}
	endpoint := strings.TrimRight(base, "/") + path
	if query != "" {
		endpoint += "?" + query
	}
	return endpoint
}
