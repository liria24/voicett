package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/liria24/voicett/internal/bench"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "compare":
			if err := runCompare(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "voicett-bench compare error: %v\n", err)
				os.Exit(1)
			}
			return
		case "assemble":
			if err := runAssemble(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "voicett-bench assemble error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}
	if err := runBench(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "voicett-bench error: %v\n", err)
		os.Exit(1)
	}
}

type benchCLIConfig struct {
	opts          bench.Options
	scenarios     []string
	mixedDuration time.Duration
	jsonOut       string
	label         string
	ndjson        bool
}

func parseBenchConfig(args []string) (benchCLIConfig, bool, error) {
	opts := bench.DefaultOptions()
	if envDataDir := strings.TrimSpace(os.Getenv("BENCH_DATA_DIR")); envDataDir != "" {
		opts.DataDir = envDataDir
	}
	var err error
	if opts.Duration, err = envDurationOr("BENCH_DURATION", opts.Duration); err != nil {
		return benchCLIConfig{}, false, err
	}
	if opts.TTSIterations, err = envIntRangeOr("BENCH_TTS_ITERS", opts.TTSIterations, 1, 200); err != nil {
		return benchCLIConfig{}, false, err
	}
	opts.SkipVoicevox = envBoolDefault("BENCH_SKIP_VOICEVOX", opts.SkipVoicevox)
	opts.SkipChibi = envBoolDefault("BENCH_SKIP_CHIBI", opts.SkipChibi)
	opts.SkipOpenJTalk = envBoolDefault("BENCH_SKIP_OPENJTALK", opts.SkipOpenJTalk)
	opts.SingleEngineMode = envBoolDefault("SINGLE_ENGINE_MODE", opts.SingleEngineMode)

	defaultMixedDuration, err := envDurationOr("BENCH_MIXED_DURATION", 0)
	if err != nil {
		return benchCLIConfig{}, false, err
	}

	fs := flag.NewFlagSet("voicett-bench", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		scenarioCSV    string
		concsCSV       string
		voiceVCsCSV    string
		cfg            benchCLIConfig
		allowWithToken bool
	)
	fs.StringVar(&scenarioCSV, "scenario", cmp.Or(strings.TrimSpace(os.Getenv("BENCH_SCENARIO")), "all"), "comma-separated scenarios: all, idle, tts, playback, volume, mixed, livestream")
	fs.DurationVar(&opts.Duration, "duration", opts.Duration, "per-subcase steady-state measurement duration (e.g. 10s, 30s)")
	fs.DurationVar(&cfg.mixedDuration, "mixed-duration", defaultMixedDuration, "optional duration override for mixed scenario (e.g. 2m)")
	fs.DurationVar(&opts.SampleInterval, "sample-interval", opts.SampleInterval, "cgroup/proc sampling interval")
	fs.StringVar(&opts.DataDir, "data-dir", opts.DataDir, "isolated scratch directory (never point directly at production /data)")
	fs.IntVar(&opts.VoicevoxThreads, "vv-threads", opts.VoicevoxThreads, "VOICEVOX CPU thread count")
	fs.IntVar(&opts.VoicevoxMaxRSSMB, "vv-max-rss-mb", opts.VoicevoxMaxRSSMB, "VOICEVOX max RSS MiB budget")
	fs.IntVar(&opts.VoicevoxMaxWorkers, "vv-max-workers", opts.VoicevoxMaxWorkers, "VOICEVOX max worker pool size (1..4)")
	fs.BoolVar(&opts.VoicevoxConcurrentSessions, "vv-concurrent-sessions", opts.VoicevoxConcurrentSessions, "enable single-process shared-weight concurrent VOICEVOX sessions")
	fs.IntVar(&opts.VoicevoxConcurrentPerWorker, "vv-concurrent-per-worker", opts.VoicevoxConcurrentPerWorker, "VOICEVOX concurrent syntheses per worker (1..8)")
	fs.IntVar(&opts.VoicevoxORTOptLevel, "vv-ort-opt-level", opts.VoicevoxORTOptLevel, "VOICEVOX ONNX Runtime graph optimization level (1..3)")
	fs.StringVar(&opts.VoicevoxVVMTier, "vv-tier", opts.VoicevoxVVMTier, "VOICEVOX VVM tier (commercial, full, none)")
	fs.BoolVar(&opts.SingleEngineMode, "single-engine", opts.SingleEngineMode, "enable SingleEngineMode mutual exclusion")
	fs.IntVar(&opts.TTSIterations, "tts-iters", opts.TTSIterations, "synthesis calls per tts subcase")
	fs.StringVar(&concsCSV, "concurrencies", cmp.Or(strings.TrimSpace(os.Getenv("BENCH_CONCURRENCIES")), "1,2"), "comma-separated concurrency levels for tts")
	fs.StringVar(&voiceVCsCSV, "voice-vcs", cmp.Or(strings.TrimSpace(os.Getenv("BENCH_VOICE_VCS")), "10,50"), "comma-separated speaking VC counts for playback fanout")
	fs.IntVar(&opts.StoreGuilds, "store-guilds", opts.StoreGuilds, "seeded guild count for volume scenario")
	fs.IntVar(&opts.StoreUsers, "store-users", opts.StoreUsers, "seeded user count for volume scenario")
	fs.IntVar(&opts.MixedVCs, "mixed-vcs", opts.MixedVCs, "virtual active VC count for mixed scenario")
	fs.Float64Var(&opts.MixedDutyCycle, "mixed-duty", opts.MixedDutyCycle, "speaking duty cycle (0..1) for mixed scenario")
	fs.IntVar(&opts.MixedGatewayEventsSec, "mixed-gw-eps", opts.MixedGatewayEventsSec, "background unconnected MESSAGE_CREATE rate for mixed scenario")
	fs.BoolVar(&opts.SkipVoicevox, "skip-voicevox", opts.SkipVoicevox, "skip VOICEVOX cases")
	fs.BoolVar(&opts.SkipChibi, "skip-chibi", opts.SkipChibi, "skip Chibi-TTS cases")
	fs.BoolVar(&opts.SkipOpenJTalk, "skip-openjtalk", opts.SkipOpenJTalk, "skip Open JTalk cases")
	fs.StringVar(&cfg.jsonOut, "json-out", strings.TrimSpace(os.Getenv("BENCH_JSON_OUT")), "write full JSON report to file path (or '-' for stdout)")
	fs.StringVar(&cfg.label, "label", strings.TrimSpace(os.Getenv("BENCH_LABEL")), "optional run label recorded in SuiteReport (e.g. main, feature)")
	fs.BoolVar(&cfg.ndjson, "ndjson", envBoolDefault("BENCH_NDJSON", false), "emit compact BENCH_*_JSON lines for lossless Railway log capture")
	fs.BoolVar(&allowWithToken, "allow-with-discord-token", false, "override safety guard refusing to run when DISCORD_TOKEN is set")
	fs.BoolVar(&opts.Verbose, "verbose", false, "enable verbose internal logs on stderr")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return benchCLIConfig{}, true, nil
		}
		return benchCLIConfig{}, false, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "vv-threads" {
			opts.VoicevoxThreadsSet = true
		}
	})

	// Production safety guard: refuse accidental execution inside a live bot container.
	if !allowWithToken && strings.TrimSpace(os.Getenv("DISCORD_TOKEN")) != "" {
		return benchCLIConfig{}, false, errors.New("refusing to run benchmark while DISCORD_TOKEN is set (use staging/voicett-bench with DISCORD_TOKEN empty, or pass --allow-with-discord-token only if intentional)")
	}
	if cleanDir := filepath.Clean(opts.DataDir); cleanDir == "/data" || cleanDir == "/" {
		return benchCLIConfig{}, false, errors.New("refusing to use /data or / directly as --data-dir; use /tmp/voicett-bench or a dedicated subdir like /data/bench-tmp")
	}

	if opts.Concurrencies, err = parseIntCSV(concsCSV, 1, 8); err != nil {
		return benchCLIConfig{}, false, fmt.Errorf("--concurrencies: %w", err)
	}
	if opts.VoiceVCs, err = parseIntCSV(voiceVCsCSV, 1, 2000); err != nil {
		return benchCLIConfig{}, false, fmt.Errorf("--voice-vcs: %w", err)
	}
	cfg.scenarios, err = resolveScenarios(scenarioCSV)
	if err != nil {
		return benchCLIConfig{}, false, err
	}
	cfg.opts = opts
	return cfg, false, nil
}

