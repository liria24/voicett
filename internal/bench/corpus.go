package bench

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// SuiteReport is the top-level machine-readable JSON document emitted by voicett-bench.
type SuiteReport struct {
	SchemaVersion int              `json:"schema_version"`
	GeneratedAt   string           `json:"generated_at_utc"`
	Label         string           `json:"label,omitempty"`
	GitCommit     string           `json:"git_commit,omitempty"`
	Environment   string           `json:"environment,omitempty"`
	Host          HostInfo         `json:"host"`
	RunCost       *RunCostSummary  `json:"run_cost,omitempty"`
	Scenarios     []ScenarioResult `json:"scenarios"`
}

// ScenarioResult holds the metrics for one top-level benchmark scenario.
type ScenarioResult struct {
	Name      string          `json:"name"`
	Skipped   bool            `json:"skipped,omitempty"`
	SkipNote  string          `json:"skip_note,omitempty"`
	Params    map[string]any  `json:"params,omitempty"`
	Summary   ResourceSummary `json:"resources"`
	Metrics   map[string]any  `json:"metrics,omitempty"`
	Subcases  []SubcaseResult `json:"subcases,omitempty"`
	LatencyMs *LatencySummary `json:"latency_ms,omitempty"`
	TTFBMs    *LatencySummary `json:"ttfb_ms,omitempty"`
	JitterMs  *LatencySummary `json:"jitter_ms,omitempty"`
	Errors    int             `json:"errors"`
}

// SubcaseResult holds metrics for a parameterized sub-benchmark (e.g. voicevox_c2).
type SubcaseResult struct {
	Name      string          `json:"name"`
	Skipped   bool            `json:"skipped,omitempty"`
	SkipNote  string          `json:"skip_note,omitempty"`
	Params    map[string]any  `json:"params,omitempty"`
	Summary   ResourceSummary `json:"resources"`
	Metrics   map[string]any  `json:"metrics,omitempty"`
	LatencyMs *LatencySummary `json:"latency_ms,omitempty"`
	TTFBMs    *LatencySummary `json:"ttfb_ms,omitempty"`
	JitterMs  *LatencySummary `json:"jitter_ms,omitempty"`
	Errors    int             `json:"errors"`
}

// Options controls benchmark execution parameters.
type Options struct {
	DataDir                     string
	Duration                    time.Duration
	SampleInterval              time.Duration
	VoicevoxThreads             int
	VoicevoxThreadsSet          bool
	VoicevoxMaxRSSMB            int
	VoicevoxMaxWorkers          int
	VoicevoxConcurrentSessions  bool
	VoicevoxConcurrentPerWorker int
	VoicevoxORTOptLevel         int
	VoicevoxVVMTier             string
	VoicevoxLazyCacheDir        string
	SingleEngineMode            bool
	TTSIterations               int
	Concurrencies               []int
	VoiceVCs                    []int
	StoreGuilds                 int
	StoreUsers                  int
	MixedVCs                    int
	MixedDutyCycle              float64
	MixedGatewayEventsSec       int
	SkipVoicevox                bool
	SkipChibi                   bool
	SkipOpenJTalk               bool
	Verbose                     bool
}

// DefaultOptions returns fast, reproducible defaults tailored for Railway staging/voicett-bench runs.
func DefaultOptions() Options {
	concurrent := envBoolOr("VOICEVOX_CONCURRENT_SESSIONS", true)
	defThreads := speech.DefaultVoicevoxThreads
	defWorkers := speech.DefaultVoicevoxMaxWorkers
	defPerWorker := speech.DefaultVoicevoxConcurrentPerWorker
	if !concurrent {
		defThreads = speech.DefaultVoicevoxLegacyThreads
		defWorkers = 2
		defPerWorker = 1
	}
	_, threadsSet := os.LookupEnv("VOICEVOX_THREADS")
	return Options{
		DataDir:                     filepath.Join(os.TempDir(), "voicett-bench"),
		Duration:                    10 * time.Second,
		SampleInterval:              time.Second,
		VoicevoxThreads:             envIntOr("VOICEVOX_THREADS", defThreads),
		VoicevoxThreadsSet:          threadsSet && strings.TrimSpace(os.Getenv("VOICEVOX_THREADS")) != "",
		VoicevoxMaxRSSMB:            envIntOr("VOICEVOX_MAX_RSS_MB", speech.DefaultVoicevoxMaxRSSMB),
		VoicevoxMaxWorkers:          envIntOr("VOICEVOX_MAX_WORKERS", defWorkers),
		VoicevoxConcurrentSessions:  concurrent,
		VoicevoxConcurrentPerWorker: envIntOr("VOICEVOX_CONCURRENT_PER_WORKER", defPerWorker),
		VoicevoxORTOptLevel:         envIntOr("VOICEVOX_ORT_OPT_LEVEL", speech.DefaultVoicevoxORTOptLevel),
		VoicevoxVVMTier:             cmp.Or(strings.TrimSpace(os.Getenv("VOICEVOX_VVM_TIER")), speech.DefaultVoicevoxVVMTier),
		SingleEngineMode:            false,
		TTSIterations:               6,
		Concurrencies:               []int{1, 2},
		VoiceVCs:                    []int{10, 50},
		StoreGuilds:                 250,
		StoreUsers:                  1000,
		MixedVCs:                    20,
		MixedDutyCycle:              0.20,
		MixedGatewayEventsSec:       500,
	}
}

