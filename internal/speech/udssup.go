package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/pagecache"
)

const (
	defaultHealthPollInterval  = 25 * time.Millisecond
	defaultStartupTimeout      = 5 * time.Second
	defaultUnloadTimeout       = 2 * time.Second
	defaultKillGrace           = 3 * time.Second
	defaultInitialCrashBackoff = 1 * time.Second
	defaultMaxCrashBackoff     = 30 * time.Second
	stderrRingCapacity         = 16 * 1024
)

// ErrSupervisorClosed is returned when EnsureRunning is called after Supervisor.Shutdown.
var ErrSupervisorClosed = errors.New("speech: voicevox supervisor closed")

// SupervisorState enumerates the 4-state lifecycle of a managed UDS subprocess.
type SupervisorState int

const (
	StateStopped SupervisorState = iota
	StateStarting
	StateRunning
	StateStopping
)

func (s SupervisorState) String() string {
	switch s {
	case StateStopped:
		return "stopped"
	case StateStarting:
		return "starting"
	case StateRunning:
		return "running"
	case StateStopping:
		return "stopping"
	default:
		return fmt.Sprintf("unknown(%d)", int(s))
	}
}

// ProcessRuntimeMetrics captures live sleep-safe metrics from an already-running subprocess.
type ProcessRuntimeMetrics struct {
	Running      bool
	PID          int
	RSSMB        float64
	LoadedSlots  int
	Evictions    uint64
	HasEvictions bool
}

// ProcessMetricsSource exposes sleep-safe metrics without waking stopped worker processes.
type ProcessMetricsSource interface {
	IsRunning() bool
	RuntimeMetrics(ctx context.Context, readRSS func(pid int) (float64, error)) ProcessRuntimeMetrics
}

type managedProcess struct {
	gen           uint64
	cmd           *exec.Cmd
	parentW       *os.File
	closePipeOnce sync.Once
	stopStarted   atomic.Bool
	expectedStop  atomic.Bool
	recovering    atomic.Bool
	stderr        *stderrRingBuffer
	waitDone      chan struct{}
	waitErr       error
}

func (mp *managedProcess) closePipe() {
	mp.closePipeOnce.Do(func() {
		if mp.parentW != nil {
			_ = mp.parentW.Close()
		}
	})
}

type startAttempt struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	canceled bool
	gen      uint64
	err      error
}

type udsProcessSpec struct {
	componentName       string
	binaryName          string
	binaryPath          string
	socketPath          string
	defaultSockDir      string
	defaultSockFile     string
	cacheDirFn          func() string
	tmpDirFn            func() string
	stopGrace           time.Duration
	startupTimeout      time.Duration
	healthPollInterval  time.Duration
	initialCrashBackoff time.Duration
	maxCrashBackoff     time.Duration
	killGrace           time.Duration
	maxIdleConns        int
	maxIdleConnsPerHost int
	httpTimeout         time.Duration
	euidFn              func() int
	testArgs            []string
	buildEnv            func() []string
	beforeStopped       func()
	onReadyFn           func() func(ctx context.Context)
	onExitFn            func() func()
}

type udsProcessSupervisor struct {
	spec       udsProcessSpec
	logger     *slog.Logger
	transport  *http.Transport
	httpClient *http.Client
	nowFn      func() time.Time

	mu               sync.Mutex
	state            SupervisorState
	closed           bool
	genSeq           uint64
	proc             *managedProcess
	starting         *startAttempt
	stoppingDone     chan struct{}
	stopTimer        *time.Timer
	stopTimerGen     uint64
	stopPendingUntil time.Time
	crashCount       int
	nextStartAllowed time.Time
	beforeStartFn    func(ctx context.Context)

	peerMu      sync.RWMutex
	peerStateFn func() SupervisorState
}

func (s *udsProcessSupervisor) init(spec udsProcessSpec, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if spec.startupTimeout <= 0 {
		spec.startupTimeout = defaultStartupTimeout
	}
	if spec.healthPollInterval <= 0 {
		spec.healthPollInterval = defaultHealthPollInterval
	}
	if spec.initialCrashBackoff <= 0 {
		spec.initialCrashBackoff = defaultInitialCrashBackoff
	}
	if spec.maxCrashBackoff <= 0 {
		spec.maxCrashBackoff = defaultMaxCrashBackoff
	}
	if spec.killGrace <= 0 {
		spec.killGrace = defaultKillGrace
	}
	if spec.euidFn == nil {
		spec.euidFn = currentEUID
	}
	if spec.maxIdleConns <= 0 {
		spec.maxIdleConns = 4
	}
	if spec.maxIdleConnsPerHost <= 0 {
		spec.maxIdleConnsPerHost = 2
	}

	s.spec = spec
	s.logger = logger.With(slog.String("component", spec.componentName))
	s.nowFn = time.Now
	s.state = StateStopped

	sockPath := s.ResolvedSocketPath()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			d.Timeout = 2 * time.Second
			return d.DialContext(ctx, "unix", sockPath)
		},
		DisableCompression:  true,
		ReadBufferSize:      32 * 1024,
		WriteBufferSize:     8 * 1024,
		MaxIdleConns:        spec.maxIdleConns,
		MaxIdleConnsPerHost: spec.maxIdleConnsPerHost,
		IdleConnTimeout:     30 * time.Second,
	}
	s.transport = tr
	s.httpClient = &http.Client{
		Timeout:   spec.httpTimeout,
		Transport: tr,
	}
}

