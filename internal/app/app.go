// SPDX-License-Identifier: GPL-3.0-or-later

// Package app wires PocketBase, the Matrix bot, permissions, tools and jobs
// into one process and owns the lifecycle hooks.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/httpapi"
	"github.com/plauderparty/butler/internal/jobs"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/pbutil"
	"github.com/plauderparty/butler/internal/perms"
	"github.com/plauderparty/butler/internal/plugin"
	"github.com/plauderparty/butler/internal/plugins"
	"github.com/plauderparty/butler/internal/tools"
	"github.com/plauderparty/butler/internal/ui"
)

// App is the assembled application.
type App struct {
	PB      *pocketbase.PocketBase
	cfg     *config.Config
	log     zerolog.Logger
	version string

	mdb       *pbutil.DB
	bot       *matrix.Bot
	bus       *events.Bus
	resolver  *perms.Resolver
	registry  *tools.Registry
	jobs      *jobs.Runner
	directory *directory.Service
	pages     *ui.Registry
	plugins   *plugin.Registry
	web       *ui.Server

	ctx     context.Context
	cancel  context.CancelFunc
	started bool
}

// New assembles the app without connecting to Matrix.
func New(cfg *config.Config, log zerolog.Logger, version string) *App {
	pbApp := pocketbase.NewWithConfig(pocketbase.Config{
		DefaultDataDir:       cfg.Runtime.DataDir,
		DefaultEncryptionEnv: cfg.Runtime.SettingsKey,
		HideStartBanner:      true,
	})
	a := &App{
		PB:      pbApp,
		cfg:     cfg,
		log:     log.With().Str("component", "app").Logger(),
		version: version,
	}
	a.bindHooks()
	return a
}

func (a *App) bindHooks() {
	a.PB.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			if err := a.start(e.App); err != nil {
				return err
			}
			httpapi.Register(e, httpapi.Deps{
				Bot:       a.bot,
				Registry:  a.registry,
				Resolver:  a.resolver,
				Directory: a.directory,
				Plugins:   a.plugins,
				Version:   a.version,
			})
			if a.web != nil {
				a.web.Register(e)
			}
			return e.Next()
		},
	})

	a.PB.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{
		Func: func(e *core.TerminateEvent) error {
			a.shutdown()
			return e.Next()
		},
	})

	// A PocketBase backup uses VACUUM INTO and a restore replaces the data
	// directory. Release the extra connection so no file handle survives the
	// swap; the process restarts after a restore.
	a.PB.OnBackupRestore().Bind(&hook.Handler[*core.BackupEvent]{
		Func: func(e *core.BackupEvent) error {
			if a.cancel != nil {
				a.cancel()
			}
			if a.plugins != nil {
				a.plugins.StopAll(context.Background())
			}
			if a.bot != nil {
				a.bot.Stop()
			}
			if a.bus != nil {
				a.bus.Stop()
			}
			if a.mdb != nil {
				if err := a.mdb.Close(); err != nil {
					a.log.Warn().Err(err).Msg("closing mautrix database before restore")
				}
			}
			if err := e.Next(); err != nil {
				// PocketBase reverts a failed restore but only restarts on
				// success, which would leave a stopped bot behind. Restart the
				// process so it reconnects with the unchanged data.
				a.log.Error().Err(err).Msg("restore failed; restarting to recover")
				if rerr := e.App.Restart(); rerr != nil {
					a.log.Error().Err(rerr).Msg("restart after failed restore also failed")
				}
				return err
			}
			return nil
		},
	})

	newRecordHook := func(reloadSettings bool) *hook.Handler[*core.RecordEvent] {
		return &hook.Handler[*core.RecordEvent]{
			Func: func(e *core.RecordEvent) error {
				a.onRecordChange(e, reloadSettings)
				return e.Next()
			},
		}
	}
	a.PB.OnRecordAfterCreateSuccess().Bind(newRecordHook(true))
	a.PB.OnRecordAfterUpdateSuccess().Bind(newRecordHook(true))
	// A delete must not call ReloadSettings: EnsureSettings would recreate the
	// singleton and silently undo the deletion.
	a.PB.OnRecordAfterDeleteSuccess().Bind(newRecordHook(false))
}

