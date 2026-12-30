package speech

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type workerEnvOptions struct {
	tmpDir         string
	includeLCAll   bool
	skipJemalloc   bool
	jemallocArenas int
	goMemLimit     string
	goGC           string
	extra          []string
	testEnv        []string
}

// buildBaseWorkerEnv builds a strict allowlist child environment slice from scratch
// (never inheriting os.Environ()) shared across voicevox-go, ojt-worker, and chibi-worker.
func buildBaseWorkerEnv(opts workerEnvOptions) []string {
	env := make([]string, 0, 8+len(opts.extra)+len(opts.testEnv))
	env = append(env,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/nonexistent",
	)
	if opts.tmpDir != "" {
		env = append(env, "TMPDIR="+opts.tmpDir)
	}
	env = append(env, "LANG=C.UTF-8")
	if opts.includeLCAll {
		env = append(env, "LC_ALL=C.UTF-8")
	}
	if !opts.skipJemalloc && opts.jemallocArenas > 0 {
		env = append(env,
			"LD_PRELOAD=libjemalloc.so.2",
			"MALLOC_CONF=background_thread:true,dirty_decay_ms:500,muzzy_decay_ms:0,narenas:"+strconv.Itoa(opts.jemallocArenas),
		)
	}
	env = append(env, opts.extra...)
	if opts.goMemLimit != "" {
		env = append(env, "GOMEMLIMIT="+opts.goMemLimit)
	}
	if opts.goGC != "" {
		env = append(env, "GOGC="+opts.goGC)
	}
	if len(opts.testEnv) > 0 {
		env = append(env, opts.testEnv...)
	}
	return env
}

func (s *udsProcessSupervisor) clearStartingLocked(attempt *startAttempt) bool {
	if s.starting == attempt {
		s.starting = nil
	}
	if s.state == StateStarting {
		s.state = StateStopped
	}
	return s.closed
}

func (s *udsProcessSupervisor) abortPreSpawn(attempt *startAttempt, err error) {
	s.mu.Lock()
	closed := s.clearStartingLocked(attempt)
	s.mu.Unlock()
	if closed {
		attempt.err = ErrSupervisorClosed
		return
	}
	attempt.err = err
}

func (s *udsProcessSupervisor) stopOrWait(ctx context.Context, mp *managedProcess, sendUnload bool) error {
	if mp.stopStarted.CompareAndSwap(false, true) {
		teardownTimeout := s.spec.killGrace*2 + 2*time.Second
		if sendUnload {
			teardownTimeout += defaultUnloadTimeout
		}
		go func() {
			tCtx, cancel := context.WithTimeout(context.Background(), teardownTimeout)
			defer cancel()
			s.stopProcessWithCtx(tCtx, mp, sendUnload)
			s.CloseIdleConnections()
		}()
	}
	select {
	case <-mp.waitDone:
		s.CloseIdleConnections()
		return nil
	case <-ctx.Done():
		s.CloseIdleConnections()
		return ctx.Err()
	}
}

