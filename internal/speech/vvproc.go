package speech

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/pagecache"
)

const (
	VoicevoxModeEmbedded = "embedded"
	VoicevoxModeRemote   = "remote"

	DefaultVoicevoxBin                 = "/usr/local/bin/voicevox-go"
	DefaultVoicevoxModelsDir           = "/var/lib/voicevox/models"
	DefaultVoicevoxVVMTier             = "commercial"
	DefaultVoicevoxIdleTTL             = 15 * time.Second
	DefaultVoicevoxBaseIdleTTL         = 120 * time.Second
	DefaultVoicevoxBurstIdleTTL        = 60 * time.Second
	DefaultVoicevoxMinDwellTTL         = 15 * time.Second
	DefaultVoicevoxUnclaimedPrewarmTTL = 15 * time.Second
	DefaultVoicevoxStopGrace           = 3 * time.Second
	DefaultVoicevoxLazyCacheMaxMB      = 1200
	DefaultVoicevoxMaxRSSMB            = 1024
	DefaultVoicevoxThreads             = 4
	DefaultVoicevoxLegacyThreads       = 6
	MaxVoicevoxThreads                 = 8
	DefaultVoicevoxMaxConcurrency      = 4
	MaxVoicevoxConcurrency             = 8
	DefaultVoicevoxMaxWorkers          = 1
	MaxVoicevoxWorkers                 = 4
	DefaultVoicevoxConcurrentPerWorker = 4
	MaxVoicevoxConcurrentPerWorker     = 8
	DefaultVoicevoxORTOptLevel         = 3
	DefaultVoicevoxMaxSlots            = 5
	DefaultEmbeddedHTTPTimeout         = 70 * time.Second

	defaultDumpSpeakersMaxBytes = 4 * 1024 * 1024
)

// VoicevoxSupervisorConfig configures the embedded on-demand voicevox-go UNIX-socket subprocess.
type VoicevoxSupervisorConfig struct {
	BinaryPath           string
	SocketPath           string
	ModelsDir            string
	OpenJTalkDicDir      string
	VVMTier              string
	VVMTierSet           bool
	LazyCacheDir         string
	TmpDir               string
	LazyCacheMaxMB       int
	MaxRSSMB             int
	Threads              int
	ThreadsSet           bool
	ConcurrentSessions   *bool
	ConcurrentPerWorker  int
	ORTOptLevel          int
	VVMBaseURL           string
	IdleTTL              time.Duration
	StopGrace            time.Duration
	LogLevel             slog.Level
	StartupTimeout       time.Duration
	HealthPollInterval   time.Duration
	InitialCrashBackoff  time.Duration
	MaxCrashBackoff      time.Duration
	KillGrace            time.Duration
	OnExit               func()
	OnReady              func(ctx context.Context)
	SharedPageCacheGuard func() bool

	// Unexported test hooks (never set in production).
	euidFn              func() int
	testArgs            []string
	testEnv             []string
	skipJemallocPreload bool
}

func (c VoicevoxSupervisorConfig) concurrentSessionsEnabled() bool {
	return c.ConcurrentSessions == nil || *c.ConcurrentSessions
}

func (c VoicevoxSupervisorConfig) resolvedConcurrentPerWorker() int {
	if !c.concurrentSessionsEnabled() {
		return 1
	}
	if c.ConcurrentPerWorker >= 1 && c.ConcurrentPerWorker <= MaxVoicevoxConcurrentPerWorker {
		return c.ConcurrentPerWorker
	}
	return DefaultVoicevoxConcurrentPerWorker
}

func (c VoicevoxSupervisorConfig) resolvedORTOptLevel() int {
	if c.ORTOptLevel >= 1 && c.ORTOptLevel <= 3 {
		return c.ORTOptLevel
	}
	return DefaultVoicevoxORTOptLevel
}

func (c VoicevoxSupervisorConfig) defaultThreads() int {
	if c.concurrentSessionsEnabled() {
		return DefaultVoicevoxThreads
	}
	return DefaultVoicevoxLegacyThreads
}

// VoicevoxSupervisor manages an on-demand local voicevox-go child process over a UNIX domain socket.
// Process memory drops strictly to 0 MB whenever stopped.
type VoicevoxSupervisor struct {
	udsProcessSupervisor
	cfg VoicevoxSupervisorConfig
}

