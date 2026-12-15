// SPDX-License-Identifier: GPL-3.0-or-later

// Command devserve supervises the development build of Butler. It watches the
// source tree, rebuilds on changes, and restarts the application without
// recreating its container.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"
)

// BuildFunc compiles the application into output.
type BuildFunc func(ctx context.Context, sourceDir, output string) error

// Config controls the development supervisor.
type Config struct {
	SourceDir  string
	BuildDir   string
	AppDir     string
	BinaryName string

	GoBinary string
	Version  string
	Commit   string
	Date     string
	AppArgs  []string

	PollInterval    time.Duration
	Debounce        time.Duration
	ReloadTimeout   time.Duration
	ShutdownTimeout time.Duration

	Build       BuildFunc
	Output      io.Writer
	ErrorOutput io.Writer
}

func (c *Config) applyDefaults() {
	if c.BinaryName == "" {
		c.BinaryName = "butler"
	}
	if c.GoBinary == "" {
		c.GoBinary = "go"
	}
	if c.Version == "" {
		c.Version = "dev"
	}
	if c.Commit == "" {
		c.Commit = "none"
	}
	if c.Date == "" {
		c.Date = "unknown"
	}
	if c.AppArgs == nil {
		c.AppArgs = []string{"serve"}
	}
	if c.AppDir == "" {
		c.AppDir = c.SourceDir
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 250 * time.Millisecond
	}
	if c.Debounce <= 0 {
		c.Debounce = 300 * time.Millisecond
	}
	if c.ReloadTimeout <= 0 {
		c.ReloadTimeout = 10 * time.Second
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = 30 * time.Second
	}
	if c.Output == nil {
		c.Output = os.Stdout
	}
	if c.ErrorOutput == nil {
		c.ErrorOutput = os.Stderr
	}
}

func (c Config) validate() error {
	if c.SourceDir == "" {
		return fmt.Errorf("source directory is required")
	}
	if c.BuildDir == "" {
		return fmt.Errorf("build directory is required")
	}
	if info, err := os.Stat(c.SourceDir); err != nil {
		return fmt.Errorf("source directory: %w", err)
	} else if !info.IsDir() {
		return fmt.Errorf("source directory %q is not a directory", c.SourceDir)
	}
	if info, err := os.Stat(c.AppDir); err != nil {
		return fmt.Errorf("application directory: %w", err)
	} else if !info.IsDir() {
		return fmt.Errorf("application directory %q is not a directory", c.AppDir)
	}
	if len(c.AppArgs) == 0 {
		return fmt.Errorf("application argument list must not be empty")
	}
	return nil
}

func (c Config) binaryPath() string {
	return filepath.Join(c.BuildDir, c.BinaryName)
}

func newLogger(errOut io.Writer) *log.Logger {
	return log.New(errOut, "devserve: ", log.LstdFlags|log.Lmicroseconds)
}
