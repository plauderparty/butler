// SPDX-License-Identifier: GPL-3.0-or-later

// Package app is the composition root. It wires the Matrix core, framework
// services and compiled-in features without putting product policy into the
// Matrix transport layer.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/rs/zerolog"

	"github.com/plauderparty/butler/internal/assistant"
	avatarreconciler "github.com/plauderparty/butler/internal/avatar"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/features/automod"
	"github.com/plauderparty/butler/internal/features/autovoice"
	"github.com/plauderparty/butler/internal/features/botfollow"
	"github.com/plauderparty/butler/internal/features/channelpolicy"
	"github.com/plauderparty/butler/internal/features/engagement"
	"github.com/plauderparty/butler/internal/features/memberfollow"
	"github.com/plauderparty/butler/internal/features/moderation"
	"github.com/plauderparty/butler/internal/features/publicdirectory"
	"github.com/plauderparty/butler/internal/features/reminder"
	"github.com/plauderparty/butler/internal/features/spacecleanup"
	"github.com/plauderparty/butler/internal/features/spacelinks"
	"github.com/plauderparty/butler/internal/features/voicerooms"
	"github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/framework/command"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/guard"
	"github.com/plauderparty/butler/internal/httpapi"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/pbutil"
	"github.com/plauderparty/butler/internal/publicsite"
	avatarservice "github.com/plauderparty/butler/internal/services/avatar"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/services/profile"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/ui"
)

type App struct {
	PB      *pocketbase.PocketBase
	cfg     *config.Config
	log     zerolog.Logger
	version string
	logoSrc avatarreconciler.Source

	mdb        *pbutil.DB
	bot        *matrix.Bot
	bus        *events.Bus
	spaces     *spaces.Service
	forcedJoin *forcedjoin.Service
	store      *store.Store
	registry   *framework.Registry
	site       *publicsite.Service
	guard      *guard.Service
	commands   *command.Router
	chat       *assistant.Service
	web        *ui.Server

	ctx          context.Context
	cancel       context.CancelFunc
	serviceWG    sync.WaitGroup
	started      bool
	shutdownOnce sync.Once
}

func New(cfg *config.Config, log zerolog.Logger, version string, logoSource avatarreconciler.Source) *App {
	pbApp := pocketbase.NewWithConfig(pocketbase.Config{
		DefaultDataDir:       cfg.Runtime.DataDir,
		DefaultEncryptionEnv: cfg.Runtime.SettingsKey,
		HideStartBanner:      true,
	})
	a := &App{PB: pbApp, cfg: cfg, log: log.With().Str("component", "app").Logger(), version: version, logoSrc: logoSource}
	a.bindHooks()
	return a
}

func (a *App) bindHooks() {
	a.PB.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Func: func(e *core.ServeEvent) error {
			if err := a.start(e.App); err != nil {
				return err
			}
			health := httpapi.Register(httpapi.Deps{Bot: a.bot, Site: a.site, Version: a.version})
			e.Router.GET("/healthz", func(re *core.RequestEvent) error {
				health(re.Response, re.Request)
				return nil
			})
			if a.web != nil {
				a.web.Register(e)
			}
			return e.Next()
		},
	})
	a.PB.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{
		Func: func(e *core.TerminateEvent) error { a.shutdown(); return e.Next() },
	})
	a.PB.OnBackupRestore().Bind(&hook.Handler[*core.BackupEvent]{
		Func: func(e *core.BackupEvent) error {
			a.shutdown()
			if err := e.Next(); err != nil {
				if rerr := e.App.Restart(); rerr != nil {
					a.log.Error().Err(rerr).Msg("restart after failed restore also failed")
				}
				return err
			}
			return nil
		},
	})
	bindAfter := func(collection string, fn func(*core.RecordEvent)) {
		h := func(e *core.RecordEvent) error {
			fn(e)
			return e.Next()
		}
		a.PB.OnRecordAfterCreateSuccess(collection).BindFunc(h)
		a.PB.OnRecordAfterUpdateSuccess(collection).BindFunc(h)
		a.PB.OnRecordAfterDeleteSuccess(collection).BindFunc(h)
	}
	bindAfter(pb.CollectionSettings, a.onSettingsChange)
	bindAfter(pb.CollectionFeatureSettings, a.onFeaturePolicyChange)
	bindAfter(pb.CollectionFeaturePolicies, a.onFeaturePolicyChange)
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
	if _, err := pb.EnsureSettings(pbApp, a.cfg); err != nil {
		_ = mdb.Close()
		return fmt.Errorf("initialize settings: %w", err)
	}
	bot, err := matrix.New(a.cfg, pbApp, mdb, a.log)
	if err != nil {
		_ = mdb.Close()
		return fmt.Errorf("create matrix bot: %w", err)
	}
	a.bot = bot
	profileSvc := profile.New(bot)
	avatarSvc := avatarservice.New(bot, a.log, a.logoSrc)
	bot.OnConnected(profileSvc.Apply)
	bot.OnConnected(func(ctx context.Context) error { avatarSvc.Connected(ctx); return nil })
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.serviceWG.Add(1)
	go func() {
		defer a.serviceWG.Done()
		avatarSvc.Run(a.ctx)
	}()

	a.spaces = spaces.New(bot, a.log)
	a.forcedJoin = forcedjoin.New(bot)
	a.store = store.New(pbApp)
	a.bus = events.New(a.log, 512)
	a.bus.Start(a.ctx, 4)
	bot.SetEventBus(a.bus)

	a.site = publicsite.New(bot, a.cfg.Runtime.DataDir, a.log)
	a.registry = framework.NewRegistry()
	pd := publicdirectory.New(a.site)
	for _, f := range []framework.Feature{automod.New(), autovoice.New(), botfollow.New(), engagement.New(), memberfollow.New(), moderation.New(), spacecleanup.New(), spacelinks.New(), channelpolicy.New(), voicerooms.New(a.cfg.VoiceRooms.MaxInvites), reminder.New(), pd} {
		if err := a.registry.Add(f); err != nil {
			a.shutdown()
			return err
		}
	}
	if err := a.registry.RegisterAll(bot, a.spaces, a.forcedJoin, a.bus, a.store); err != nil {
		a.shutdown()
		return err
	}
	a.site.SetProvider(pd)
	a.site.Subscribe(a.bus)

	a.commands = command.New(bot, a.spaces, a.registry, a.log)
	if a.cfg.Assistant.Enabled {
		a.chat = assistant.New(a.cfg.Assistant, a.commands, a.log)
		a.commands.SetChat(a.chat)
	}
	bot.SetSink(a.commands)
	bot.SetMessageObserver(a.registry.ObserveMessage)
	a.guard = guard.New(bot, a.spaces, a.bus, a.log)

	web, err := ui.NewServer(bot, a.site, a.version, a.log)
	if err != nil {
		a.shutdown()
		return fmt.Errorf("create public website: %w", err)
	}
	a.web = web
	a.site.SetOnChange(web.Invalidate)

	if err := bot.Start(a.ctx); err != nil {
		a.shutdown()
		return fmt.Errorf("start matrix client: %w", err)
	}
	a.guard.Start(a.ctx)
	if a.chat != nil {
		a.chat.Start(a.ctx)
	}
	a.registry.StartAll(a.ctx)
	a.site.Start(a.ctx)

	if err := pbApp.Cron().Add("butler_cleanup", "17 3 * * *", func() { a.cleanup(pbApp) }); err != nil {
		a.shutdown()
		return err
	}
	if err := pbApp.Cron().Add("butler_scheduled", "* * * * *", func() {
		ctx, cancel := context.WithTimeout(a.ctx, 55*time.Second)
		defer cancel()
		if err := a.registry.RunScheduled(ctx, time.Now().UTC()); err != nil {
			a.log.Warn().Err(err).Msg("scheduled notification dispatch failed")
		}
	}); err != nil {
		a.shutdown()
		return err
	}
	a.started = true
	a.log.Info().Str("version", a.version).Msg("butler started")
	return nil
}