func (s *VoicevoxSupervisor) evictPostExitPageCache() {
	if s.cfg.SharedPageCacheGuard != nil && s.cfg.SharedPageCacheGuard() {
		LogCgroupMemoryDiagnostic(s.logger, "voicevox_burst_worker_exited")
		return
	}
	pagecache.EvictFile(s.cfg.BinaryPath, false)
	pagecache.EvictGlob(
		"/usr/local/lib/libvoicevox_core.so*",
		"/usr/local/lib/libvoicevox_onnxruntime.so*",
	)
	pagecache.EvictDir(s.cfg.ModelsDir, []string{".vvm"}, false)
	// syncFirst=true provides defense-in-depth so freshly downloaded lazy VVMs on OverlayFS
	// are flushed before POSIX_FADV_DONTNEED even against older voicevox-go releases (<= 0.6.0).
	pagecache.EvictDir(s.ResolvedCacheDir(), []string{".vvm"}, true)
	evictOpenJTalkDictIfPeerStopped(s.cfg.OpenJTalkDicDir, s.peerState)
	LogCgroupMemoryDiagnostic(s.logger, "voicevox_worker_exited")
}

type vvStatusTelemetry struct {
	RSSMB       float64 `json:"rss_mb"`
	LoadedSlots int     `json:"loaded_slots"`
	Evictions   uint64  `json:"evictions"`
}

// NewVoicevoxSupervisor creates a supervisor wired to an HTTP client dialing over the configured UNIX socket.
func NewVoicevoxSupervisor(cfg VoicevoxSupervisorConfig, logger *slog.Logger) *VoicevoxSupervisor {
	cfg.BinaryPath = cmp.Or(strings.TrimSpace(cfg.BinaryPath), DefaultVoicevoxBin)
	cfg.ModelsDir = cmp.Or(strings.TrimSpace(cfg.ModelsDir), DefaultVoicevoxModelsDir)
	cfg.OpenJTalkDicDir = cmp.Or(strings.TrimSpace(cfg.OpenJTalkDicDir), DefaultOpenJTalkDicDir)
	if cfg.LazyCacheMaxMB <= 0 {
		cfg.LazyCacheMaxMB = DefaultVoicevoxLazyCacheMaxMB
	}
	if cfg.MaxRSSMB <= 0 {
		cfg.MaxRSSMB = DefaultVoicevoxMaxRSSMB
	}
	defThreads := cfg.defaultThreads()
	if cfg.Threads < 1 || cfg.Threads > MaxVoicevoxThreads {
		cfg.Threads = defThreads
	}
	if !cfg.ThreadsSet && cfg.Threads == defThreads {
		if limit, ok := detectCgroupCPULimit(); ok && limit < cfg.Threads {
			cfg.Threads = limit
		}
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultVoicevoxIdleTTL
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = DefaultVoicevoxStopGrace
	}
	if cfg.euidFn == nil {
		cfg.euidFn = currentEUID
	}

	s := &VoicevoxSupervisor{cfg: cfg}
	s.init(udsProcessSpec{
		componentName:       "voicevox-supervisor",
		binaryName:          "voicevox-go",
		binaryPath:          cfg.BinaryPath,
		socketPath:          cfg.SocketPath,
		defaultSockDir:      "voicevox",
		defaultSockFile:     "voicevox.sock",
		cacheDirFn:          s.ResolvedCacheDir,
		tmpDirFn:            s.ResolvedTmpDir,
		stopGrace:           cfg.StopGrace,
		startupTimeout:      cfg.StartupTimeout,
		healthPollInterval:  cfg.HealthPollInterval,
		initialCrashBackoff: cfg.InitialCrashBackoff,
		maxCrashBackoff:     cfg.MaxCrashBackoff,
		killGrace:           cfg.KillGrace,
		maxIdleConns:        16,
		maxIdleConnsPerHost: 8,
		httpTimeout:         DefaultEmbeddedHTTPTimeout,
		euidFn:              cfg.euidFn,
		testArgs:            cfg.testArgs,
		buildEnv:            func() []string { return s.BuildChildEnv(false) },
		beforeStopped:       s.evictPostExitPageCache,
		onReadyFn:           func() func(context.Context) { return s.cfg.OnReady },
		onExitFn:            func() func() { return s.cfg.OnExit },
	}, logger)
	return s
}

// ResolvedCacheDir returns the lazy VVM cache directory for the current effective UID.
func (s *VoicevoxSupervisor) ResolvedCacheDir() string {
	if p := strings.TrimSpace(s.cfg.LazyCacheDir); p != "" {
		return p
	}
	euid := s.cfg.euidFn()
	if euid == 0 {
		return "/var/cache/voicevox/models"
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("bots-voicevox-%d", euid), "cache", "models")
}

// ResolvedTmpDir returns an ephemeral temporary directory decoupled from persistent LazyCacheDir
// so child process temp files never land on the persistent /data volume.
func (s *VoicevoxSupervisor) ResolvedTmpDir() string {
	if p := strings.TrimSpace(s.cfg.TmpDir); p != "" {
		return p
	}
	euid := s.cfg.euidFn()
	if euid == 0 {
		return "/var/cache/voicevox/tmp"
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("bots-voicevox-%d", euid), "tmp")
}

