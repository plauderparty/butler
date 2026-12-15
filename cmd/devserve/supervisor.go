// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

type appProcess struct {
	cmd *exec.Cmd
}

type appExit struct {
	app *appProcess
	err error
}

type buildJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	digest string
	temp   string
}

type buildResult struct {
	job *buildJob
	err error
}

// Supervisor owns the development build loop and the application process.
type Supervisor struct {
	cfg Config
	log *log.Logger

	appExits     chan appExit
	buildResults chan buildResult
	signals      <-chan os.Signal

	current     *appProcess
	activeBuild *buildJob
	latest      snapshot

	signalCount   int
	shuttingDown  bool
	lastWatchErr  string
	buildSequence uint64

	debounceTimer *time.Timer
	debounceC     <-chan time.Time
}

// NewSupervisor validates cfg and prepares a stopped supervisor.
func NewSupervisor(cfg Config, logger *log.Logger) (*Supervisor, error) {
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.BuildDir, 0o755); err != nil {
		return nil, fmt.Errorf("create build directory: %w", err)
	}
	if cfg.Build == nil {
		cfg.Build = scriptBuild(cfg)
	}
	if logger == nil {
		logger = newLogger(cfg.ErrorOutput)
	}
	return &Supervisor{
		cfg:          cfg,
		log:          logger,
		appExits:     make(chan appExit, 8),
		buildResults: make(chan buildResult, 8),
	}, nil
}

// Run builds and runs the application until a signal requests shutdown.
func (s *Supervisor) Run(signals <-chan os.Signal) error {
	s.signals = signals
	s.removeStaleBuilds()

	initial, err := scanSource(s.cfg.SourceDir)
	if err != nil {
		return fmt.Errorf("scan source tree: %w", err)
	}
	s.latest = initial
	s.startBuild(initial)

	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	defer s.clearDebounce()

	for {
		if s.shuttingDown {
			s.stopBuildForShutdown()
			// Container stop grace is enforced by Docker, matching production.
			s.stopApp(0, "stopping application")
			return nil
		}

		select {
		case sig := <-s.signals:
			s.recordSignal(sig)
		case result := <-s.buildResults:
			s.handleBuildResult(result)
		case exit := <-s.appExits:
			s.handleAppExit(exit)
		case <-ticker.C:
			s.pollSource()
		case <-s.debounceC:
			s.debounceC = nil
			s.debounceTimer = nil
			if s.activeBuild == nil && !s.shuttingDown {
				s.startBuild(s.latest)
			}
		}
	}
}

func (s *Supervisor) recordSignal(sig os.Signal) {
	s.signalCount++
	s.shuttingDown = true
	if s.signalCount == 1 {
		s.log.Printf("received %s; shutting down", sig)
		return
	}
	s.log.Printf("received %s again; forcing shutdown", sig)
}

func (s *Supervisor) pollSource() {
	next, err := scanSource(s.cfg.SourceDir)
	if err != nil {
		if message := err.Error(); message != s.lastWatchErr {
			s.log.Printf("watching source tree: %v", err)
			s.lastWatchErr = message
		}
		return
	}
	s.lastWatchErr = ""
	if next.digest == s.latest.digest {
		return
	}

	s.latest = next
	s.log.Print("source changed; scheduling rebuild")
	if s.activeBuild != nil {
		s.cancelActiveBuild()
	}
	s.scheduleBuild()
}

func (s *Supervisor) scheduleBuild() {
	s.clearDebounce()
	s.debounceTimer = time.NewTimer(s.cfg.Debounce)
	s.debounceC = s.debounceTimer.C
}

func (s *Supervisor) clearDebounce() {
	if s.debounceTimer == nil {
		return
	}
	if !s.debounceTimer.Stop() {
		select {
		case <-s.debounceTimer.C:
		default:
		}
	}
	s.debounceTimer = nil
	s.debounceC = nil
}

func (s *Supervisor) startBuild(source snapshot) {
	ctx, cancel := context.WithCancel(context.Background())
	s.buildSequence++
	job := &buildJob{
		ctx:    ctx,
		cancel: cancel,
		digest: source.digest,
		temp:   fmt.Sprintf("%s.next-%d-%d", s.cfg.binaryPath(), os.Getpid(), s.buildSequence),
	}
	s.activeBuild = job
	s.clearDebounce()
	s.log.Printf("building %d source files", source.files)

	go func() {
		err := s.cfg.Build(ctx, s.cfg.SourceDir, job.temp)
		if err != nil {
			_ = os.Remove(job.temp)
		}
		s.buildResults <- buildResult{job: job, err: err}
	}()
}

func (s *Supervisor) cancelActiveBuild() {
	if s.activeBuild == nil {
		return
	}
	s.activeBuild.cancel()
	s.activeBuild = nil
}