func (s *udsProcessSupervisor) shouldDropPrivileges() bool {
	return s.spec.euidFn() == 0
}

// ResolvedSocketPath returns the UNIX domain socket path for the current effective UID.
func (s *udsProcessSupervisor) ResolvedSocketPath() string {
	if p := strings.TrimSpace(s.spec.socketPath); p != "" {
		return p
	}
	euid := s.spec.euidFn()
	if euid == 0 {
		return "/run/" + s.spec.defaultSockDir + "/" + s.spec.defaultSockFile
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("bots-%s-%d", s.spec.defaultSockDir, euid), "run", s.spec.defaultSockFile)
}

// ResolvedSocketMode returns "0660" when dropping from root to UID 10001/GID 0, else "0600".
func (s *udsProcessSupervisor) ResolvedSocketMode() string {
	if s.shouldDropPrivileges() {
		return "0660"
	}
	return "0600"
}

func (s *udsProcessSupervisor) buildCommandWithEnv(ctx context.Context, args, env []string) *exec.Cmd {
	var cmd *exec.Cmd
	if ctx != nil {
		cmd = exec.CommandContext(ctx, s.spec.binaryPath, args...)
	} else {
		cmd = exec.Command(s.spec.binaryPath, args...)
	}
	cmd.Env = env
	configureChildProcAttr(cmd, s.shouldDropPrivileges())
	return cmd
}

// HTTPClient returns the shared UNIX-socket HTTP client.
func (s *udsProcessSupervisor) HTTPClient() *http.Client {
	return s.httpClient
}

// CloseIdleConnections discards any cached HTTP keep-alive connections to the UNIX socket.
func (s *udsProcessSupervisor) CloseIdleConnections() {
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
}

// State returns the current lifecycle state.
func (s *udsProcessSupervisor) State() SupervisorState {
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	return st
}

// IsRunning reports whether a worker subprocess is currently healthy and running.
func (s *udsProcessSupervisor) IsRunning() bool {
	s.mu.Lock()
	ok := s.state == StateRunning && s.proc != nil
	s.mu.Unlock()
	return ok
}

// PID returns the OS process ID of the running subprocess, or 0 when stopped.
func (s *udsProcessSupervisor) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateRunning || s.proc == nil || s.proc.cmd == nil || s.proc.cmd.Process == nil {
		return 0
	}
	return s.proc.cmd.Process.Pid
}

// RuntimeMetrics reads live RSS only when the worker is already running (never wakes it).
func (s *udsProcessSupervisor) RuntimeMetrics(_ context.Context, readRSS func(pid int) (float64, error)) ProcessRuntimeMetrics {
	if s == nil || !s.IsRunning() {
		return ProcessRuntimeMetrics{}
	}
	pid := s.PID()
	var rss float64
	if pid > 0 && readRSS != nil {
		if r, err := readRSS(pid); err == nil && r > 0 {
			rss = r
		}
	}
	return ProcessRuntimeMetrics{
		Running: true,
		PID:     pid,
		RSSMB:   rss,
	}
}

// EnsureRunning guarantees a healthy subprocess is listening on the UNIX socket.
func (s *udsProcessSupervisor) EnsureRunning(ctx context.Context) error {
	_, err := s.ensureRunningGen(ctx)
	return err
}

