// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrUnavailable reports that the Matrix client is not connected yet. It is a
// normal condition during startup and never changes avatar ownership.
var ErrUnavailable = errors.New("avatar remote is unavailable")

// Record is the durable ownership record for an avatar uploaded by Butler. It
// is written only after the homeserver accepted the new avatar.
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
}

// Action describes a change made by one reconciliation pass.
type Action string

const (
	ActionNone     Action = "none"
	ActionUploaded Action = "uploaded"
	ActionRestored Action = "restored"
)

// Result is a successful reconciliation pass. Warning is set when the source
// could not be used and the current avatar was deliberately left untouched.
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

	mu sync.Mutex
}

// NewReconciler constructs a reconciler.
func NewReconciler(source Source, remote Remote, store Store) *Reconciler {
	return &Reconciler{source: source, remote: remote, store: store}
}

// Sync uploads changed logo bytes, restores an externally changed avatar, or
// leaves everything untouched. An unusable source never clears the avatar.
func (r *Reconciler) Sync(ctx context.Context) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	img, warning, err := r.source.Scan(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("scan avatar source: %w", err)
	}
	if warning != "" {
		return Result{Action: ActionNone, Warning: warning}, nil
	}
	if img.Digest == "" {
		return Result{}, errors.New("scan avatar source: no image")
	}
	record, hasRecord, err := r.store.Load(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("load avatar ownership: %w", err)
	}
	return r.applyImage(ctx, img, record, hasRecord)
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