// stopBuildForShutdown cancels the active build and waits briefly for its
// process group and temporary output to be cleaned up.
func (s *Supervisor) stopBuildForShutdown() {
	job := s.activeBuild
	if job == nil {
		return
	}
	job.cancel()
	s.activeBuild = nil

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case result := <-s.buildResults:
			removeBuildArtifact(result.job.temp)
			if result.job == job {
				return
			}
		case sig := <-s.signals:
			s.recordSignal(sig)
		case <-timer.C:
			s.log.Print("build did not stop after cancellation")
			return
		}
	}
}

func (s *Supervisor) handleBuildResult(result buildResult) {
	if result.job != s.activeBuild {
		removeBuildArtifact(result.job.temp)
		return
	}
	s.activeBuild = nil

	if result.err != nil {
		if errors.Is(result.err, context.Canceled) {
			return
		}
		s.log.Printf("build failed; keeping the previous application: %v", result.err)
		return
	}
	if s.shuttingDown {
		removeBuildArtifact(result.job.temp)
		return
	}

	// A save may have happened after the build started but before the next
	// poll noticed it. Never start a binary that is already stale.
	if current, err := scanSource(s.cfg.SourceDir); err == nil && current.digest != result.job.digest {
		s.latest = current
		removeBuildArtifact(result.job.temp)
		s.scheduleBuild()
		return
	}

	// Replacing a running executable by rename is safe on Linux. If this step
	// fails, the currently running process is left untouched.
	if err := os.Rename(result.job.temp, s.cfg.binaryPath()); err != nil {
		s.log.Printf("install rebuilt binary: %v", err)
		removeBuildArtifact(result.job.temp)
		return
	}
	if s.current != nil {
		s.stopApp(s.cfg.ReloadTimeout, "stopping application for reload")
		if s.shuttingDown {
			return
		}
	}
	if err := s.startApp(); err != nil {
		s.log.Printf("start application: %v", err)
	}
}

func (s *Supervisor) startApp() error {
	cmd := exec.Command(s.cfg.binaryPath(), s.cfg.AppArgs...)
	if s.cfg.AppDir != "" {
		cmd.Dir = s.cfg.AppDir
	}
	cmd.Env = os.Environ()
	cmd.Stdout = s.cfg.Output
	cmd.Stderr = s.cfg.ErrorOutput
	configureProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}
	app := &appProcess{cmd: cmd}
	s.current = app
	s.log.Printf("application started (pid %d)", cmd.Process.Pid)
	go func() {
		s.appExits <- appExit{app: app, err: cmd.Wait()}
	}()
	return nil
}

func (s *Supervisor) handleAppExit(exit appExit) {
	if exit.app != s.current {
		return
	}
	s.current = nil
	if s.shuttingDown {
		return
	}
	if exit.err != nil {
		s.log.Printf("application exited: %v; waiting for source changes", exit.err)
		return
	}
	s.log.Print("application exited; waiting for source changes")
}

func (s *Supervisor) stopApp(grace time.Duration, reason string) {
	app := s.current
	if app == nil {
		return
	}
	s.log.Print(reason)

	if s.signalCount >= 2 {
		s.killApp(app)
		return
	}
	if err := signalProcessGroup(app.cmd.Process.Pid, syscall.SIGTERM); err != nil {
		s.log.Printf("signal application: %v", err)
	}

	var timeout <-chan time.Time
	if grace > 0 {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		select {
		case exit := <-s.appExits:
			if exit.app != app {
				continue
			}
			s.current = nil
			s.log.Print("application stopped")
			return
		case sig := <-s.signals:
			s.recordSignal(sig)
			if s.signalCount >= 2 {
				s.killApp(app)
				return
			}
		case <-timeout:
			s.log.Printf("application did not stop within %s; killing", grace)
			s.killApp(app)
			return
		}
	}
}

func (s *Supervisor) killApp(app *appProcess) {
	s.log.Print("killing application")
	if err := signalProcessGroup(app.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		s.log.Printf("kill application: %v", err)
	}
	s.waitForExit(app, 2*time.Second)
	if s.current == app {
		s.current = nil
	}
}

func (s *Supervisor) waitForExit(app *appProcess, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case exit := <-s.appExits:
			if exit.app == app {
				return
			}
		case <-timer.C:
			s.log.Print("application did not exit after SIGKILL")
			return
		}
	}
}

func (s *Supervisor) removeStaleBuilds() {
	matches, err := filepath.Glob(s.cfg.binaryPath() + ".next-*")
	if err != nil {
		s.log.Printf("find stale build artifacts: %v", err)
		return
	}
	for _, path := range matches {
		removeBuildArtifact(path)
	}
}

func removeBuildArtifact(path string) {
	_ = os.Remove(path)
}
