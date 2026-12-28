// SPDX-License-Identifier: GPL-3.0-or-later

// Package avatar is the modular managed-avatar service. The reconciler core
// lives in internal/avatar; this service adapts it to the Matrix client and
// bot_state without exposing profile internals to the Matrix transport.
package avatar

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"

	avatarreconciler "github.com/plauderparty/butler/internal/avatar"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
)

const stateAvatarManaged = "matrix.avatar.managed"

type Service struct {
	bot    *matrix.Bot
	log    zerolog.Logger
	mode   string
	rec    *avatarreconciler.Reconciler
	wake   chan struct{}
	notice *notifier
}

func New(bot *matrix.Bot, log zerolog.Logger) *Service {
	log = log.With().Str("component", "avatar").Logger()
	interval := bot.Config().Matrix.AvatarSyncInterval
	s := &Service{
		bot: bot, log: log, mode: bot.Config().Matrix.ProfileSyncMode, wake: make(chan struct{}, 1),
		notice: &notifier{log: log},
	}
	s.rec = avatarreconciler.NewReconciler(
		avatarreconciler.NewDirectorySource(bot.Config().Matrix.AvatarDir),
		remote{bot: bot},
		pbStore{app: bot.App()},
		avatarreconciler.WithRemovalGrace(avatarreconciler.RemovalGrace(interval)),
	)
	return s
}

// Connected wakes the avatar worker after a Matrix connection is established.
func (s *Service) Connected(context.Context) {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run performs the periodic or one-shot synchronization until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	if s.mode == config.ProfileSyncOff {
		<-ctx.Done()
		return
	}
	var ticks <-chan time.Time
	if s.mode == config.ProfileSyncEnv {
		ticker := time.NewTicker(s.bot.Config().Matrix.AvatarSyncInterval)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticks:
		}
		var (
			result avatarreconciler.Result
			err    error
		)
		if s.mode == config.ProfileSyncOnce {
			result, err = s.rec.SyncSnapshot(ctx)
		} else {
			result, err = s.rec.Sync(ctx)
		}
		s.notice.report(result, err)
	}
}

type remote struct{ bot *matrix.Bot }

func (r remote) client() (*mautrix.Client, error) {
	cli := r.bot.Client()
	if cli == nil {
		return nil, avatarreconciler.ErrUnavailable
	}
	return cli, nil
}

func (r remote) Current(ctx context.Context) (string, error) {
	cli, err := r.client()
	if err != nil {
		return "", err
	}
	uri, err := cli.GetOwnAvatarURL(ctx)
	if err != nil {
		return "", err
	}
	return uri.String(), nil
}

func (r remote) Upload(ctx context.Context, img avatarreconciler.Image) (string, error) {
	cli, err := r.client()
	if err != nil {
		return "", err
	}
	resp, err := cli.UploadBytesWithName(ctx, img.Data, img.ContentType, img.Name)
	if err != nil {
		return "", err
	}
	return resp.ContentURI.String(), nil
}

func (r remote) Set(ctx context.Context, mxc string) error {
	cli, err := r.client()
	if err != nil {
		return err
	}
	var uri id.ContentURI
	if mxc != "" {
		parsed, err := id.ContentURIString(mxc).Parse()
		if err != nil {
			return fmt.Errorf("parse avatar media URI %q: %w", mxc, err)
		}
		uri = parsed
	}
	return cli.SetAvatarURL(ctx, uri)
}

type pbStore struct{ app core.App }

func (s pbStore) Load(_ context.Context) (avatarreconciler.Record, bool, error) {
	var record avatarreconciler.Record
	ok, err := pb.GetState(s.app, stateAvatarManaged, &record)
	if err != nil || !ok {
		return avatarreconciler.Record{}, ok, err
	}
	if record.Digest == "" || !strings.HasPrefix(record.MXC, "mxc://") {
		return avatarreconciler.Record{}, false, fmt.Errorf("state %q is incomplete", stateAvatarManaged)
	}
	return record, true, nil
}

func (s pbStore) Save(_ context.Context, record avatarreconciler.Record) error {
	return pb.SetState(s.app, stateAvatarManaged, record)
}

func (s pbStore) Clear(_ context.Context) error {
	return pb.DeleteState(s.app, stateAvatarManaged)
}

type notifier struct {
	log    zerolog.Logger
	mu     sync.Mutex
	last   string
	lastAt time.Time
}

func (n *notifier) report(result avatarreconciler.Result, err error) {
	var notice string
	switch {
	case err != nil:
		if errors.Is(err, avatarreconciler.ErrUnavailable) {
			return
		}
		notice = "error: " + err.Error()
	case result.Warning != "":
		notice = "warning: " + result.Warning
	case result.Action != avatarreconciler.ActionNone:
		n.log.Info().Str("action", string(result.Action)).Msg("avatar synchronized")
		n.reset()
		return
	default:
		n.reset()
		return
	}
	n.mu.Lock()
	if notice == n.last && time.Since(n.lastAt) < time.Minute {
		n.mu.Unlock()
		return
	}
	n.last, n.lastAt = notice, time.Now()
	n.mu.Unlock()
	n.log.Warn().Str("notice", notice).Msg("avatar synchronization issue")
}

func (n *notifier) reset() {
	n.mu.Lock()
	n.last = ""
	n.mu.Unlock()
}