func envBoolOr(key string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func envIntOr(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// JapaneseCorpus contains deterministic short, medium, and long Japanese chat utterances
// representative of real Discord TTS workloads (10 to 85 runes).
var JapaneseCorpus = []string{
	"おはようございます",
	"了解しました",
	"ちょっと待ってね",
	"ナイスプレイです",
	"今すぐ向かいます",
	"お疲れ様でした",
	"それめっちゃ面白いですね",
	"マイクの音量は大丈夫ですか",
	"次の試合はどのマップにしますか",
	"少しだけ席を外します、五分ほどで戻ります",
	"今日の夜九時からみんなで集合する予定だったよね",
	"画面共有を始めたので、見えているか教えてください",
	"アップデートの内容を確認したら、かなりバランスが変わっていました",
	"音声キャッシュが効いていると、短い相槌はかなり高速に再生されるはずです",
	"右側から足音が聞こえたので、一度建物の中に退避して体勢を立て直しましょう",
	"このサーバーの辞書設定を使うと、略語や英単語も自然な日本語で読み上げてくれます",
	"もし読み上げが長すぎるときは、スキップコマンドを使うと途中で止めることができますよ",
	"配信を見ながら雑談しているときは、再生速度を少し速めにすると会話のテンポが良くなります",
	"さっきの場面はタイミングが完璧でしたね、最後の一撃が決まった瞬間は本当に気持ちよかったです",
	"週末に新しいゲームを試してみたいのですが、おすすめのタイトルがあればチャットに貼ってください",
	"現在の設定では、複数人が同時に発言しても順番にキューへ積まれて途切れずに読み上げられる仕組みになっています",
	"サーバー全体の負荷が高くなっても音声が途切れないように、ストリーミング合成と事前バッファリングを組み合わせて最適化しています",
	"本日は晴れ時々曇り、降水確率は二割ほどで過ごしやすい一日になりそうですが、夕方からは少し冷え込む見込みです",
	"長めの文章を読み上げるときは、句読点や文節の区切りで自然に分割して次のチャンクを先読み合成することで待機時間を減らします",
}

func newBenchLogger(verbose bool) *slog.Logger {
	if !verbose {
		return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

type benchRuntime struct {
	bot         *bot.Bot
	store       *store.Store
	dataDir     string
	voicevoxBin string
	cleanup     func()
}

func openBenchRuntime(ctx context.Context, baseDir, name string, opts Options, maxConc int) (*benchRuntime, error) {
	if maxConc < 1 {
		maxConc = 1
	}
	if maxConc > 8 {
		maxConc = 8
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir bench base dir: %w", err)
	}
	dir, err := os.MkdirTemp(baseDir, "run-"+name+"-")
	if err != nil {
		return nil, fmt.Errorf("mkdtemp bench dir: %w", err)
	}
	// Match production 0755 traverse permissions so unprivileged child workers can traverse when UID=0.
	_ = os.Chmod(dir, 0o755)

	st, err := store.Open(ctx, dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("open bench store: %w", err)
	}

	logger := newBenchLogger(opts.Verbose)
	vvLazyDir := strings.TrimSpace(opts.VoicevoxLazyCacheDir)
	if vvLazyDir == "" {
		vvLazyDir = strings.TrimSpace(os.Getenv("VOICEVOX_LAZY_CACHE_DIR"))
	}
	if vvLazyDir == "" {
		vvLazyDir = filepath.Join(dir, "voicevox", "models")
	}
	vvBin := cmp.Or(strings.TrimSpace(os.Getenv("VOICEVOX_BIN")), speech.DefaultVoicevoxBin)
	vvConcurrent := opts.VoicevoxConcurrentSessions
	vvWorkers := opts.VoicevoxMaxWorkers
	vvPerWorker := opts.VoicevoxConcurrentPerWorker
	if vvConcurrent {
		if vvWorkers <= 0 {
			vvWorkers = speech.DefaultVoicevoxMaxWorkers
		}
		vvWorkers = min(vvWorkers, speech.MaxVoicevoxWorkers)
		if vvPerWorker <= 0 {
			vvPerWorker = speech.DefaultVoicevoxConcurrentPerWorker
		}
		vvPerWorker = min(max(vvPerWorker, min(maxConc, speech.MaxVoicevoxConcurrentPerWorker)), speech.MaxVoicevoxConcurrentPerWorker)
	} else {
		if vvWorkers <= 0 {
			vvWorkers = 2
		}
		vvWorkers = min(max(vvWorkers, min(maxConc, speech.MaxVoicevoxWorkers)), speech.MaxVoicevoxWorkers)
		vvPerWorker = 1
	}

	bcfg := bot.Config{
		Token:                "",
		DataDir:              dir,
		PublicBaseURL:        "https://bench.local",
		DisableJoinPrewarm:   true,
		DisableTypingPrewarm: true,
		Voicevox: bot.VoicevoxConfig{
			Mode:                speech.VoicevoxModeEmbedded,
			Bin:                 vvBin,
			ModelsDir:           cmp.Or(strings.TrimSpace(os.Getenv("VOICEVOX_MODELS_DIR")), speech.DefaultVoicevoxModelsDir),
			VVMTier:             opts.VoicevoxVVMTier,
			VVMTierSet:          true,
			LazyCacheDir:        vvLazyDir,
			MaxRSSMB:            opts.VoicevoxMaxRSSMB,
			Threads:             opts.VoicevoxThreads,
			ThreadsSet:          opts.VoicevoxThreadsSet,
			MaxConcurrency:      min(maxConc, speech.MaxVoicevoxConcurrency),
			MaxWorkers:          vvWorkers,
			ConcurrentSessions:  &vvConcurrent,
			ConcurrentPerWorker: vvPerWorker,
			ORTOptLevel:         opts.VoicevoxORTOptLevel,
			IdleTTL:             60 * time.Second,
			StopGrace:           2 * time.Second,
		},
		OpenJTalk: bot.OpenJTalkConfig{
			Bin:            cmp.Or(strings.TrimSpace(os.Getenv("OPEN_JTALK_BIN")), "open_jtalk"),
			WorkerBin:      cmp.Or(strings.TrimSpace(os.Getenv("OPEN_JTALK_WORKER_BIN")), speech.DefaultOpenJTalkWorkerBin),
			DicDir:         cmp.Or(strings.TrimSpace(os.Getenv("OPEN_JTALK_DIC_DIR")), speech.DefaultOpenJTalkDicDir),
			VoiceDir:       cmp.Or(strings.TrimSpace(os.Getenv("OPEN_JTALK_VOICE_DIR")), speech.DefaultOpenJTalkVoiceDir),
			MaxConcurrency: min(maxConc, 4),
			IdleTTL:        60 * time.Second,
			StopGrace:      2 * time.Second,
		},
		Chibi: bot.ChibiConfig{
			ModelsDir:      cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_MODELS_DIR")), speech.DefaultChibiModelsDir),
			WorkerBin:      cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_WORKER_BIN")), speech.DefaultChibiWorkerBin),
			IdleTTL:        60 * time.Second,
			StopGrace:      2 * time.Second,
			MaxConcurrency: min(maxConc, 4),
		},
		Residency: bot.ResidencyConfig{
			SingleEngineMode: opts.SingleEngineMode,
		},
		LogLevel: slog.LevelError,
	}

	b := bot.NewBot(bcfg, st, nil, logger)
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		sCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = b.Shutdown(sCtx)
		cancel()
		cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = st.Close(cCtx)
		cCancel()
		_ = os.RemoveAll(dir)
	}
	return &benchRuntime{
		bot:         b,
		store:       st,
		dataDir:     dir,
		voicevoxBin: vvBin,
		cleanup:     cleanup,
	}, nil
}

type noopVoiceConn struct {
	voice.Conn
}

func (noopVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error { return nil }
func (noopVoiceConn) Close(_ context.Context)                                 {}
func (noopVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider)          {}
func (noopVoiceConn) Gateway() voice.Gateway                                  { return nil }
func (noopVoiceConn) UDP() voice.UDPConn                                      { return nil }

type noopVoiceMgr struct{}

func (noopVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return noopVoiceConn{} }
func (noopVoiceMgr) GetConn(_ snowflake.ID) voice.Conn    { return noopVoiceConn{} }
func (noopVoiceMgr) RemoveConn(_ snowflake.ID)            {}
func (noopVoiceMgr) Close(_ context.Context)              {}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func elapsedMs(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000.0
}

func (rt *benchRuntime) hasEngine(provider string) (bool, string) {
	switch provider {
	case speech.ProviderVoicevox:
		if rt.bot.VoicevoxSupervisor() == nil || !fileExists(rt.voicevoxBin) {
			return false, "voicevox-go binary not found"
		}
	case speech.ProviderChibi:
		if !rt.bot.Chibi().UsingWorker() {
			return false, "chibi-worker binary not found"
		}
	case speech.ProviderOpenJTalk:
		if !rt.bot.OpenJTalk().UsingWorker() {
			return false, "ojt-worker binary not found"
		}
	}
	return true, ""
}

func (rt *benchRuntime) joinStubVCs(ctx context.Context, count int, baseGuildID, baseChanID, baseTextID uint64) func() {
	rt.bot.Pipeline().SetVoiceManager(noopVoiceMgr{}, snowflake.ID(1))
	for i := range count {
		ready := make(chan error, 1)
		if err := rt.bot.Pipeline().Join(
			ctx,
			snowflake.ID(baseGuildID+uint64(i)),
			snowflake.ID(baseChanID+uint64(i)),
			snowflake.ID(baseTextID+uint64(i)),
			map[snowflake.ID]struct{}{snowflake.ID(42): {}},
			func(e error) { ready <- e },
		); err == nil {
			<-ready
		}
	}
	return func() {
		for i := range count {
			rt.bot.Pipeline().Leave(ctx, snowflake.ID(baseGuildID+uint64(i)))
		}
	}
}

func (rt *benchRuntime) stopAllWorkers(ctx context.Context) {
	sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if rt.bot.Chibi() != nil {
		rt.bot.Chibi().UnloadNow()
	}
	if rt.bot.OpenJTalk() != nil {
		if sup := rt.bot.OpenJTalk().Supervisor(); sup != nil {
			_ = sup.TryStopIfRunning(sCtx)
		}
	}
	if pool := rt.bot.VoicevoxPool(); pool != nil {
		_ = pool.TryStopAllIfRunning(sCtx)
	} else if sup := rt.bot.VoicevoxSupervisor(); sup != nil {
		_ = sup.TryStopIfRunning(sCtx)
	}
}

func capturePostExitSample() ResourceSample {
	runtime.GC()
	debug.FreeOSMemory()
	return captureSample(0)
}

func mergePostExitMetrics(dst map[string]any, post ResourceSample, includeProcess bool) {
	dst["post_exit_cgroup_mem_mib"] = round3(bytesToMiB(post.CgroupMemCurrentBytes))
	dst["post_exit_cgroup_file_mib"] = round3(bytesToMiB(post.CgroupFileBytes))
	if includeProcess {
		dst["post_exit_parent_pss_mib"] = round3(post.Parent.PSSMiB)
		dst["post_exit_children_running"] = len(post.Children)
	}
}

// CleanScratchDir removes leftover voicett-bench scratch entries (run-*) from a dedicated
// scratch directory. It refuses root or direct /data paths as a safety guard.
func CleanScratchDir(baseDir string) error {
	clean := filepath.Clean(strings.TrimSpace(baseDir))
	if clean == "" || clean == "." || clean == "/" || clean == "/data" {
		return fmt.Errorf("refusing to clean unsafe scratch dir %q", baseDir)
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "run-") {
			if rmErr := os.RemoveAll(filepath.Join(clean, name)); rmErr != nil {
				return rmErr
			}
		}
	}
	return nil
}

// DirSizeBytes returns the total size in bytes of all regular files under dir (0 if missing).
func DirSizeBytes(dir string) int64 {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(clean, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if fi, statErr := d.Info(); statErr == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func metricFloat(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint64:
		return float64(v), true
	default:
		return 0, false
	}
}