func emitNDJSON(w io.Writer, prefix string, v any) {
	if b, err := json.Marshal(v); err == nil {
		fmt.Fprintf(w, "%s%s\n", prefix, b)
	}
}

func writeJSONOutput(outPath string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	raw = append(raw, '\n')
	if outPath == "-" {
		_, err = os.Stdout.Write(raw)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("mkdir out dir: %w", err)
	}
	if err := os.WriteFile(outPath, raw, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	return nil
}

func loadReportFile(path, label string) (bench.SuiteReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return bench.SuiteReport{}, fmt.Errorf("read %s %s: %w", label, path, err)
	}
	rep, err := bench.ParseSuiteReportOrNDJSON(raw)
	if err != nil {
		return bench.SuiteReport{}, fmt.Errorf("parse %s %s: %w", label, path, err)
	}
	return rep, nil
}

func runBench(args []string) error {
	cfg, helpShown, err := parseBenchConfig(args)
	if err != nil || helpShown {
		return err
	}
	opts := cfg.opts

	if err := bench.CleanScratchDir(opts.DataDir); err != nil {
		return fmt.Errorf("clean scratch dir before run: %w", err)
	}
	scratchBefore := bench.DirSizeBytes(opts.DataDir)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runStarted := time.Now().UTC()
	wholeRunSampler := bench.StartResourceSampler(max(opts.SampleInterval, time.Second))
	report := bench.SuiteReport{
		SchemaVersion: 1,
		GeneratedAt:   runStarted.Format(time.RFC3339),
		Label:         strings.TrimSpace(cfg.label),
		GitCommit:     strings.TrimSpace(os.Getenv("RAILWAY_GIT_COMMIT_SHA")),
		Environment:   strings.TrimSpace(os.Getenv("RAILWAY_ENVIRONMENT_NAME")),
		Host:          bench.CollectHostInfo(),
		Scenarios:     make([]bench.ScenarioResult, 0, len(cfg.scenarios)),
	}

	out := os.Stdout
	if cfg.jsonOut == "-" {
		out = os.Stderr
	}
	fmt.Fprintf(out, "voicett-bench starting on %s/%s (%d CPUs, cpu=%q, cgroup_v2=%v, GOMEMLIMIT=%d MiB, region=%q, data_dir=%q)\n",
		report.Host.OS, report.Host.Arch, report.Host.NumCPU, report.Host.CPUModel, report.Host.CgroupAvailable,
		report.Host.GoMemLimitBytes/(1024*1024), report.Host.Region, opts.DataDir)
	if cfg.ndjson {
		emitNDJSON(out, bench.NDJSONMetaPrefix, bench.ReportMeta{
			SchemaVersion: report.SchemaVersion,
			GeneratedAt:   report.GeneratedAt,
			Label:         report.Label,
			GitCommit:     report.GitCommit,
			Environment:   report.Environment,
		})
		emitNDJSON(out, bench.NDJSONHostPrefix, report.Host)
	}

	for _, name := range cfg.scenarios {
		if ctx.Err() != nil {
			break
		}
		fmt.Fprintf(out, "--> running scenario: %s ...\n", name)
		var sc bench.ScenarioResult
		switch name {
		case "idle":
			sc = bench.RunIdle(ctx, opts)
		case "tts":
			sc = bench.RunTTS(ctx, opts)
		case "playback":
			sc = bench.RunPlayback(ctx, opts)
		case "volume":
			sc = bench.RunVolume(ctx, opts)
		case "mixed":
			mOpts := opts
			if cfg.mixedDuration > 0 {
				mOpts.Duration = cfg.mixedDuration
			}
			sc = bench.RunMixed(ctx, mOpts)
		case "livestream":
			sc = bench.RunLivestream(ctx, opts)
		}
		report.Scenarios = append(report.Scenarios, sc)
		printScenarioLine(out, sc)
		if cfg.ndjson {
			emitNDJSON(out, bench.NDJSONScenarioPrefix, sc)
		}
	}

	_ = bench.CleanScratchDir(opts.DataDir)
	scratchAfter := bench.DirSizeBytes(opts.DataDir)
	wholeRunSummary := wholeRunSampler.Stop()
	runEnded := time.Now().UTC()
	runCost := bench.ComputeRunCostFromSummary(runStarted, runEnded, wholeRunSummary, report.Scenarios, scratchBefore, scratchAfter)
	report.RunCost = &runCost

	fmt.Fprintf(out, "run-cost: window=%s..%s wall=%.1fs vcpu_sec=%.2f mem_gb_sec=%.2f peak_mem=%.1fMiB scratch=%d->%dB est_usd=$%.6f (cpu=$%.6f mem=$%.6f)\n",
		runCost.StartedAtUTC, runCost.EndedAtUTC, runCost.WallDurationSec,
		runCost.TotalVCPUSeconds, runCost.TotalMemGBSeconds, runCost.PeakMemMiB,
		runCost.ScratchDirBytesBefore, runCost.ScratchDirBytesAfter,
		runCost.EstimatedTotalUSD, runCost.EstimatedCPUUSD, runCost.EstimatedMemUSD)
	if cfg.ndjson {
		emitNDJSON(out, bench.NDJSONRunCostPrefix, runCost)
	}

	if cfg.jsonOut != "" {
		if err := writeJSONOutput(cfg.jsonOut, report); err != nil {
			return err
		}
		if cfg.jsonOut != "-" {
			fmt.Fprintf(out, "wrote JSON report to %s\n", cfg.jsonOut)
		}
	}
	if cfg.ndjson {
		fmt.Fprintln(out, bench.NDJSONDoneMarker)
	}
	return nil
}