func (a *App) shutdown() {
	a.shutdownOnce.Do(func() {
		if a.cancel != nil {
			a.cancel()
		}
		if a.bus != nil {
			a.bus.Stop()
		}
		if a.bot != nil {
			a.bot.Stop()
		}
		if a.guard != nil {
			a.guard.Wait()
		}
		if a.chat != nil {
			a.chat.Wait()
		}
		if a.registry != nil {
			a.registry.Wait()
		}
		if a.site != nil {
			a.site.Wait()
		}
		a.serviceWG.Wait()
		if a.mdb != nil {
			if err := a.mdb.Close(); err != nil {
				a.log.Warn().Err(err).Msg("closing database")
			}
		}
	})
}

func (a *App) onSettingsChange(_ *core.RecordEvent) {
	if a.bot != nil {
		if err := a.bot.ReloadSettings(); err != nil {
			a.log.Warn().Err(err).Msg("failed to reload settings")
		}
	}
	if a.site != nil {
		a.site.Trigger()
	}
}

func (a *App) onFeaturePolicyChange(_ *core.RecordEvent) {
	if a.site != nil {
		a.site.Trigger()
	}
}

func (a *App) cleanup(pbApp core.App) {
	settings, err := pb.LoadSettings(pbApp, a.cfg)
	if err != nil {
		return
	}
	if settings.RetentionInboxDays <= 0 {
		return
	}
	cutoff := pb.FilterDate(time.Now().UTC().AddDate(0, 0, -settings.RetentionInboxDays))
	inboxQuery := "DELETE FROM " + pb.CollectionInbox + " WHERE " + pb.FieldCreated + " < {:cutoff}"
	if _, err := pbApp.DB().NewQuery(inboxQuery).
		Bind(dbx.Params{"cutoff": cutoff}).Execute(); err != nil {
		a.log.Warn().Err(err).Msg("inbox retention cleanup failed")
	}
	outboxQuery := "DELETE FROM " + pb.CollectionOutbox +
		" WHERE " + pb.FieldStatus + " IN ({:sent}, {:dead}) AND " + pb.FieldCreated + " < {:cutoff}" +
		" AND (COALESCE(" + pb.FieldMessageState + ", '') = '' OR " +
		pb.FieldMessageState + " = {:settled})"
	if _, err := pbApp.DB().NewQuery(outboxQuery).
		Bind(dbx.Params{
			"sent": pb.OutboxSent, "dead": pb.OutboxDead, "cutoff": cutoff,
			"settled": pb.MessageSettled,
		}).Execute(); err != nil {
		a.log.Warn().Err(err).Msg("outbox retention cleanup failed")
	}
	jobsQuery := "DELETE FROM " + pb.CollectionFrameworkJobs +
		" WHERE " + pb.FieldStatus + " IN ({:done}, {:skipped}) AND " + pb.FieldUpdated + " < {:cutoff}"
	if _, err := pbApp.DB().NewQuery(jobsQuery).
		Bind(dbx.Params{"done": pb.JobDone, "skipped": pb.JobSkipped, "cutoff": cutoff}).Execute(); err != nil {
		a.log.Warn().Err(err).Msg("framework job retention cleanup failed")
	}
}

func (a *App) Run() error {
	if err := a.PB.Execute(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
