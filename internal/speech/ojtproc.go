package speech

import (
	"cmp"
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	DefaultOpenJTalkWorkerBin = "/usr/local/bin/ojt-worker"
	DefaultOpenJTalkIdleTTL   = 15 * time.Second
	DefaultOpenJTalkStopGrace = 3 * time.Second
	defaultOJTHTTPTimeout     = 30 * time.Second
)

// OpenJTalkSupervisorConfig configures the on-demand resident ojt-worker UNIX-socket subprocess.
type OpenJTalkSupervisorConfig struct {
	BinaryPath          string
	SocketPath          string
	DicDir              string
	VoiceDir            string
	IdleTTL             time.Duration
	StopGrace           time.Duration
	LogLevel            slog.Level
	StartupTimeout      time.Duration
	HealthPollInterval  time.Duration
	InitialCrashBackoff time.Duration
	MaxCrashBackoff     time.Duration
	KillGrace           time.Duration

	// Unexported test hooks (never set in production).
	euidFn              func() int
	testArgs            []string
	testEnv             []string
	skipJemallocPreload bool
}

// OpenJTalkSupervisor manages an on-demand resident ojt-worker child process over a UNIX domain socket.
// Memory drops strictly to 0 MB whenever stopped.
type OpenJTalkSupervisor struct {
	udsProcessSupervisor
	cfg         OpenJTalkSupervisorConfig
	peerMu      sync.RWMutex
	peerStateFn func() SupervisorState
}

// SetPeerStateFunc registers the voicevox-go supervisor's State() callback so shared naist-jdic
// dictionary pages are evicted only when neither worker is starting or running.
func (s *OpenJTalkSupervisor) SetPeerStateFunc(fn func() SupervisorState) {
	if s == nil {
		return
	}
	s.peerMu.Lock()
	s.peerStateFn = fn
	s.peerMu.Unlock()
}

func (s *OpenJTalkSupervisor) peerState() SupervisorState {
	s.peerMu.RLock()
	fn := s.peerStateFn
	s.peerMu.RUnlock()
	if fn == nil {
		return StateStopped
	}
	return fn()
}

func (s *OpenJTalkSupervisor) evictPostExitPageCache() {
	EvictFilePageCache(s.cfg.BinaryPath, false)
	EvictDirPageCache(s.cfg.VoiceDir, []string{".htsvoice"}, false)
	evictOpenJTalkDictIfPeerStopped(s.cfg.DicDir, s.peerState)
	LogCgroupMemoryDiagnostic(s.logger, "ojt_worker_exited")
}

// NewOpenJTalkSupervisor creates a supervisor wired to an HTTP client dialing over the configured UNIX socket.
func NewOpenJTalkSupervisor(cfg OpenJTalkSupervisorConfig, logger *slog.Logger) *OpenJTalkSupervisor {
	cfg.BinaryPath = cmp.Or(strings.TrimSpace(cfg.BinaryPath), DefaultOpenJTalkWorkerBin)
	cfg.DicDir = cmp.Or(strings.TrimSpace(cfg.DicDir), DefaultOpenJTalkDicDir)
	cfg.VoiceDir = cmp.Or(strings.TrimSpace(cfg.VoiceDir), DefaultOpenJTalkVoiceDir)
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultOpenJTalkIdleTTL
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultOpenJTalkStopGrace
	}
	if cfg.euidFn == nil {
		cfg.euidFn = currentEUID
	}

	s := &OpenJTalkSupervisor{cfg: cfg}
	s.init(udsProcessSpec{
		componentName:       "openjtalk-supervisor",
		binaryName:          "ojt-worker",
		binaryPath:          cfg.BinaryPath,
		socketPath:          cfg.SocketPath,
		defaultSockDir:      "openjtalk",
		defaultSockFile:     "openjtalk.sock",
		stopGrace:           cfg.StopGrace,
		startupTimeout:      cfg.StartupTimeout,
		healthPollInterval:  cfg.HealthPollInterval,
		initialCrashBackoff: cfg.InitialCrashBackoff,
		maxCrashBackoff:     cfg.MaxCrashBackoff,
		killGrace:           cfg.KillGrace,
		maxIdleConns:        4,
		maxIdleConnsPerHost: 2,
		httpTimeout:         defaultOJTHTTPTimeout,
		euidFn:              cfg.euidFn,
		testArgs:            cfg.testArgs,
		buildEnv:            s.BuildChildEnv,
		beforeStopped:       s.evictPostExitPageCache,
	}, logger)
	return s
}

// BuildChildEnv constructs a strict allowlist environment slice from scratch (never inheriting os.Environ()).
func (s *OpenJTalkSupervisor) BuildChildEnv() []string {
	env := make([]string, 0, 18)
	env = append(env,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/nonexistent",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	)
	if !s.cfg.skipJemallocPreload {
		env = append(env,
			"LD_PRELOAD=libjemalloc.so.2",
			"MALLOC_CONF=background_thread:true,dirty_decay_ms:500,muzzy_decay_ms:0,narenas:1",
		)
	}
	env = append(env,
		"OJT_UNIX_SOCKET="+s.ResolvedSocketPath(),
		"OJT_UNIX_SOCKET_MODE="+s.ResolvedSocketMode(),
		"OJT_WATCH_STDIN=true",
		"OJT_IDLE_EXIT_TTL="+s.cfg.IdleTTL.String(),
		"OJT_DIC_DIR="+s.cfg.DicDir,
		"OJT_VOICE_DIR="+s.cfg.VoiceDir,
		"OJT_LRU_VOICES=2",
		"OJT_LOG_LEVEL="+slogLevelName(s.cfg.LogLevel),
		"GOMEMLIMIT=16MiB",
		"GOGC=50",
	)
	if len(s.cfg.testEnv) > 0 {
		env = append(env, s.cfg.testEnv...)
	}
	return env
}

func (s *OpenJTalkSupervisor) buildCommand(ctx context.Context, args []string) *exec.Cmd {
	return s.buildCommandWithEnv(ctx, args, s.BuildChildEnv())
}

var _ ProcessMetricsSource = (*OpenJTalkSupervisor)(nil)