// ResolvedVVMTier returns the normalized VV_LAZY_VVM_TIER passed to voicevox-go.
func (s *VoicevoxSupervisor) ResolvedVVMTier() string {
	if !s.cfg.VVMTierSet && strings.TrimSpace(s.cfg.VVMTier) == "" {
		return DefaultVoicevoxVVMTier
	}
	tier := strings.ToLower(strings.TrimSpace(s.cfg.VVMTier))
	if tier == "none" {
		return ""
	}
	return tier
}

// BuildChildEnv constructs a strict allowlist environment slice from scratch (never inheriting os.Environ()).
func (s *VoicevoxSupervisor) BuildChildEnv(forDumpSpeakers bool) []string {
	cacheDir := s.ResolvedCacheDir()
	extra := make([]string, 0, 36)
	extra = append(extra,
		"VV_MODELS_DIR="+s.cfg.ModelsDir,
		"VV_LAZY_VVM_TIER="+s.ResolvedVVMTier(),
		"VV_LOG_LEVEL="+slogLevelName(s.cfg.LogLevel),
	)
	opts := workerEnvOptions{
		tmpDir:       s.ResolvedTmpDir(),
		skipJemalloc: true,
		testEnv:      s.cfg.testEnv,
	}
	if !forDumpSpeakers {
		concurrent := s.cfg.concurrentSessionsEnabled()
		perWorker := s.cfg.resolvedConcurrentPerWorker()
		ortOptLevel := s.cfg.resolvedORTOptLevel()

		opts.skipJemalloc = s.cfg.skipJemallocPreload
		opts.jemallocArenas = 2
		if concurrent {
			// c=4 in-process concurrent PCM/Opus buffers require 96 MiB to avoid Go GC thrashing (C1).
			opts.goMemLimit = "96MiB"
		} else {
			opts.goMemLimit = "32MiB"
		}
		opts.goGC = "50"

		threads := s.cfg.Threads
		if threads < 1 || threads > MaxVoicevoxThreads {
			threads = s.cfg.defaultThreads()
		}
		globalThreads := threads
		if threads == 1 || (concurrent && s.cfg.ThreadsSet && threads <= 2) {
			// Explicit low per-session intra-op overrides (e.g. VOICEVOX_THREADS=1 or 2 for dedicated
			// livestream-only cost profiles) disable the global pool so each concurrent call uses exact
			// per-session intra-op threads. Default shared-weight mode uses a 4-thread shared global pool
			// (VV_CORE_GLOBAL_THREADS=4) so c=1 streaming maintains RTF < 0.6 with 0 underruns while c=4
			// shares the same 4 threads without 4x4 thread oversubscription.
			globalThreads = 0
		}
		extra = append(extra,
			"VV_UNIX_SOCKET="+s.ResolvedSocketPath(),
			"VV_UNIX_SOCKET_MODE="+s.ResolvedSocketMode(),
			"VV_WATCH_STDIN=true",
			"VV_IDLE_EXIT_TTL="+s.cfg.IdleTTL.String(),
			"VV_OPEN_JTALK_DIC_DIR="+s.cfg.OpenJTalkDicDir,
			"VV_LAZY_CACHE_DIR="+cacheDir,
			"VV_LAZY_CACHE_MAX_MB="+strconv.Itoa(s.cfg.LazyCacheMaxMB),
			"VV_ACQUIRE_WAIT_TIMEOUT=6s",
			"VV_CPU_NUM_THREADS="+strconv.Itoa(threads),
			"VV_BASE_SLOTS=1",
			"VV_MAX_SLOTS="+strconv.Itoa(DefaultVoicevoxMaxSlots),
			"VV_BASE_IDLE_TTL="+DefaultVoicevoxBaseIdleTTL.String(),
			"VV_BURST_IDLE_TTL="+DefaultVoicevoxBurstIdleTTL.String(),
			"VV_MIN_DWELL_TTL="+DefaultVoicevoxMinDwellTTL.String(),
			"VV_UNCLAIMED_PREWARM_TTL="+DefaultVoicevoxUnclaimedPrewarmTTL.String(),
			"VV_MAX_RSS_MB="+strconv.Itoa(s.cfg.MaxRSSMB),
			"VV_MAX_CONCURRENT_SYNTH="+strconv.Itoa(perWorker),
			"VV_SYNTH_CONCURRENCY_PER_VVM="+strconv.Itoa(perWorker),
			"VV_CORE_CONCURRENT_SESSIONS="+strconv.FormatBool(concurrent),
			"VV_CORE_ORT_ARENA=shared",
			"VV_CORE_ARENA_SHRINK=true",
			"VV_CORE_ORT_OPT_LEVEL="+strconv.Itoa(ortOptLevel),
			"VV_CORE_GLOBAL_THREADS="+strconv.Itoa(globalThreads),
			"VV_CORE_TALK_ONLY=true",
			"VV_CORE_LAZY_JTALK=true",
			"VV_CORE_PURGE_JTALK_ON_EMPTY=true",
			"VV_CORE_JTALK_MADV_RANDOM=true",
			"VV_CORE_DECODE_CHUNK_FRAMES=250",
			"VV_CORE_PURGE_ALLOCATOR=false",
			"VV_CORE_MMAP_VVM=true",
			"VV_CORE_ORT_MEM_PATTERN=true",
			"VV_CORE_ORT_FLUSH_TO_ZERO=true",
		)
		if baseURL := strings.TrimRight(strings.TrimSpace(s.cfg.VVMBaseURL), "/"); baseURL != "" {
			extra = append(extra, "VV_VVM_BASE_URL="+baseURL)
		}
	}
	opts.extra = extra
	return buildBaseWorkerEnv(opts)
}

