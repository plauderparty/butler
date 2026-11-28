// SPDX-License-Identifier: GPL-3.0-or-later

// Command butler is a Matrix butler bot with a PocketBase backend.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/cmd"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"

	"github.com/plauderparty/butler/internal/app"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/matrix"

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
	a.PB.RootCmd.AddCommand(newLoginCommand(cfg))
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

func newLoginCommand(cfg *config.Config) *cobra.Command {
	return &cobra.Command{
		Use:          "login",
		Short:        "Create a dedicated bot device and print its access token",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			result, err := matrix.Login(ctx, cfg)
			if err != nil {
				return err
			}
			fmt.Printf("Login successful.\n\nMATRIX_USER_ID=%s\nMATRIX_DEVICE_ID=%s\nMATRIX_ACCESS_TOKEN=%s\n",
				result.UserID, result.DeviceID, result.AccessToken)
			fmt.Println("\nStore the access token in your .env and keep it secret. The device ID must stay stable or E2EE history becomes unreadable.")
			return nil
		},
	}
}
