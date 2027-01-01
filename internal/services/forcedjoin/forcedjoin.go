// SPDX-License-Identifier: GPL-3.0-or-later

// Package forcedjoin isolates homeserver-specific privileged operations.
// Tuwunel supports the narrow admin join endpoint, a read-only room existence
// lookup and room-admin grants; other homeservers fall back to invitations and
// fail closed for admin-dependent cleanup checks. It never exposes generic
// account administration.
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
	"github.com/plauderparty/butler/internal/matrixid"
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

func classifyProbeStatus(status int, err error) error {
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

func httpErrorCode(err error) string {
	var httpErr mautrix.HTTPError
	if !errors.As(err, &httpErr) || httpErr.RespError == nil {
		return ""
	}
	return httpErr.RespError.ErrCode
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
	s := &Service{bot: bot, ttl: 5 * time.Minute}
	if bot != nil {
		bot.OnConnected(func(context.Context) error {
			s.Invalidate()
			return nil
		})
	}
	return s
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
	s.storeProbe(ok, err)
	return ok, err
}

func (s *Service) storeProbe(ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.available = ok
	s.err = err
	if err != nil && !IsCapabilityError(err) {
		// Transport/5xx errors are transient and must not poison the cache.
		s.checkedAt = time.Time{}
		return
	}
	s.checkedAt = time.Now()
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
		return false, classifyProbeStatus(status, err)
	}
	return false, err
}

// classifyJoinError distinguishes loss of the admin capability from failures
// that belong to one room or user, such as an unresolvable room, a ban or
// missing invite permission. Only capability errors may disable forced joins
// for subsequent rooms.
func (s *Service) classifyJoinError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	status := httpStatus(err)
	code := httpErrorCode(err)
	switch {
	case status == http.StatusMethodNotAllowed, code == mautrix.MUnrecognized.ErrCode:
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	case status == http.StatusNotFound && code == mautrix.MNotFound.ErrCode:
		// Tuwunel reports an unknown/unresolvable room as M_NOT_FOUND. The
		// admin endpoint itself is available.
		return matrix.ClassifyRoomJoinError(err)
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusNotFound:
		// The join endpoint uses the same authorization as the admin probe.
		// Probe again to tell a missing admin capability from a room-specific
		// rejection (for example a banned user or an invite permission error).
		ok, probeErr := s.probe(ctx)
		if !ok && IsCapabilityError(probeErr) {
			s.storeProbe(false, probeErr)
			return probeErr
		}
		if ok {
			s.storeProbe(true, nil)
		}
		return err
	default:
		return err
	}
}

// RoomExists performs a read-only Tuwunel/Synapse-compatible admin lookup.
// A resolved room returns (true, nil); an explicit M_NOT_FOUND returns
// (false, nil). Unsupported endpoints, missing admin capability and transport
// errors are returned as errors so callers can fail closed.
func (s *Service) RoomExists(ctx context.Context, roomID id.RoomID) (bool, error) {
	if roomID == "" {
		return false, errors.New("room id is required")
	}
	cli := s.bot.Client()
	if cli == nil {
		return false, errors.New("matrix client is not connected")
	}
	endpoint := s.adminURL("/_synapse/admin/v1/rooms/"+url.PathEscape(string(roomID)), "")
	_, err := cli.MakeRequest(ctx, http.MethodGet, endpoint, nil, nil)
	if err == nil {
		return true, nil
	}
	status := httpStatus(err)
	code := httpErrorCode(err)
	switch {
	case status == http.StatusNotFound && code == mautrix.MNotFound.ErrCode:
		return false, nil
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return false, fmt.Errorf("%w: %v", ErrNotServerAdmin, err)
	case status == http.StatusMethodNotAllowed, status == http.StatusNotFound, code == mautrix.MUnrecognized.ErrCode:
		// M_NOT_FOUND was handled above; any other 404 or an explicit
		// M_UNRECOGNIZED means the read-only admin lookup is unavailable.
		return false, fmt.Errorf("%w: %v", ErrUnsupported, err)
	default:
		return false, err
	}
}

// MakeRoomAdmin grants room-administrator power to userID in roomID through
// the Tuwunel/Synapse-compatible admin endpoint. Callers must already have
// verified the actor's authority for the operation; this only supplies the
// homeserver-level capability needed to perform it.
func (s *Service) MakeRoomAdmin(ctx context.Context, roomID id.RoomID, userID id.UserID) error {
	if roomID == "" || userID == "" {
		return errors.New("room and user are required")
	}
	cli := s.bot.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	endpoint := s.adminURL("/_synapse/admin/v1/rooms/"+url.PathEscape(string(roomID))+"/make_room_admin", "")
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
	return s.classifyRoomAdminError(ctx, err)
}

func (s *Service) classifyRoomAdminError(ctx context.Context, err error) error {
	status := httpStatus(err)
	code := httpErrorCode(err)
	switch {
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: %v", ErrNotServerAdmin, err)
	case status == http.StatusForbidden:
		ok, probeErr := s.probe(ctx)
		if !ok && IsCapabilityError(probeErr) {
			s.storeProbe(false, probeErr)
			return probeErr
		}
		if ok {
			s.storeProbe(true, nil)
		}
		return err
	case status == http.StatusMethodNotAllowed, code == mautrix.MUnrecognized.ErrCode:
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	case status == http.StatusNotFound && code == mautrix.MNotFound.ErrCode:
		// The admin endpoint exists but cannot resolve the room.
		return err
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	default:
		return err
	}
}

// JoinLocalUser asks a Tuwunel homeserver to add a local user to a room.
// Optional via servers are forwarded as Tuwunel's server_name candidates so
// the homeserver can resolve an otherwise unknown remote room.
func (s *Service) JoinLocalUser(ctx context.Context, roomID id.RoomID, userID id.UserID, via ...string) error {
	cli := s.bot.Client()
	if cli == nil {
		return errors.New("matrix client is not connected")
	}
	endpoint := s.adminURL("/_synapse/admin/v1/join/"+url.PathEscape(string(roomID)), "")
	body := struct {
		UserID     string   `json:"user_id"`
		ServerName []string `json:"server_name,omitempty"`
	}{UserID: string(userID), ServerName: matrixid.UniqueServerNames(via)}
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
	return s.classifyJoinError(ctx, err)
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
