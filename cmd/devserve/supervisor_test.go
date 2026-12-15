// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type fakeBuilder struct {
	fail  atomic.Bool
	calls chan struct{}
	body  string
}

func (b *fakeBuilder) build(ctx context.Context, _, output string) error {
	select {
	case b.calls <- struct{}{}:
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.fail.Load() {
		return errors.New("synthetic compile failure")
	}
	if err := os.WriteFile(output, []byte(b.body), 0o755); err != nil {
		return err
	}
	return nil
}

func TestSupervisorReloadsAndKeepsWorkingAppOnBuildFailure(t *testing.T) {
	sourceDir := t.TempDir()
	buildDir := t.TempDir()
	appDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "app.log")
	t.Setenv("DEV_TEST_APP_LOG", logPath)
	writeTestFile(t, sourceDir, "main.go", "package main\n// revision 1\n")

	builder := &fakeBuilder{
		calls: make(chan struct{}, 32),
		body: `#!/bin/sh
printf 'start %s\n' "$$" >> "$DEV_TEST_APP_LOG"
trap 'printf "term %s\n" "$$" >> "$DEV_TEST_APP_LOG"; exit 0' TERM INT
while :; do sleep 0.05; done
`,
	}
	supervisor := newTestSupervisor(t, Config{
		SourceDir:    sourceDir,
		BuildDir:     buildDir,
		AppDir:       appDir,
		Build:        builder.build,
		PollInterval: 15 * time.Millisecond,
		Debounce:     25 * time.Millisecond,
	})
	signals := make(chan os.Signal, 4)
	run := runSupervisor(t, supervisor, signals)

	waitForLogCount(t, logPath, "start ", 1)
	waitForBuild(t, builder.calls)

	writeSourceRevision(t, sourceDir, 2)
	waitForBuild(t, builder.calls)
	waitForLogCount(t, logPath, "term ", 1)
	waitForLogCount(t, logPath, "start ", 2)

	builder.fail.Store(true)
	writeSourceRevision(t, sourceDir, 3)
	waitForBuild(t, builder.calls)
	time.Sleep(150 * time.Millisecond)
	if got := countLogLines(logPath, "start "); got != 2 {
		t.Fatalf("failed build started an application: %d starts", got)
	}
	if got := countLogLines(logPath, "term "); got != 1 {
		t.Fatalf("failed build stopped the running application: %d terms", got)
	}

	builder.fail.Store(false)
	writeSourceRevision(t, sourceDir, 4)
	waitForBuild(t, builder.calls)
	waitForLogCount(t, logPath, "term ", 2)
	waitForLogCount(t, logPath, "start ", 3)

	signals <- syscall.SIGTERM
	if err := run.wait(t, 5*time.Second); err != nil {
		t.Fatalf("supervisor returned an error: %v", err)
	}
	waitForLogCount(t, logPath, "term ", 3)
}

func TestSupervisorReloadTimeoutReplacesStuckApplication(t *testing.T) {
	sourceDir := t.TempDir()
	buildDir := t.TempDir()
	appDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "app.log")
	t.Setenv("DEV_TEST_APP_LOG", logPath)
	writeTestFile(t, sourceDir, "main.go", "package main\n// revision 1\n")

	builder := &fakeBuilder{
		calls: make(chan struct{}, 8),
		body: `#!/bin/sh
printf 'start %s\n' "$$" >> "$DEV_TEST_APP_LOG"
trap '' TERM INT
while :; do sleep 0.05; done
`,
	}
	supervisor := newTestSupervisor(t, Config{
		SourceDir:     sourceDir,
		BuildDir:      buildDir,
		AppDir:        appDir,
		Build:         builder.build,
		PollInterval:  15 * time.Millisecond,
		Debounce:      25 * time.Millisecond,
		ReloadTimeout: 150 * time.Millisecond,
	})
	signals := make(chan os.Signal, 4)
	run := runSupervisor(t, supervisor, signals)
	waitForLogCount(t, logPath, "start ", 1)
	oldPID := firstLoggedPID(t, logPath)

	started := time.Now()
	writeSourceRevision(t, sourceDir, 2)
	waitForBuild(t, builder.calls)
	waitForLogCount(t, logPath, "start ", 2)
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("supervisor did not wait for graceful reload shutdown (%s)", elapsed)
	}
	if err := syscall.Kill(oldPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("ignoring old application is still alive after reload: %v", err)
	}

	signals <- syscall.SIGTERM
	signals <- syscall.SIGTERM
	if err := run.wait(t, 5*time.Second); err != nil {
		t.Fatalf("supervisor returned an error: %v", err)
	}
}

