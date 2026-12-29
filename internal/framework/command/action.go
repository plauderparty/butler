// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"

	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/spaces"
)

// commandContext builds the trusted feature context for one resolved target.
// Target nodes are expanded here so feature preflights and handlers see the
// same server-owned tree snapshot.
func (r *Router) commandContext(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, role framework.Role) *framework.CommandContext {
	target = r.expand(ctx, spaces.Target{Kind: target.Kind, ID: target.ID})
	return &framework.CommandContext{
		Feature: manifest.Key, Actor: o.Actor, Role: role,
		SourceRoom: o.RoomID, InDM: o.IsDM, Target: target, Arguments: args,
	}
}

// runPreflight performs the read-only checks that must pass before a
// confirmation is shown. Execution repeats them before the handler runs.
func (r *Router) runPreflight(ctx context.Context, o origin, manifest framework.Manifest, spec framework.CommandSpec, target framework.Target, args framework.Arguments, role framework.Role) error {
	if spec.Preflight == nil {
		return nil
	}
	cctx := r.commandContext(ctx, o, manifest, spec, target, args, role)
	runCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return invokePreflight(runCtx, spec, cctx)
}

func invokePreflight(ctx context.Context, spec framework.CommandSpec, cctx *framework.CommandContext) error {
	if spec.Preflight == nil {
		return nil
	}
	return spec.Preflight(ctx, cctx)
}