func (a *App) start(pbApp core.App) error {
	if a.started {
		return nil
	}

	mdb, err := pbutil.Open(pbApp.DataDir())
	if err != nil {
		return fmt.Errorf("open butler database: %w", err)
	}
	a.mdb = mdb

	bot, err := matrix.New(a.cfg, pbApp, mdb, a.log)
	if err != nil {
		_ = mdb.Close()
		return fmt.Errorf("create matrix bot: %w", err)
	}
	a.bot = bot
	bot.SetVersion(a.version)

	a.resolver = perms.New(pbApp, a.cfg, a.log)
	a.registry = tools.NewRegistry(bot, a.resolver, a.log)
	for _, tool := range tools.Builtins() {
		a.registry.Register(tool)
	}
	bot.SetRoomUpgradeHook(a.resolver.Invalidate)

	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.bus = events.New(a.log, 512)
	a.bus.Start(a.ctx, 4)
	bot.SetEventBus(a.bus)

	a.directory = directory.New(bot, pbApp, a.log)
	a.directory.Subscribe(a.bus)
	a.registry.SetDirectory(a.directory)

	a.pages = ui.NewRegistry()
	a.plugins = plugin.New(bot, pbApp, a.cfg, a.resolver, a.registry, a.bus, a.directory, a.pages, a.log)
	for _, p := range plugins.All() {
		a.plugins.Add(p)
	}
	if err := a.plugins.Sync(); err != nil {
		a.shutdown()
		return fmt.Errorf("sync plugins: %w", err)
	}
	if err := a.plugins.RegisterAll(a.ctx); err != nil {
		a.shutdown()
		return fmt.Errorf("register plugins: %w", err)
	}
	if err := a.registry.SyncBuiltins(); err != nil {
		a.shutdown()
		return fmt.Errorf("register tools: %w", err)
	}
	a.plugins.InstallGates()
	bot.SetInviteClaimer(a.plugins.ClaimInvite)
	web, err := ui.NewServer(bot, a.directory, a.pages, a.version, a.log)
	if err != nil {
		a.shutdown()
		return fmt.Errorf("create public website: %w", err)
	}
	a.web = web
	a.directory.SetOnChange(web.Invalidate)
	bot.SetSink(a.registry)

	a.jobs = jobs.New(bot, a.resolver, a.registry, a.log)

	if err := bot.Start(a.ctx); err != nil {
		a.shutdown()
		return fmt.Errorf("start matrix client: %w", err)
	}
	if err := a.plugins.StartAll(a.ctx); err != nil {
		a.shutdown()
		return fmt.Errorf("start plugins: %w", err)
	}
	a.directory.Start(a.ctx)
	// Register cron handlers only after the client is ready, so a tick can
	// never observe a half-initialised bot.
	if err := pbApp.Cron().Add("butler_jobs", "* * * * *", func() {
		a.jobs.Tick(a.ctx)
	}); err != nil {
		a.shutdown()
		return fmt.Errorf("register job cron: %w", err)
	}
	if err := pbApp.Cron().Add("butler_cleanup", "17 3 * * *", func() {
		a.cleanup(pbApp)
	}); err != nil {
		a.shutdown()
		return fmt.Errorf("register cleanup cron: %w", err)
	}

	go a.inviteLoop(a.ctx)

	a.started = true
	a.log.Info().Str("version", a.version).Msg("butler started")
	return nil
}