func (s *udsProcessSupervisor) runStartup(attempt *startAttempt, attemptCtx context.Context, gen uint64) {
	defer attempt.cancel()
	defer close(attempt.done)

	if err := attemptCtx.Err(); err != nil {
		s.abortPreSpawn(attempt, err)
		return
	}

	if beforeStart := s.beforeStartHook(); beforeStart != nil {
		beforeStart(attemptCtx)
		if err := attemptCtx.Err(); err != nil {
			s.abortPreSpawn(attempt, err)
			return
		}
	}

	mp, err := s.spawnProcess(gen)
	if err != nil {
		s.mu.Lock()
		closed := s.clearStartingLocked(attempt)
		if !closed && attemptCtx.Err() == nil {
			s.recordFailureLocked()
		}
		s.mu.Unlock()
		attempt.err = err
		return
	}

	s.mu.Lock()
	if s.closed || attemptCtx.Err() != nil {
		closed := s.closed
		mp.expectedStop.Store(true)
		s.proc = mp
		s.state = StateStopping
		s.stoppingDone = mp.waitDone
		if s.starting == attempt {
			s.starting = nil
		}
		s.mu.Unlock()
		// Start waitLoop strictly after s.proc = mp so fast child exit always resets s.state.
		go s.waitLoop(mp)

		_ = s.stopOrWait(context.Background(), mp, false)
		if closed {
			attempt.err = ErrSupervisorClosed
		} else {
			attempt.err = attemptCtx.Err()
		}
		return
	}
	s.proc = mp
	s.mu.Unlock()
	// Start waitLoop strictly after s.proc = mp so fast child exit always resets s.state.
	go s.waitLoop(mp)

	if err := s.waitForHealthy(attemptCtx, mp); err != nil {
		mp.expectedStop.Store(true)
		s.mu.Lock()
		if s.proc == mp {
			s.state = StateStopping
			s.stoppingDone = mp.waitDone
		}
		if s.starting == attempt {
			s.starting = nil
		}
		// Only record crash backoff for genuine startup failures, not waiter-driven cancellation.
		if !s.closed && attemptCtx.Err() == nil {
			s.recordFailureLocked()
		}
		s.mu.Unlock()

		_ = s.stopOrWait(context.Background(), mp, false)
		if tail := strings.TrimSpace(mp.stderr.String()); tail != "" {
			err = fmt.Errorf("%w (stderr: %s)", err, tail)
		}
		attempt.err = err
		return
	}

	s.mu.Lock()
	if s.closed || s.proc != mp || s.state != StateStarting {
		if s.starting == attempt {
			s.starting = nil
		}
		shouldStop := s.proc == mp
		if shouldStop {
			mp.expectedStop.Store(true)
			s.state = StateStopping
			s.stoppingDone = mp.waitDone
		}
		s.mu.Unlock()
		if shouldStop {
			_ = s.stopOrWait(context.Background(), mp, false)
		}
		attempt.err = ErrSupervisorClosed
		return
	}
	s.state = StateRunning
	s.starting = nil
	attempt.gen = mp.gen
	s.mu.Unlock()

	s.logger.Info(s.spec.binaryName+" worker ready",
		slog.Uint64("gen", mp.gen),
		slog.Int("pid", mp.cmd.Process.Pid),
		slog.String("socket", s.ResolvedSocketPath()),
	)
	if s.spec.onReadyFn != nil {
		if onReady := s.spec.onReadyFn(); onReady != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), policyApplyTimeout)
				defer cancel()
				onReady(ctx)
			}()
		}
	}
}

func (s *udsProcessSupervisor) spawnProcess(gen uint64) (*managedProcess, error) {
	sockPath := s.ResolvedSocketPath()
	cacheDir := ""
	if s.spec.cacheDirFn != nil {
		cacheDir = s.spec.cacheDirFn()
	}
	tmpDir := ""
	if s.spec.tmpDirFn != nil {
		tmpDir = s.spec.tmpDirFn()
	}
	if err := prepareRuntimeDirs(sockPath, cacheDir, tmpDir, s.shouldDropPrivileges()); err != nil {
		return nil, fmt.Errorf("prepare %s runtime dirs: %w", s.spec.defaultSockDir, err)
	}

	childR, parentW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create %s lifetime pipe: %w", s.spec.defaultSockDir, err)
	}

	var env []string
	if s.spec.buildEnv != nil {
		env = s.spec.buildEnv()
	}
	cmd := s.buildCommandWithEnv(nil, s.spec.testArgs, env)
	cmd.Stdin = childR
	stderrBuf := newStderrRingBuffer(stderrRingCapacity)
	cmd.Stderr = stderrBuf
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		_ = childR.Close()
		_ = parentW.Close()
		return nil, fmt.Errorf("start %s (%s): %w", s.spec.binaryName, s.spec.binaryPath, err)
	}
	if prioErr := lowerChildProcessPriority(cmd.Process.Pid); prioErr != nil {
		s.logger.Debug("failed to lower worker child process priority",
			slog.String("worker", s.spec.binaryName),
			slog.Int("pid", cmd.Process.Pid),
			slog.Any("err", prioErr),
		)
	}
	// Close the read end in the parent immediately so EOF fires when parentW closes or parent dies.
	_ = childR.Close()

	return &managedProcess{
		gen:      gen,
		cmd:      cmd,
		parentW:  parentW,
		stderr:   stderrBuf,
		waitDone: make(chan struct{}),
	}, nil
}

func (s *udsProcessSupervisor) waitLoop(mp *managedProcess) {
	err := mp.cmd.Wait()
	mp.closePipe()
	mp.waitErr = err

	var (
		wasCurrent         bool
		wasUnexpectedCrash bool
	)
	s.mu.Lock()
	wasCurrent = s.proc == mp
	wasUnexpectedCrash = wasCurrent && !mp.expectedStop.Load() && (s.state == StateRunning || mp.recovering.Load()) && err != nil
	if wasCurrent {
		// Transition to StateStopping while running beforeStopped (e.g. page-cache eviction)
		// so concurrent EnsureRunning() callers block on mp.waitDone and cannot race a fresh
		// child spawn against POSIX_FADV_DONTNEED.
		s.state = StateStopping
		s.stoppingDone = mp.waitDone
	}
	s.mu.Unlock()

	s.CloseIdleConnections()
	if wasCurrent && s.spec.beforeStopped != nil {
		s.spec.beforeStopped()
	}

	var fireExit bool
	s.mu.Lock()
	if s.proc == mp {
		s.proc = nil
		s.state = StateStopped
		s.stoppingDone = nil
		if wasUnexpectedCrash && !s.closed {
			s.recordFailureLocked()
		}
		fireExit = true
	}
	s.mu.Unlock()

	close(mp.waitDone)

	if wasUnexpectedCrash {
		s.logger.Warn(s.spec.binaryName+" worker exited unexpectedly",
			slog.Uint64("gen", mp.gen),
			slog.Any("err", err),
			slog.String("stderr_tail", strings.TrimSpace(mp.stderr.String())),
		)
	} else if fireExit {
		s.logger.Info(s.spec.binaryName+" worker exited",
			slog.Uint64("gen", mp.gen),
			slog.Any("err", err),
		)
	}
	if fireExit && s.spec.onExitFn != nil {
		if onExit := s.spec.onExitFn(); onExit != nil {
			onExit()
		}
	}
}