func runCompare(args []string) error {
	fs := flag.NewFlagSet("voicett-bench compare", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		basePath     string
		headPath     string
		format       string
		thresholdPct float64
	)
	fs.StringVar(&basePath, "base", "", "path to base SuiteReport JSON or NDJSON log (e.g. main)")
	fs.StringVar(&headPath, "head", "", "path to head SuiteReport JSON or NDJSON log (e.g. feature branch)")
	fs.StringVar(&format, "format", "md", "output format: md or json")
	fs.Float64Var(&thresholdPct, "threshold-pct", 10.0, "percentage delta threshold for flagging IMPROVED/REGRESSED")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(basePath) == "" || strings.TrimSpace(headPath) == "" {
		return errors.New("--base and --head are required")
	}

	baseRep, err := loadReportFile(basePath, "base")
	if err != nil {
		return err
	}
	headRep, err := loadReportFile(headPath, "head")
	if err != nil {
		return err
	}

	cmpRep := bench.CompareReports(baseRep, headRep, thresholdPct)
	if strings.EqualFold(format, "json") {
		return writeJSONOutput("-", cmpRep)
	}
	fmt.Print(bench.FormatComparisonMarkdown(cmpRep))
	return nil
}

func runAssemble(args []string) error {
	fs := flag.NewFlagSet("voicett-bench assemble", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		inputPath string
		outPath   string
		label     string
	)
	fs.StringVar(&inputPath, "input", "-", "path to raw NDJSON log file (or '-' for stdin)")
	fs.StringVar(&outPath, "out", "-", "path to write assembled SuiteReport JSON (or '-' for stdout)")
	fs.StringVar(&label, "label", "", "optional label override written into SuiteReport")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	var (
		raw []byte
		err error
	)
	if inputPath == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(inputPath)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", inputPath, err)
	}
	rep, err := bench.ParseSuiteReportOrNDJSON(raw)
	if err != nil {
		return err
	}
	if trimmed := strings.TrimSpace(label); trimmed != "" {
		rep.Label = trimmed
	}
	return writeJSONOutput(outPath, rep)
}

