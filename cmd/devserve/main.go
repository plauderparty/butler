// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	cfg, err := configFromEnv(os.Args[1:])
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "devserve:", err)
		os.Exit(2)
	}
	supervisor, err := NewSupervisor(cfg, nil)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "devserve:", err)
		os.Exit(2)
	}

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := supervisor.Run(signals); err != nil {
		supervisor.log.Printf("%v", err)
		os.Exit(1)
	}
}

func configFromEnv(appArgs []string) (Config, error) {
	cfg := Config{
		SourceDir: envOr("DEV_SOURCE_DIR", "/src"),
		BuildDir:  envOr("DEV_BUILD_DIR", "/devbuild"),
		AppDir:    envOr("DEV_APP_DIR", "/app"),
		GoBinary:  envOr("DEV_GO_BINARY", "go"),
		Version:   envOr("DEV_VERSION", "dev"),
		Commit:    envOr("DEV_COMMIT", "none"),
		Date:      envOr("DEV_BUILD_DATE", "unknown"),
		AppArgs:   appArgs,
	}
	if len(cfg.AppArgs) == 0 {
		cfg.AppArgs = []string{"serve"}
	}

	var err error
	if cfg.PollInterval, err = envDuration("DEV_POLL_INTERVAL", 250*time.Millisecond); err != nil {
		return Config{}, err
	}
	if cfg.Debounce, err = envDuration("DEV_DEBOUNCE", 300*time.Millisecond); err != nil {
		return Config{}, err
	}
	if cfg.ReloadTimeout, err = envDuration("DEV_RELOAD_TIMEOUT", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout, err = envDuration("DEV_SHUTDOWN_TIMEOUT", 30*time.Second); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	if parsed <= 0 {
		return 0, fmt.Errorf("%s must be positive", name)
	}
	return parsed, nil
}