// buildCommand prepares an *exec.Cmd with strict allowlist environment and privilege dropping.
func (s *VoicevoxSupervisor) buildCommand(ctx context.Context, args []string, forDumpSpeakers bool) *exec.Cmd {
	return s.buildCommandWithEnv(ctx, args, s.BuildChildEnv(forDumpSpeakers))
}

// RuntimeMetrics reads live RSS and /v1/status metrics only when voicevox-go is already running.
func (s *VoicevoxSupervisor) RuntimeMetrics(ctx context.Context, readRSS func(pid int) (float64, error)) ProcessRuntimeMetrics {
	if s == nil {
		return ProcessRuntimeMetrics{}
	}
	m := s.udsProcessSupervisor.RuntimeMetrics(ctx, readRSS)
	if !m.Running {
		return m
	}

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix/v1/status", nil)
	if err != nil {
		return m
	}
	resp, doErr := s.httpClient.Do(req)
	if doErr != nil {
		return m
	}
	defer drainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return m
	}
	var st vvStatusTelemetry
	if decErr := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&st); decErr != nil {
		return m
	}
	if m.RSSMB <= 0 && st.RSSMB > 0 {
		m.RSSMB = st.RSSMB
	}
	m.LoadedSlots = st.LoadedSlots
	m.Evictions = st.Evictions
	m.HasEvictions = true
	return m
}

// BinaryFingerprint returns "<size>:<mtime_unix>" for the configured voicevox-go binary.
func (s *VoicevoxSupervisor) BinaryFingerprint() (string, error) {
	fi, err := os.Stat(s.cfg.BinaryPath)
	if err != nil {
		return "", fmt.Errorf("stat voicevox binary %s: %w", s.cfg.BinaryPath, err)
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().Unix()), nil
}

// DumpSpeakers runs `voicevox-go --dump-speakers` without loading ONNX Runtime and returns talk styles.
func (s *VoicevoxSupervisor) DumpSpeakers(ctx context.Context) ([]Style, error) {
	sockPath := s.ResolvedSocketPath()
	cacheDir := s.ResolvedCacheDir()
	tmpDir := s.ResolvedTmpDir()
	if err := prepareRuntimeDirs(sockPath, cacheDir, tmpDir, s.shouldDropPrivileges()); err != nil {
		return nil, fmt.Errorf("prepare voicevox runtime dirs: %w", err)
	}

	args := append([]string(nil), s.cfg.testArgs...)
	args = append(args, "--dump-speakers")

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := s.buildCommand(runCtx, args, true)
	stdout := &limitedBuffer{limit: defaultDumpSpeakersMaxBytes}
	stderr := newStderrRingBuffer(stderrRingCapacity)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	// Evict binary/library/model page cache populated during startup --dump-speakers.
	if s.State() == StateStopped {
		pagecache.EvictFile(s.cfg.BinaryPath, false)
		pagecache.EvictGlob("/usr/local/lib/libvoicevox_core.so*", "/usr/local/lib/libvoicevox_onnxruntime.so*")
		pagecache.EvictDir(s.cfg.ModelsDir, []string{".vvm"}, false)
	}
	if runErr != nil {
		tail := strings.TrimSpace(stderr.String())
		if tail != "" {
			return nil, fmt.Errorf("voicevox --dump-speakers failed: %w (stderr: %s)", runErr, tail)
		}
		return nil, fmt.Errorf("voicevox --dump-speakers failed: %w", runErr)
	}
	if stdout.overflow {
		return nil, errors.New("voicevox --dump-speakers output exceeded 4 MiB limit")
	}
	return parseAPISpeakers(bytes.NewReader(stdout.Bytes()))
}

var _ ProcessMetricsSource = (*VoicevoxSupervisor)(nil)
