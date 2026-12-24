package speech

import (
	"cmp"
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

const (
	DefaultChibiWorkerBin   = "/usr/local/bin/chibi-worker"
	defaultChibiHTTPTimeout = 30 * time.Second
)

// ChibiSupervisorConfig configures the on-demand resident chibi-worker UNIX-socket subprocess.
type ChibiSupervisorConfig struct {
	BinaryPath          string
	SocketPath          string
	ModelsDir           string
	TTSModelFile        string
	YomiModelFile       string
	WordsFile           string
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

// ChibiSupervisor manages an on-demand chibi-worker child process over a UNIX domain socket.
// Memory drops strictly to 0 MB whenever stopped, and model/binary page caches are evicted on exit.
type ChibiSupervisor struct {
	udsProcessSupervisor
	cfg ChibiSupervisorConfig
}

func (s *ChibiSupervisor) evictPostExitPageCache() {
	EvictFilePageCache(s.cfg.BinaryPath, false)
	EvictDirPageCache(s.cfg.ModelsDir, []string{".gguf", ".tsv"}, false)
	LogCgroupMemoryDiagnostic(s.logger, "chibi_worker_exited")
}

// NewChibiSupervisor creates a supervisor wired to an HTTP client dialing over the configured UNIX socket.
func NewChibiSupervisor(cfg ChibiSupervisorConfig, logger *slog.Logger) *ChibiSupervisor {
	cfg.BinaryPath = cmp.Or(strings.TrimSpace(cfg.BinaryPath), DefaultChibiWorkerBin)
	cfg.ModelsDir = cmp.Or(strings.TrimSpace(cfg.ModelsDir), DefaultChibiModelsDir)
	cfg.TTSModelFile = cmp.Or(strings.TrimSpace(cfg.TTSModelFile), DefaultChibiTTSFile)
	cfg.YomiModelFile = cmp.Or(strings.TrimSpace(cfg.YomiModelFile), DefaultChibiYomiFile)
	cfg.WordsFile = cmp.Or(strings.TrimSpace(cfg.WordsFile), DefaultChibiWordsFile)
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultChibiIdleTTL
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultChibiStopGrace
	}
	if cfg.euidFn == nil {
		cfg.euidFn = currentEUID
	}

	s := &ChibiSupervisor{cfg: cfg}
	s.init(udsProcessSpec{
		componentName:       "chibi-supervisor",
		binaryName:          "chibi-worker",
		binaryPath:          cfg.BinaryPath,
		socketPath:          cfg.SocketPath,
		defaultSockDir:      "chibi",
		defaultSockFile:     "chibi.sock",
		stopGrace:           cfg.StopGrace,
		startupTimeout:      cfg.StartupTimeout,
		healthPollInterval:  cfg.HealthPollInterval,
		initialCrashBackoff: cfg.InitialCrashBackoff,
		maxCrashBackoff:     cfg.MaxCrashBackoff,
		killGrace:           cfg.KillGrace,
		maxIdleConns:        4,
		maxIdleConnsPerHost: 2,
		httpTimeout:         defaultChibiHTTPTimeout,
		euidFn:              cfg.euidFn,
		testArgs:            cfg.testArgs,
		buildEnv:            s.BuildChildEnv,
		beforeStopped:       s.evictPostExitPageCache,
	}, logger)
	return s
}

// BuildChildEnv constructs a strict allowlist environment slice from scratch (never inheriting os.Environ()).
func (s *ChibiSupervisor) BuildChildEnv() []string {
	env := make([]string, 0, 20)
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
		"CHIBI_UNIX_SOCKET="+s.ResolvedSocketPath(),
		"CHIBI_UNIX_SOCKET_MODE="+s.ResolvedSocketMode(),
		"CHIBI_WATCH_STDIN=true",
		"CHIBI_IDLE_EXIT_TTL="+s.cfg.IdleTTL.String(),
		"CHIBI_MODELS_DIR="+s.cfg.ModelsDir,
		"CHIBI_TTS_MODEL_FILE="+s.cfg.TTSModelFile,
		"CHIBI_YOMI_MODEL_FILE="+s.cfg.YomiModelFile,
		"CHIBI_WORDS_FILE="+s.cfg.WordsFile,
		"CHIBI_LOG_LEVEL="+slogLevelName(s.cfg.LogLevel),
		"GOMEMLIMIT=16MiB",
		"GOGC=50",
	)
	if len(s.cfg.testEnv) > 0 {
		env = append(env, s.cfg.testEnv...)
	}
	return env
}

func (s *ChibiSupervisor) buildCommand(ctx context.Context, args []string) *exec.Cmd {
	return s.buildCommandWithEnv(ctx, args, s.BuildChildEnv())
}

var _ ProcessMetricsSource = (*ChibiSupervisor)(nil)
