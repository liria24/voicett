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

func runBench(args []string) error {
	opts := bench.DefaultOptions()
	if envDataDir := strings.TrimSpace(os.Getenv("BENCH_DATA_DIR")); envDataDir != "" {
		opts.DataDir = envDataDir
	}
	if d, err := envDurationOr("BENCH_DURATION", opts.Duration); err != nil {
		return err
	} else {
		opts.Duration = d
	}
	if iters, err := envIntRangeOr("BENCH_TTS_ITERS", opts.TTSIterations, 1, 200); err != nil {
		return err
	} else {
		opts.TTSIterations = iters
	}
	opts.SkipVoicevox = envBoolDefault("BENCH_SKIP_VOICEVOX", opts.SkipVoicevox)
	opts.SkipChibi = envBoolDefault("BENCH_SKIP_CHIBI", opts.SkipChibi)
	opts.SkipOpenJTalk = envBoolDefault("BENCH_SKIP_OPENJTALK", opts.SkipOpenJTalk)
	opts.SingleEngineMode = envBoolDefault("SINGLE_ENGINE_MODE", opts.SingleEngineMode)

	defaultMixedDuration, err := envDurationOr("BENCH_MIXED_DURATION", 0)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("voicett-bench", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		scenarioCSV    string
		concsCSV       string
		voiceVCsCSV    string
		jsonOut        string
		label          string
		ndjson         bool
		mixedDuration  time.Duration
		allowWithToken bool
	)
	fs.StringVar(&scenarioCSV, "scenario", cmp.Or(strings.TrimSpace(os.Getenv("BENCH_SCENARIO")), "all"), "comma-separated scenarios: all, idle, tts, playback, volume, mixed")
	fs.DurationVar(&opts.Duration, "duration", opts.Duration, "per-subcase steady-state measurement duration (e.g. 10s, 30s)")
	fs.DurationVar(&mixedDuration, "mixed-duration", defaultMixedDuration, "optional duration override for mixed scenario (e.g. 2m)")
	fs.DurationVar(&opts.SampleInterval, "sample-interval", opts.SampleInterval, "cgroup/proc sampling interval")
	fs.StringVar(&opts.DataDir, "data-dir", opts.DataDir, "isolated scratch directory (never point directly at production /data)")
	fs.IntVar(&opts.VoicevoxThreads, "vv-threads", opts.VoicevoxThreads, "VOICEVOX CPU thread count")
	fs.IntVar(&opts.VoicevoxMaxRSSMB, "vv-max-rss-mb", opts.VoicevoxMaxRSSMB, "VOICEVOX max RSS MiB budget")
	fs.IntVar(&opts.VoicevoxMaxWorkers, "vv-max-workers", opts.VoicevoxMaxWorkers, "VOICEVOX max worker pool size (1..4)")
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
	fs.StringVar(&jsonOut, "json-out", strings.TrimSpace(os.Getenv("BENCH_JSON_OUT")), "write full JSON report to file path (or '-' for stdout)")
	fs.StringVar(&label, "label", strings.TrimSpace(os.Getenv("BENCH_LABEL")), "optional run label recorded in SuiteReport (e.g. main, feature)")
	fs.BoolVar(&ndjson, "ndjson", envBoolDefault("BENCH_NDJSON", false), "emit compact BENCH_*_JSON lines for lossless Railway log capture")
	fs.BoolVar(&allowWithToken, "allow-with-discord-token", false, "override safety guard refusing to run when DISCORD_TOKEN is set")
	fs.BoolVar(&opts.Verbose, "verbose", false, "enable verbose internal logs on stderr")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	// Production safety guard: refuse accidental execution inside a live bot container.
	if !allowWithToken && strings.TrimSpace(os.Getenv("DISCORD_TOKEN")) != "" {
		return errors.New("refusing to run benchmark while DISCORD_TOKEN is set (use staging/voicett-bench with DISCORD_TOKEN empty, or pass --allow-with-discord-token only if intentional)")
	}
	if cleanDir := filepath.Clean(opts.DataDir); cleanDir == "/data" || cleanDir == "/" {
		return errors.New("refusing to use /data or / directly as --data-dir; use /tmp/voicett-bench or a dedicated subdir like /data/bench-tmp")
	}

	if opts.Concurrencies, err = parseIntCSV(concsCSV, 1, 8); err != nil {
		return fmt.Errorf("--concurrencies: %w", err)
	}
	if opts.VoiceVCs, err = parseIntCSV(voiceVCsCSV, 1, 2000); err != nil {
		return fmt.Errorf("--voice-vcs: %w", err)
	}

	scenarios, err := resolveScenarios(scenarioCSV)
	if err != nil {
		return err
	}

	if err := bench.CleanScratchDir(opts.DataDir); err != nil {
		return fmt.Errorf("clean scratch dir before run: %w", err)
	}
	scratchBefore := bench.DirSizeBytes(opts.DataDir)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runStarted := time.Now().UTC()
	report := bench.SuiteReport{
		SchemaVersion: 1,
		GeneratedAt:   runStarted.Format(time.RFC3339),
		Label:         strings.TrimSpace(label),
		GitCommit:     strings.TrimSpace(os.Getenv("RAILWAY_GIT_COMMIT_SHA")),
		Environment:   strings.TrimSpace(os.Getenv("RAILWAY_ENVIRONMENT_NAME")),
		Host:          bench.CollectHostInfo(),
		Scenarios:     make([]bench.ScenarioResult, 0, len(scenarios)),
	}

	out := os.Stdout
	if jsonOut == "-" {
		out = os.Stderr
	}
	fmt.Fprintf(out, "voicett-bench starting on %s/%s (%d CPUs, cpu=%q, cgroup_v2=%v, GOMEMLIMIT=%d MiB, region=%q, data_dir=%q)\n",
		report.Host.OS, report.Host.Arch, report.Host.NumCPU, report.Host.CPUModel, report.Host.CgroupAvailable,
		report.Host.GoMemLimitBytes/(1024*1024), report.Host.Region, opts.DataDir)
	if ndjson {
		meta := bench.ReportMeta{
			SchemaVersion: report.SchemaVersion,
			GeneratedAt:   report.GeneratedAt,
			Label:         report.Label,
			GitCommit:     report.GitCommit,
			Environment:   report.Environment,
		}
		if b, err := json.Marshal(meta); err == nil {
			fmt.Fprintf(out, "%s%s\n", bench.NDJSONMetaPrefix, b)
		}
		if b, err := json.Marshal(report.Host); err == nil {
			fmt.Fprintf(out, "%s%s\n", bench.NDJSONHostPrefix, b)
		}
	}

	for _, name := range scenarios {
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
			if mixedDuration > 0 {
				mOpts.Duration = mixedDuration
			}
			sc = bench.RunMixed(ctx, mOpts)
		}
		report.Scenarios = append(report.Scenarios, sc)
		printScenarioLine(out, sc)
		if ndjson {
			if b, err := json.Marshal(sc); err == nil {
				fmt.Fprintf(out, "%s%s\n", bench.NDJSONScenarioPrefix, b)
			}
		}
	}

	_ = bench.CleanScratchDir(opts.DataDir)
	scratchAfter := bench.DirSizeBytes(opts.DataDir)
	runEnded := time.Now().UTC()
	runCost := bench.ComputeRunCost(runStarted, runEnded, report.Scenarios, scratchBefore, scratchAfter)
	report.RunCost = &runCost

	fmt.Fprintf(out, "run-cost: window=%s..%s wall=%.1fs vcpu_sec=%.2f mem_gb_sec=%.2f peak_mem=%.1fMiB scratch=%d->%dB est_usd=$%.6f (cpu=$%.6f mem=$%.6f)\n",
		runCost.StartedAtUTC, runCost.EndedAtUTC, runCost.WallDurationSec,
		runCost.TotalVCPUSeconds, runCost.TotalMemGBSeconds, runCost.PeakMemMiB,
		runCost.ScratchDirBytesBefore, runCost.ScratchDirBytesAfter,
		runCost.EstimatedTotalUSD, runCost.EstimatedCPUUSD, runCost.EstimatedMemUSD)
	if ndjson {
		if b, err := json.Marshal(runCost); err == nil {
			fmt.Fprintf(out, "%s%s\n", bench.NDJSONRunCostPrefix, b)
		}
	}

	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	if jsonOut == "-" {
		if _, err := os.Stdout.Write(append(rawJSON, '\n')); err != nil {
			return err
		}
	} else if jsonOut != "" {
		if err := os.MkdirAll(filepath.Dir(jsonOut), 0o755); err != nil {
			return fmt.Errorf("mkdir json-out dir: %w", err)
		}
		if err := os.WriteFile(jsonOut, append(rawJSON, '\n'), 0o644); err != nil {
			return fmt.Errorf("write json-out: %w", err)
		}
		fmt.Fprintf(out, "wrote JSON report to %s\n", jsonOut)
	}
	if ndjson {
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

	baseRaw, err := os.ReadFile(basePath)
	if err != nil {
		return fmt.Errorf("read base %s: %w", basePath, err)
	}
	baseRep, err := bench.ParseSuiteReportOrNDJSON(baseRaw)
	if err != nil {
		return fmt.Errorf("parse base %s: %w", basePath, err)
	}

	headRaw, err := os.ReadFile(headPath)
	if err != nil {
		return fmt.Errorf("read head %s: %w", headPath, err)
	}
	headRep, err := bench.ParseSuiteReportOrNDJSON(headRaw)
	if err != nil {
		return fmt.Errorf("parse head %s: %w", headPath, err)
	}

	cmpRep := bench.CompareReports(baseRep, headRep, thresholdPct)
	if strings.EqualFold(format, "json") {
		enc, err := json.MarshalIndent(cmpRep, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(enc))
		return nil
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
	if strings.TrimSpace(label) != "" {
		rep.Label = strings.TrimSpace(label)
	}

	enc, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	enc = append(enc, '\n')
	if outPath == "-" {
		_, err = os.Stdout.Write(enc)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("mkdir out dir: %w", err)
	}
	return os.WriteFile(outPath, enc, 0o644)
}

func resolveScenarios(csv string) ([]string, error) {
	all := []string{"idle", "tts", "playback", "volume", "mixed"}
	allowed := map[string]bool{
		"idle":     true,
		"tts":      true,
		"playback": true,
		"volume":   true,
		"mixed":    true,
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
			return nil, fmt.Errorf("unknown scenario %q (expected all, idle, tts, playback, volume, mixed)", name)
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
