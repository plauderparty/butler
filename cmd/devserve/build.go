// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// scriptBuild delegates to the same build script used by the production image.
// This keeps tags, linker flags, and version metadata in one place.
func scriptBuild(cfg Config) BuildFunc {
	return func(ctx context.Context, sourceDir, output string) error {
		tempDir := filepath.Join(cfg.BuildDir, "tmp")
		if err := os.MkdirAll(tempDir, 0o755); err != nil {
			return fmt.Errorf("create build temporary directory: %w", err)
		}
		cmd := exec.CommandContext(ctx, "sh", filepath.Join(sourceDir, filepath.FromSlash(buildScript)), output)
		cmd.Dir = sourceDir
		cmd.Env = setEnv(os.Environ(), map[string]string{"TMPDIR": tempDir})
		cmd.Stdout = cfg.Output
		cmd.Stderr = cfg.ErrorOutput
		configureProcessGroup(cmd)
		cmd.Cancel = func() error {
			return signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = 2 * time.Second

		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("build script: %w", err)
		}
		return nil
	}
}

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalProcessGroup(pid int, signal syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, signal)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}

func setEnv(environment []string, overrides map[string]string) []string {
	result := make([]string, 0, len(environment)+len(overrides))
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; replaced {
			continue
		}
		result = append(result, entry)
	}
	for key, value := range overrides {
		result = append(result, key+"="+value)
	}
	return result
}