func resolveScenarios(csv string) ([]string, error) {
	all := []string{"idle", "tts", "playback", "volume", "mixed"}
	allowed := map[string]bool{
		"idle":       true,
		"tts":        true,
		"playback":   true,
		"volume":     true,
		"mixed":      true,
		"livestream": true,
	}
	parts := strings.Split(csv, ",")
	var out []string
	seen := make(map[string]bool)
	for _, p := range parts {
		name := strings.ToLower(strings.TrimSpace(p))
		if name == "" {
			continue
		}
		if name == "all" {
			return all, nil
		}
		if !allowed[name] {
			return nil, fmt.Errorf("unknown scenario %q (expected all, idle, tts, playback, volume, mixed, livestream)", name)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return all, nil
	}
	return out, nil
}

func parseIntCSV(csv string, minV, maxV int) ([]int, error) {
	var out []int
	for _, p := range strings.Split(csv, ",") {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		v, err := strconv.Atoi(s)
		if err != nil || v < minV || v > maxV {
			return nil, fmt.Errorf("invalid value %q (expected %d..%d)", s, minV, maxV)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("must specify at least one value")
	}
	return out, nil
}

func envDurationOr(key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" || strings.EqualFold(raw, "default") {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid %s %q", key, raw)
	}
	return d, nil
}