func TestSupervisorSecondSignalKillsImmediately(t *testing.T) {
	sourceDir := t.TempDir()
	buildDir := t.TempDir()
	appDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "app.log")
	t.Setenv("DEV_TEST_APP_LOG", logPath)
	writeTestFile(t, sourceDir, "main.go", "package main\n")

	builder := &fakeBuilder{
		calls: make(chan struct{}, 8),
		body: `#!/bin/sh
printf 'start %s\n' "$$" >> "$DEV_TEST_APP_LOG"
trap '' TERM INT
while :; do sleep 0.05; done
`,
	}
	supervisor := newTestSupervisor(t, Config{
		SourceDir:       sourceDir,
		BuildDir:        buildDir,
		AppDir:          appDir,
		Build:           builder.build,
		PollInterval: 15 * time.Millisecond,
		Debounce:     25 * time.Millisecond,
	})
	signals := make(chan os.Signal, 4)
	run := runSupervisor(t, supervisor, signals)
	waitForLogCount(t, logPath, "start ", 1)

	signals <- syscall.SIGTERM
	time.Sleep(50 * time.Millisecond)
	started := time.Now()
	signals <- syscall.SIGTERM
	if err := run.wait(t, 2*time.Second); err != nil {
		t.Fatalf("supervisor returned an error: %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("second signal took too long to kill (%s)", elapsed)
	}
}

func newTestSupervisor(t *testing.T, cfg Config) *Supervisor {
	t.Helper()
	cfg.Output = io.Discard
	cfg.ErrorOutput = io.Discard
	supervisor, err := NewSupervisor(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	return supervisor
}

type supervisorRun struct {
	errors chan error
	done   chan struct{}
}

func (r *supervisorRun) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case err := <-r.errors:
		return err
	case <-time.After(timeout):
		t.Fatal("supervisor did not exit")
		return nil
	}
}

func runSupervisor(t *testing.T, supervisor *Supervisor, signals chan os.Signal) *supervisorRun {
	t.Helper()
	run := &supervisorRun{
		errors: make(chan error, 1),
		done:   make(chan struct{}),
	}
	go func() {
		run.errors <- supervisor.Run(signals)
		close(run.done)
	}()
	t.Cleanup(func() {
		select {
		case <-run.done:
			return
		default:
		}
		select {
		case signals <- syscall.SIGTERM:
		default:
		}
		select {
		case signals <- syscall.SIGTERM:
		default:
		}
		select {
		case <-run.done:
		case <-time.After(3 * time.Second):
		}
	})
	return run
}

func waitForBuild(t *testing.T, calls <-chan struct{}) {
	t.Helper()
	select {
	case <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("build did not start")
	}
}

func writeSourceRevision(t *testing.T, root string, revision int) {
	t.Helper()
	path := filepath.Join(root, "main.go")
	content := fmt.Sprintf("package main\n// revision %d\n", revision)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(time.Duration(revision) * time.Second)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func waitForLogCount(t *testing.T, path, prefix string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countLogLines(path, prefix) >= want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("log %q has %d lines with prefix %q, want at least %d", path, countLogLines(path, prefix), prefix, want)
}

func countLogLines(path, prefix string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

func firstLoggedPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(strings.Split(string(data), "\n")[0])
	if len(fields) != 2 {
		t.Fatalf("unexpected application log line: %q", fields)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	return pid
}
