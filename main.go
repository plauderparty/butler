// SPDX-License-Identifier: GPL-3.0-or-later

// Command butler is a Matrix butler bot with a PocketBase backend.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	_ "time/tzdata"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/cmd"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/app"
	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/config"
	"github.com/plauderparty/butler/internal/healthcheck"

	_ "github.com/plauderparty/butler/migrations"
)

// Build metadata, injected with -ldflags at build time.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// The container probe must work without loading application configuration
	// or opening the database. Keep it ahead of config.Load().
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := healthcheck.Run(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck:", err)
			os.Exit(1)
		}
		return
	}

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
	a.PB.RootCmd.AddCommand(newHealthcheckCommand())
	a.PB.RootCmd.AddCommand(newAppserviceCommand(cfg))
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

func newHealthcheckCommand() *cobra.Command {
	return &cobra.Command{
		Use:          "healthcheck",
		Short:        "Probe the local /healthz endpoint",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			return healthcheck.Run(command.Context())
		},
	}
}

func newAppserviceCommand(cfg *config.Config) *cobra.Command {
	command := &cobra.Command{
		Use:   "appservice",
		Short: "Manage the Matrix appservice registration",
	}
	var output string
	registration := &cobra.Command{
		Use:          "registration",
		Short:        "Generate or update the appservice registration YAML",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			m := cfg.Matrix
			if output != "" {
				m.AppserviceRegistration = output
			}
			if err := m.ValidateForRegistration(); err != nil {
				return fmt.Errorf("invalid appservice configuration: %w", err)
			}
			botUserID := id.NewUserID(m.BotLocalpart, m.ServerName)
			reg, err := appservice.WriteRegistration(appservice.GenerateOptions{
				Path:         m.AppserviceRegistration,
				ID:           m.AppserviceID,
				BotUserID:    botUserID,
				URL:          m.AppserviceURL,
				Transactions: m.UsesTransactions(),
				Mode:         m.AppserviceRegistrationMode,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Wrote appservice registration %s for %s (url %s).\n", m.AppserviceRegistration, botUserID, reg.URL)
			fmt.Println("Make the same file available to your homeserver and have it load the registration before restarting Butler.")
			return nil
		},
	}
	registration.Flags().StringVarP(&output, "output", "o", "", "registration file path (defaults to MATRIX_APPSERVICE_REGISTRATION)")
	command.AddCommand(registration)
	return command
}