func (s *udsProcessSupervisor) ensureRunningGen(ctx context.Context) (uint64, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, ErrSupervisorClosed
		}

		switch s.state {
		case StateRunning:
			if s.proc != nil {
				gen := s.proc.gen
				s.mu.Unlock()
				return gen, nil
			}
			s.state = StateStopped
			s.mu.Unlock()
			continue

		case StateStarting:
			attempt := s.starting
			if attempt == nil {
				s.mu.Unlock()
				continue
			}
			if attempt.canceled {
				s.mu.Unlock()
				select {
				case <-attempt.done:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
				continue
			}
			attempt.waiters++
			s.mu.Unlock()
			select {
			case <-attempt.done:
				s.releaseStartWaiter(attempt)
				if attempt.err != nil {
					if errors.Is(attempt.err, context.Canceled) && ctx.Err() == nil && !s.isClosed() {
						continue
					}
					return 0, attempt.err
				}
				return attempt.gen, nil
			case <-ctx.Done():
				s.releaseStartWaiter(attempt)
				return 0, ctx.Err()
			}

		case StateStopping:
			waitDone := s.stoppingDone
			s.mu.Unlock()
			if waitDone != nil {
				select {
				case <-waitDone:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}
			s.CloseIdleConnections()
			continue

		case StateStopped:
			if !s.nextStartAllowed.IsZero() {
				if wait := s.nextStartAllowed.Sub(s.nowFn()); wait > 0 {
					s.mu.Unlock()
					t := time.NewTimer(wait)
					select {
					case <-t.C:
					case <-ctx.Done():
						t.Stop()
						return 0, ctx.Err()
					}
					continue
				}
			}

			s.genSeq++
			gen := s.genSeq
			attemptCtx, attemptCancel := context.WithCancel(context.Background())
			attempt := &startAttempt{
				done:    make(chan struct{}),
				cancel:  attemptCancel,
				waiters: 1,
				gen:     gen,
			}
			s.state = StateStarting
			s.starting = attempt
			if !s.stopPendingUntil.IsZero() {
				rem := s.stopPendingUntil.Sub(s.nowFn())
				s.stopPendingUntil = time.Time{}
				if rem > 0 {
					timerGen := s.stopTimerGen
					if s.stopTimer != nil {
						s.stopTimer.Stop()
					}
					s.stopTimer = time.AfterFunc(rem, func() {
						s.executeScheduledStop(timerGen)
					})
				}
			}
			s.mu.Unlock()

			go s.runStartup(attempt, attemptCtx, gen)

			select {
			case <-attempt.done:
				s.releaseStartWaiter(attempt)
				if attempt.err != nil {
					return 0, attempt.err
				}
				return attempt.gen, nil
			case <-ctx.Done():
				s.releaseStartWaiter(attempt)
				return 0, ctx.Err()
			}
		}
	}
}

func (s *udsProcessSupervisor) releaseStartWaiter(attempt *startAttempt) {
	var cancel context.CancelFunc
	s.mu.Lock()
	if attempt.waiters > 0 {
		attempt.waiters--
	}
	if attempt.waiters == 0 && s.starting == attempt {
		attempt.canceled = true
		cancel = attempt.cancel
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *udsProcessSupervisor) isClosed() bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return closed
}

// SetBeforeStart registers a hook invoked once inside coalesced cold startup right before
// spawning the worker subprocess (never called when the worker is already running).
func (s *udsProcessSupervisor) SetBeforeStart(fn func(ctx context.Context)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.beforeStartFn = fn
	s.mu.Unlock()
}

func (s *udsProcessSupervisor) beforeStartHook() func(ctx context.Context) {
	s.mu.Lock()
	fn := s.beforeStartFn
	s.mu.Unlock()
	return fn
}

// SetPeerStateFunc registers a peer supervisor's State() callback so shared dictionary
// pages are evicted only when neither worker is starting or running.
func (s *udsProcessSupervisor) SetPeerStateFunc(fn func() SupervisorState) {
	if s == nil {
		return
	}
	s.peerMu.Lock()
	s.peerStateFn = fn
	s.peerMu.Unlock()
}

func (s *udsProcessSupervisor) peerState() SupervisorState {
	s.peerMu.RLock()
	fn := s.peerStateFn
	s.peerMu.RUnlock()
	if fn == nil {
		return StateStopped
	}
	return fn()
}

// doWithRetry ensures the worker is running, executes a buffered UDS operation,
// recovers and retries once on retryable draining/socket errors, and marks work succeeded.
func (s *udsProcessSupervisor) doWithRetry(ctx context.Context, op func(context.Context) ([]byte, error)) ([]byte, error) {
	gen, err := s.ensureRunningGen(ctx)
	if err != nil {
		return nil, err
	}
	blob, err := op(ctx)
	if err != nil && ctx.Err() == nil && isEmbeddedRetryable(err) {
		if recErr := s.RecoverFromError(ctx, gen); recErr != nil {
			return nil, recErr
		}
		blob, err = op(ctx)
	}
	if err != nil {
		return nil, err
	}
	s.MarkWorkSucceeded()
	return blob, nil
}

// MarkWorkSucceeded resets crash backoff once the worker has successfully served a real
// synthesis or prewarm request (rather than immediately on /health readiness).
func (s *udsProcessSupervisor) MarkWorkSucceeded() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.crashCount = 0
	s.nextStartAllowed = time.Time{}
	s.mu.Unlock()
}

var (
	naistJdicEvictMu   sync.Mutex
	openJTalkDictFiles = []string{"sys.dic", "matrix.bin", "char.bin", "unk.dic"}
)

func evictOpenJTalkDictIfPeerStopped(dicDir string, peerState func() SupervisorState) {
	dicDir = strings.TrimSpace(dicDir)
	if dicDir == "" {
		return
	}
	naistJdicEvictMu.Lock()
	defer naistJdicEvictMu.Unlock()
	if peerState != nil && peerState() != StateStopped {
		return
	}
	for _, name := range openJTalkDictFiles {
		pagecache.EvictFile(filepath.Join(dicDir, name), false)
	}
}
