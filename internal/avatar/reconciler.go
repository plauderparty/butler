// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrUnavailable reports that the Matrix client is not connected yet. It is a
// normal condition during startup and never changes avatar ownership.
var ErrUnavailable = errors.New("avatar remote is unavailable")

// Record is the durable ownership record for an avatar uploaded by Butler. It
// is written only after the homeserver accepted the new avatar. Without a
// record Butler never clears an existing server avatar.
type Record struct {
	Digest string `json:"digest"`
	MXC    string `json:"mxc"`
}

// Remote is the profile and media interface required by the reconciler.
// Set("") clears the avatar.
type Remote interface {
	Current(context.Context) (string, error)
	Upload(context.Context, Image) (string, error)
	Set(context.Context, string) error
}

// Store persists the single ownership record.
type Store interface {
	Load(context.Context) (Record, bool, error)
	Save(context.Context, Record) error
	Clear(context.Context) error
}

// Action describes a change made by one reconciliation pass.
type Action string

const (
	ActionNone     Action = "none"
	ActionUploaded Action = "uploaded"
	ActionRestored Action = "restored"
	ActionCleared  Action = "cleared"
	ActionReleased Action = "released"
)

// Result is a successful reconciliation pass. Warning is set when the source
// could not be used but the current avatar was deliberately left untouched.
type Result struct {
	Action  Action
	Warning string
}

// Reconciler compares the source, homeserver profile and ownership record and
// performs the minimum required changes. Sync calls are serialized.
type Reconciler struct {
	source Source
	remote Remote
	store  Store

	removalGrace time.Duration
	now          func() time.Time

	mu           sync.Mutex
	missingSince time.Time
}

// Option configures a Reconciler.
type Option func(*Reconciler)

// WithRemovalGrace sets how long an owned avatar must remain absent before it
// is cleared. The default is one minute.
func WithRemovalGrace(d time.Duration) Option {
	return func(r *Reconciler) {
		r.removalGrace = d
	}
}

// WithClock replaces the clock used for removal grace (primarily for tests).
func WithClock(now func() time.Time) Option {
	return func(r *Reconciler) {
		r.now = now
	}
}

// NewReconciler constructs a reconciler.
func NewReconciler(source Source, remote Remote, store Store, opts ...Option) *Reconciler {
	r := &Reconciler{
		source:       source,
		remote:       remote,
		store:        store,
		removalGrace: time.Minute,
		now:          time.Now,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// RemovalGrace returns the minimum absence duration for an interval. It
// requires at least two full intervals and one minute, so a transient absence
// between two polls cannot clear an avatar.
func RemovalGrace(interval time.Duration) time.Duration {
	return max(2*interval, time.Minute)
}

// Sync performs one reconciliation pass with removal grace. It is used by the
// continuous sync loop, where observing the same absence twice prevents a
// transient file replacement from clearing an avatar.
func (r *Reconciler) Sync(ctx context.Context) (Result, error) {
	return r.sync(ctx, true)
}

// SyncSnapshot reconciles a single observation without the removal grace. It
// is intended for one-shot profile syncs, where there is no later poll to
// confirm an absence; ownership of the server avatar is still verified before
// anything is cleared.
func (r *Reconciler) SyncSnapshot(ctx context.Context) (Result, error) {
	return r.sync(ctx, false)
}

func (r *Reconciler) sync(ctx context.Context, waitForRemoval bool) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	scan, err := r.source.Scan(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("scan avatar source: %w", err)
	}
	record, hasRecord, err := r.store.Load(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("load avatar ownership: %w", err)
	}

	switch scan.State {
	case ScanUnusable:
		// A file exists but is not usable now. This is neither presence nor a
		// removal, and the current avatar must remain unchanged.
		r.missingSince = time.Time{}
		return Result{Action: ActionNone, Warning: scan.Warning}, nil
	case ScanEmpty:
		if !hasRecord {
			r.missingSince = time.Time{}
			return Result{Action: ActionNone}, nil
		}
		return r.handleRemoval(ctx, record, waitForRemoval)
	case ScanImage:
		r.missingSince = time.Time{}
		return r.applyImage(ctx, scan.Image, record, hasRecord)
	default:
		return Result{}, fmt.Errorf("unknown avatar scan state %d", scan.State)
	}
}

func (r *Reconciler) applyImage(ctx context.Context, img Image, record Record, hasRecord bool) (Result, error) {
	current, err := r.remote.Current(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("read Matrix avatar: %w", err)
	}

	if hasRecord && record.Digest == img.Digest {
		if current == record.MXC {
			return Result{Action: ActionNone}, nil
		}
		if err := r.remote.Set(ctx, record.MXC); err != nil {
			return Result{}, fmt.Errorf("restore Matrix avatar: %w", err)
		}
		return Result{Action: ActionRestored}, nil
	}

	mxc, err := r.remote.Upload(ctx, img)
	if err != nil {
		return Result{}, fmt.Errorf("upload Matrix avatar: %w", err)
	}
	if mxc == "" {
		return Result{}, errors.New("upload Matrix avatar: empty media URI")
	}
	if err := r.remote.Set(ctx, mxc); err != nil {
		return Result{}, fmt.Errorf("set Matrix avatar: %w", err)
	}
	if err := r.store.Save(ctx, Record{Digest: img.Digest, MXC: mxc}); err != nil {
		return Result{}, fmt.Errorf("save avatar ownership: %w", err)
	}
	return Result{Action: ActionUploaded}, nil
}

func (r *Reconciler) handleRemoval(ctx context.Context, record Record, waitForRemoval bool) (Result, error) {
	if waitForRemoval {
		now := r.now()
		if r.missingSince.IsZero() {
			r.missingSince = now
			return Result{Action: ActionNone}, nil
		}
		if now.Sub(r.missingSince) < r.removalGrace {
			return Result{Action: ActionNone}, nil
		}
	}

	current, err := r.remote.Current(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("read Matrix avatar before removal: %w", err)
	}
	if current != record.MXC {
		// Another client replaced or already removed the avatar. Forget our
		// ownership without touching the server's current profile.
		if err := r.store.Clear(ctx); err != nil {
			return Result{}, fmt.Errorf("clear avatar ownership: %w", err)
		}
		return Result{Action: ActionReleased}, nil
	}
	if err := r.remote.Set(ctx, ""); err != nil {
		return Result{}, fmt.Errorf("clear Matrix avatar: %w", err)
	}
	if err := r.store.Clear(ctx); err != nil {
		return Result{}, fmt.Errorf("clear avatar ownership: %w", err)
	}
	return Result{Action: ActionCleared}, nil
}