func envIntRangeOr(key string, def, minV, maxV int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minV || v > maxV {
		return 0, fmt.Errorf("invalid %s %q (expected %d..%d)", key, raw, minV, maxV)
	}
	return v, nil
}

func envBoolDefault(key string, def bool) bool {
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

func printScenarioLine(w *os.File, sc bench.ScenarioResult) {
	if sc.Skipped {
		fmt.Fprintf(w, "    [SKIP] %s (%s)\n", sc.Name, sc.SkipNote)
		return
	}
	s := sc.Summary
	fmt.Fprintf(w, "    [DONE] %s: dur=%.1fs avg_vcpu=%.3f peak_vcpu=%.3f avg_mem=%.1fMiB peak_mem=%.1fMiB (anon=%.1f file=%.1f) gc_share=%.1f%% rw_eq=$%.2f/mo errs=%d\n",
		sc.Name, s.DurationSec, s.AvgVCPU, s.PeakVCPU, s.AvgMemMiB, s.PeakMemMiB,
		s.AvgAnonMiB, s.AvgFileMiB, s.GoGCCPUShareOfParent*100, s.RailwayEquivMonthlyUSD, sc.Errors)
	for _, sub := range sc.Subcases {
		if sub.Skipped {
			fmt.Fprintf(w, "      - [SKIP] %s (%s)\n", sub.Name, sub.SkipNote)
			continue
		}
		ss := sub.Summary
		extra := ""
		if v, ok := sub.Metrics["vcpu_sec_per_audio_sec"]; ok {
			extra += fmt.Sprintf(" vcpu/audio=%v", v)
		}
		if v, ok := sub.Metrics["underrun_count"]; ok {
			extra += fmt.Sprintf(" underruns=%v", v)
		}
		if v, ok := sub.Metrics["volume_peak_bytes"]; ok {
			extra += fmt.Sprintf(" vol_pk=%vB", v)
		}
		if sub.TTFBMs != nil && sub.TTFBMs.Count > 0 {
			extra += fmt.Sprintf(" ttfa_p50=%.1fms", sub.TTFBMs.P50Ms)
		}
		if sub.LatencyMs != nil && sub.LatencyMs.Count > 0 {
			extra += fmt.Sprintf(" p50=%.1fms p99=%.1fms", sub.LatencyMs.P50Ms, sub.LatencyMs.P99Ms)
		}
		if sub.JitterMs != nil && sub.JitterMs.Count > 0 {
			extra += fmt.Sprintf(" jitter_p99=%.2fms", sub.JitterMs.P99Ms)
		}
		fmt.Fprintf(w, "      - %s: vcpu=%.3f mem=%.1fMiB(pk=%.1f) gc=%.1f%%%s errs=%d\n",
			sub.Name, ss.AvgVCPU, ss.AvgMemMiB, ss.PeakMemMiB, ss.GoGCCPUShareOfParent*100, extra, sub.Errors)
	}
}