func (s *udsProcessSupervisor) waitForHealthy(ctx context.Context, mp *managedProcess) error {
	deadline := s.nowFn().Add(s.spec.startupTimeout)
	poll := s.spec.healthPollInterval
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-mp.waitDone:
			return fmt.Errorf("%s exited during startup: %v", s.spec.binaryName, mp.waitErr)
		default:
		}

		if s.probeHealth(ctx) {
			return nil
		}

		if !s.nowFn().Before(deadline) {
			return fmt.Errorf("%s health check timed out after %s", s.spec.binaryName, s.spec.startupTimeout)
		}

		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-mp.waitDone:
			timer.Stop()
			return fmt.Errorf("%s exited during startup: %v", s.spec.binaryName, mp.waitErr)
		case <-timer.C:
		}
	}
}

func (s *udsProcessSupervisor) probeHealth(ctx context.Context) bool {
	reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix/health", nil)
	if err != nil {
		return false
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return false
	}
	drainAndCloseBody(resp.Body)
	return resp.StatusCode == http.StatusOK
}

func (s *udsProcessSupervisor) stopProcessWithCtx(ctx context.Context, mp *managedProcess, sendUnload bool) {
	if sendUnload {
		unloadTimeout := defaultUnloadTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline) / 2; rem > 0 && rem < unloadTimeout {
				unloadTimeout = rem
			}
		}
		uCtx, uCancel := context.WithTimeout(ctx, unloadTimeout)
		bodyBytes := []byte(`{"all":true,"exit_when_idle":true}`)
		req, err := http.NewRequestWithContext(uCtx, http.MethodPost, "http://unix/v1/unload", bytes.NewReader(bodyBytes))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := s.httpClient.Do(req)
			if doErr == nil {
				drainAndCloseBody(resp.Body)
			}
		}
		uCancel()
	}

	mp.closePipe()

	grace := s.spec.killGrace
	if waitForDoneCtx(ctx, mp.waitDone, min(grace, 500*time.Millisecond)) {
		return
	}

	if ctx.Err() == nil && mp.cmd != nil && mp.cmd.Process != nil {
		_ = terminateProcess(mp.cmd.Process)
		if waitForDoneCtx(ctx, mp.waitDone, grace) {
			return
		}
	}

	killProcessBestEffort(mp)
	select {
	case <-mp.waitDone:
	case <-ctx.Done():
	}
}

func waitForDoneCtx(ctx context.Context, ch <-chan struct{}, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	case <-t.C:
		return false
	}
}

func slogLevelName(lvl slog.Level) string {
	switch {
	case lvl <= slog.LevelDebug:
		return "debug"
	case lvl >= slog.LevelError:
		return "error"
	case lvl >= slog.LevelWarn:
		return "warn"
	default:
		return "info"
	}
}

type stderrRingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	cap  int
	pos  int
	full bool
}

func newStderrRingBuffer(capacity int) *stderrRingBuffer {
	if capacity <= 0 {
		capacity = stderrRingCapacity
	}
	return &stderrRingBuffer{
		buf: make([]byte, capacity),
		cap: capacity,
	}
}

func (r *stderrRingBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.pos = 0
		r.full = true
		return len(p), nil
	}
	n := copy(r.buf[r.pos:], p)
	if n < len(p) {
		copy(r.buf, p[n:])
		r.pos = len(p) - n
		r.full = true
	} else {
		r.pos += n
		if r.pos == r.cap {
			r.pos = 0
			r.full = true
		}
	}
	return len(p), nil
}

func (r *stderrRingBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return string(r.buf[:r.pos])
	}
	out := make([]byte, r.cap)
	n := copy(out, r.buf[r.pos:])
	copy(out[n:], r.buf[:r.pos])
	return string(out)
}
