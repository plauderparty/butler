// SPDX-License-Identifier: GPL-3.0-or-later

// Command butler is a Matrix butler bot with a PocketBase backend.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/cmd"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"

	"github.com/plauderparty/butler/internal/app"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrixauth"

	_ "github.com/plauderparty/butler/migrations"
)

// Build metadata, injected with -ldflags at build time.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		os.Exit(2)
	}
	log := newLogger(cfg)

	a := app.New(cfg, log, version)

	a.PB.RootCmd.AddCommand(cmd.NewSuperuserCommand(a.PB))
	migratecmd.MustRegister(a.PB, a.PB.RootCmd, migratecmd.Config{
		TemplateLang: migratecmd.TemplateLangGo,
		Automigrate:  false,
	})
	a.PB.RootCmd.AddCommand(newVersionCommand())
	a.PB.RootCmd.AddCommand(newLoginCommand(a.PB, cfg))
	serveCmd := newServeCommand(a.PB, cfg)
	a.PB.RootCmd.AddCommand(serveCmd)
	// Running the binary without a subcommand serves, matching PocketBase.
	a.PB.RootCmd.RunE = serveCmd.RunE

	if err := a.Run(); err != nil {
		log.Error().Err(err).Msg("butler exited with an error")
		os.Exit(1)
	}
}

func newLogger(cfg *config.Config) zerolog.Logger {
	level, err := zerolog.ParseLevel(cfg.Runtime.LogLevel)
	if err != nil {
		level = zerolog.InfoLevel
	}
	return zerolog.New(os.Stderr).
		Level(level).
		With().
		Timestamp().
		Str("service", "butler").
		Logger()
}

func newServeCommand(pbApp *pocketbase.PocketBase, cfg *config.Config) *cobra.Command {
	return &cobra.Command{
		Use:          "serve",
		Short:        "Start the HTTP server, Matrix client and schedulers",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if err := cfg.Matrix.ValidateForServe(); err != nil {
				return fmt.Errorf("invalid matrix configuration: %w", err)
			}
			err := apis.Serve(pbApp, apis.ServeConfig{
				HttpAddr:        cfg.Runtime.HTTPAddr,
				ShowStartBanner: false,
			})
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		},
	}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:          "version",
		Short:        "Print the butler version",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			fmt.Printf("butler %s\ncommit: %s\nbuilt: %s\npocketbase: %s\n", version, commit, date, pocketbase.Version)
			return nil
		},
	}
}

func newLoginCommand(pbApp *pocketbase.PocketBase, cfg *config.Config) *cobra.Command {
	var listen, redirect, method string
	command := &cobra.Command{
		Use:          "login",
		Short:        "Sign in and save an automatically renewable Matrix session",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if err := cfg.Matrix.ValidateForLogin(); err != nil {
				return fmt.Errorf("invalid matrix configuration: %w", err)
			}
			if !pbApp.IsBootstrapped() {
				if err := pbApp.Bootstrap(); err != nil {
					return fmt.Errorf("open data directory: %w", err)
				}
			}
			if err := pbApp.RunAllMigrations(); err != nil {
				return fmt.Errorf("prepare database: %w", err)
			}
			store, err := matrixauth.NewPocketBaseStore(pbApp, cfg.Matrix.PickleKey)
			if err != nil {
				return err
			}
			api, err := matrixauth.NewAPI(cfg.Matrix.HomeserverURL, 0)
			if err != nil {
				return err
			}
			prompt := matrixauth.NewTerminalPrompter()
			service, err := matrixauth.NewLoginService(matrixauth.LoginConfig{
				HomeserverURL: cfg.Matrix.HomeserverURL,
				UserID:        cfg.Matrix.UserID,
				DeviceID:      cfg.Matrix.DeviceID,
				DeviceName:    cfg.Matrix.DeviceName,
				CallbackBind:  listen,
				RedirectURL:   redirect,
				Method:        method,
			}, api, store, prompt)
			if err != nil {
				return err
			}
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
			defer cancel()
			ctx, cancelTimeout := context.WithTimeout(ctx, 15*time.Minute)
			defer cancelTimeout()

			cred, err := service.Run(ctx)
			if err != nil {
				return err
			}
			prompt.Printf("\nSigned in as %s on device %s.\n", cred.UserID, cred.DeviceID)
			if cred.Refreshable() {
				prompt.Printf("The session refreshes automatically. Re-run `make login` only if the server revokes it.\n")
			} else {
				prompt.Printf("No refresh token was issued; the session cannot renew itself.\n")
			}
			return nil
		},
	}
	command.Flags().StringVar(&listen, "listen", matrixauth.DefaultLoginCallbackBind, "loopback callback listen address")
	command.Flags().StringVar(&redirect, "redirect-url", "", "browser redirect URL (default derived from --listen)")
	command.Flags().StringVar(&method, "method", "auto", "login method: auto, oauth, sso or password")
	return command
}
