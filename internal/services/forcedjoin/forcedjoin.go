// SPDX-License-Identifier: GPL-3.0-or-later

// Package forcedjoin isolates homeserver-specific privileged joins. It never
// exposes generic account administration. Tuwunel supports the narrow admin
// join endpoint; other homeservers fall back to invitations.
package forcedjoin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/matrix"
)

var (
	ErrNotServerAdmin = errors.New("butler is not a homeserver administrator")
	ErrUnsupported    = errors.New("homeserver does not support forced joins")
)

// IsCapabilityError reports whether err means forced joins cannot be used on
// the configured homeserver.
func IsCapabilityError(err error) bool {
	return errors.Is(err, ErrNotServerAdmin) || errors.Is(err, ErrUnsupported)
}

func classifyAdminStatus(status int, err error) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %v", ErrNotServerAdmin, err)
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	default:
		return err
	}
}

func httpStatus(err error) int {
	var httpErr mautrix.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Response == nil {
		return 0
	}
	return httpErr.Response.StatusCode
}

type Service struct {
	bot *matrix.Bot

	mu        sync.Mutex
	checkedAt time.Time
	available bool
	err       error
	ttl       time.Duration
}

func New(bot *matrix.Bot) *Service {
	return &Service{bot: bot, ttl: 5 * time.Minute}
}

// Availability probes the configured homeserver. The result is cached briefly.
func (s *Service) Availability(ctx context.Context) (bool, error) {
	s.mu.Lock()
	if !s.checkedAt.IsZero() && time.Since(s.checkedAt) < s.ttl {
		ok, err := s.available, s.err
		s.mu.Unlock()
		return ok, err
	}
	s.mu.Unlock()
	ok, err := s.probe(ctx)
	s.mu.Lock()
	s.checkedAt = time.Now()
	s.available = ok
	s.err = err
	s.mu.Unlock()
	return ok, err
}

func (s *Service) Invalidate() {
	s.mu.Lock()
	s.checkedAt = time.Time{}
	s.mu.Unlock()
}

func (s *Service) probe(ctx context.Context) (bool, error) {
	cli := s.bot.Client()
	if cli == nil {
		return false, errors.New("matrix client is not connected")
	}
	values := url.Values{"limit": {"1"}, "deactivated": {"false"}}
	endpoint := s.adminURL("/_synapse/admin/v2/users", values.Encode())
	_, err := cli.MakeRequest(ctx, http.MethodGet, endpoint, nil, nil)
	if err == nil {
		return true, nil
	}
	if status := httpStatus(err); status != 0 {
		return false, classifyAdminStatus(status, err)
	}
	return false, err
}

// JoinLocalUser asks a Tuwunel homeserver to add a local user to a room.
func (s *Service) JoinLocalUser(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	cli := s.bot.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	endpoint := s.adminURL("/_synapse/admin/v1/join/"+url.PathEscape(string(roomID)), "")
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
	if status := httpStatus(err); status != 0 {
		return classifyAdminStatus(status, err)
	}
	return err
}

func (s *Service) adminURL(path, query string) string {
	cli := s.bot.Client()
	base := s.bot.Config().Matrix.HomeserverURL
	if cli != nil && cli.HomeserverURL != nil {
		base = cli.HomeserverURL.String()
	}
	endpoint := strings.TrimRight(base, "/") + path
	if query != "" {
		endpoint += "?" + query
	}
	return endpoint
}