func (a *App) shutdown() {
	if a.cancel != nil {
		a.cancel()
	}
	if a.plugins != nil {
		a.plugins.StopAll(context.Background())
	}
	if a.bot != nil {
		a.bot.Stop()
	}
	if a.bus != nil {
		a.bus.Stop()
	}
	if a.mdb != nil {
		if err := a.mdb.Close(); err != nil {
			a.log.Warn().Err(err).Msg("closing database")
		}
	}
}

// onRecordChange keeps in-memory state in sync with admin UI edits.
func (a *App) onRecordChange(e *core.RecordEvent, reloadSettings bool) {
	if e.Record == nil {
		return
	}
	collection := e.Record.Collection().Name
	switch collection {
	case pb.CollectionSettings:
		if reloadSettings && a.bot != nil {
			_ = a.bot.ReloadSettings()
		}
		if a.directory != nil {
			a.directory.Trigger()
		}
		if a.web != nil {
			a.web.Invalidate()
		}
	case pb.CollectionGroups, pb.CollectionGroupMembers, pb.CollectionGrants:
		if a.resolver != nil {
			a.resolver.Invalidate()
		}
	case pb.CollectionToolScopes:
		if a.resolver != nil {
			a.resolver.Invalidate()
		}
		if a.registry != nil {
			a.registry.InvalidateScopes()
		}
	case pb.CollectionTools:
		if a.resolver != nil {
			a.resolver.Invalidate()
		}
	case pb.CollectionPlugins, pb.CollectionPluginScopes:
		if a.plugins != nil {
			a.plugins.Invalidate()
		}
		if a.bus != nil {
			a.bus.Publish(context.Background(), events.Event{
				Kind:    events.KindPluginConfig,
				Command: e.Record.GetString(pb.FieldPluginKey),
			})
		}
		if a.web != nil {
			a.web.Invalidate()
		}
	case pb.CollectionDirectoryOverrides:
		if a.directory != nil {
			a.directory.Trigger()
		}
		if a.web != nil {
			a.web.Invalidate()
		}
	}
}

// inviteLoop applies dashboard invite decisions within a few seconds.
func (a *App) inviteLoop(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	a.bot.ProcessInviteDecisions(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.bot.ProcessInviteDecisions(ctx)
		}
	}
}

func (a *App) cleanup(pbApp core.App) {
	settings, err := pb.LoadSettings(pbApp, a.cfg)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	deleteOlder := func(table string, days int) {
		if days <= 0 {
			return
		}
		cutoff := now.AddDate(0, 0, -days)
		if _, err := pbApp.DB().NewQuery("DELETE FROM " + table + " WHERE created < {:cutoff}").
			Bind(dbx.Params{"cutoff": pb.FilterDate(cutoff)}).Execute(); err != nil {
			a.log.Warn().Err(err).Str("table", table).Msg("retention cleanup failed")
		}
	}
	deleteOlder(pb.CollectionInbox, settings.RetentionInboxDays)
	deleteOlder(pb.CollectionAudit, settings.RetentionAuditDays)

	if _, err := pbApp.DB().NewQuery(
		"DELETE FROM bot_outbox WHERE status IN ({:sent}, {:dead}) AND created < {:cutoff}").
		Bind(dbx.Params{"sent": pb.OutboxSent, "dead": pb.OutboxDead, "cutoff": pb.FilterDate(now.AddDate(0, 0, -14))}).
		Execute(); err != nil {
		a.log.Warn().Err(err).Msg("outbox cleanup failed")
	}
	if _, err := pbApp.DB().NewQuery(
		"DELETE FROM bot_jobs WHERE status IN ({:done}, {:dead}) AND created < {:cutoff}").
		Bind(dbx.Params{"done": pb.JobDone, "dead": pb.JobDead, "cutoff": pb.FilterDate(now.AddDate(0, 0, -30))}).
		Execute(); err != nil {
		a.log.Warn().Err(err).Msg("job cleanup failed")
	}
}

// Run executes the PocketBase CLI (bootstrap, commands, graceful shutdown).
func (a *App) Run() error {
	if err := a.PB.Execute(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
