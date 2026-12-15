// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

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

	"github.com/plauderparty/butler/internal/avatar"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/pb"
)

const stateAvatarManaged = "matrix.avatar.managed"

// matrixAvatarRemote is the homeserver side of avatar synchronization. The
// client is looked up per call because the bot can start before sign-in and
// can replace its client when a session is adopted.
type matrixAvatarRemote struct {
	bot *Bot
}

func (r matrixAvatarRemote) client() (*mautrix.Client, error) {
	cli := r.bot.Client()
	if cli == nil {
		return nil, avatar.ErrUnavailable
	}
	return cli, nil
}

func (r matrixAvatarRemote) Current(ctx context.Context) (string, error) {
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

func (r matrixAvatarRemote) Upload(ctx context.Context, img avatar.Image) (string, error) {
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

func (r matrixAvatarRemote) Set(ctx context.Context, mxc string) error {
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

// pbAvatarStore stores the ownership record in bot_state. It is written only
// after the homeserver accepts the avatar, so a database failure can cause a
// repeated upload but never an unintended removal.
type pbAvatarStore struct {
	app core.App
}

func (s pbAvatarStore) Load(_ context.Context) (avatar.Record, bool, error) {
	var record avatar.Record
	ok, err := pb.GetState(s.app, stateAvatarManaged, &record)
	if err != nil || !ok {
		return avatar.Record{}, ok, err
	}
	if record.Digest == "" || !strings.HasPrefix(record.MXC, "mxc://") {
		return avatar.Record{}, false, fmt.Errorf("state %q is incomplete", stateAvatarManaged)
	}
	return record, true, nil
}

func (s pbAvatarStore) Save(_ context.Context, record avatar.Record) error {
	return pb.SetState(s.app, stateAvatarManaged, record)
}

func (s pbAvatarStore) Clear(_ context.Context) error {
	return pb.DeleteState(s.app, stateAvatarManaged)
}

// syncAvatar performs one pass. One-shot profile mode has no later poll to
// confirm an absence, so it uses the snapshot variant of the reconciler.
func (b *Bot) syncAvatar(ctx context.Context) (avatar.Result, error) {
	if b.cfg.Matrix.ProfileSyncMode == config.ProfileSyncOnce {
		return b.avatar.SyncSnapshot(ctx)
	}
	return b.avatar.Sync(ctx)
}

// newAvatarReconciler constructs the synchronized avatar component.
func (b *Bot) newAvatarReconciler() *avatar.Reconciler {
	interval := b.cfg.Matrix.AvatarSyncInterval
	return avatar.NewReconciler(
		avatar.NewDirectorySource(b.cfg.Matrix.AvatarDir),
		matrixAvatarRemote{bot: b},
		pbAvatarStore{app: b.app},
		avatar.WithRemovalGrace(avatar.RemovalGrace(interval)),
	)
}

// wakeAvatar asks the sync loop to reconcile immediately. At most one wake is
// queued so repeated connection events cannot build up a backlog.
func (b *Bot) wakeAvatar() {
	select {
	case b.avatarWake <- struct{}{}:
	default:
	}
}

func (b *Bot) runAvatarSync(ctx context.Context) {
	ticker := time.NewTicker(b.cfg.Matrix.AvatarSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.avatarWake:
		case <-ticker.C:
		}
		result, err := b.avatar.Sync(ctx)
		b.avatarNotice.report(result, err)
	}
}

// avatarNotifier logs meaningful synchronization outcomes while rate-limiting
// repeated warnings and errors from the periodic retry loop.
type avatarNotifier struct {
	log zerolog.Logger

	mu     sync.Mutex
	last   string
	lastAt time.Time
}

func (n *avatarNotifier) report(result avatar.Result, err error) {
	var notice string
	switch {
	case err != nil:
		if errors.Is(err, avatar.ErrUnavailable) {
			return
		}
		notice = "error: " + err.Error()
	case result.Warning != "":
		notice = "warning: " + result.Warning
	case result.Action != avatar.ActionNone:
		n.log.Info().Str("action", string(result.Action)).Msg("avatar synchronized")
		n.reset()
		return
	default:
		n.reset()
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if notice == n.last && time.Since(n.lastAt) < 5*time.Minute {
		return
	}
	n.last = notice
	n.lastAt = time.Now()
	n.log.Warn().Str("detail", notice).Msg("avatar synchronization needs attention")
}

func (n *avatarNotifier) reset() {
	n.mu.Lock()
	n.last = ""
	n.lastAt = time.Time{}
	n.mu.Unlock()
}
