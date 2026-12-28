package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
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
	if len(os.Args) > 1 && os.Args[1] == "project" {
		if err := runProject(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "voicett-bench project error: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := runBench(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "voicett-bench error: %v\n", err)
		os.Exit(1)
	}
}

func runBench(args []string) error {
	opts := bench.DefaultOptions()
	fs := flag.NewFlagSet("voicett-bench", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		scenarioCSV     string
		concsCSV        string
		gwRatesCSV      string
		voiceVCsCSV     string
		jsonOut         string
		ndjson          bool
		e2eDuration     time.Duration
		allowWithToken  bool
		printProjection bool
	)
	fs.StringVar(&scenarioCSV, "scenario", "all", "comma-separated scenarios: all, idle, tts-matrix, gateway-storm, voice-fanout, store-cache, e2e-mixed, prewarm")
	fs.DurationVar(&opts.Duration, "duration", opts.Duration, "per-subcase steady-state measurement duration (e.g. 15s, 2m)")
	fs.DurationVar(&e2eDuration, "e2e-duration", 0, "optional duration override for e2e-mixed calibration run (e.g. 3m)")
	fs.DurationVar(&opts.SampleInterval, "sample-interval", opts.SampleInterval, "cgroup/proc sampling interval")
	fs.StringVar(&opts.DataDir, "data-dir", opts.DataDir, "isolated scratch directory (never point directly at production /data)")
	fs.IntVar(&opts.VoicevoxThreads, "vv-threads", opts.VoicevoxThreads, "VOICEVOX CPU thread count")
	fs.IntVar(&opts.VoicevoxMaxRSSMB, "vv-max-rss-mb", opts.VoicevoxMaxRSSMB, "VOICEVOX max RSS MiB budget")
	fs.IntVar(&opts.VoicevoxMaxWorkers, "vv-max-workers", opts.VoicevoxMaxWorkers, "VOICEVOX max worker pool size (1..4)")
	fs.StringVar(&opts.VoicevoxVVMTier, "vv-tier", opts.VoicevoxVVMTier, "VOICEVOX VVM tier (commercial, full, none)")
	fs.BoolVar(&opts.SingleEngineMode, "single-engine", opts.SingleEngineMode, "enable SingleEngineMode mutual exclusion")
	fs.IntVar(&opts.TTSIterations, "tts-iters", opts.TTSIterations, "synthesis calls per tts-matrix subcase")
	fs.StringVar(&concsCSV, "concurrencies", "1,2,4", "comma-separated concurrency levels for tts-matrix")
	fs.StringVar(&gwRatesCSV, "gw-rates", "1000,5000,15000", "comma-separated events/sec rates for gateway-storm")
	fs.StringVar(&voiceVCsCSV, "voice-vcs", "10,50,150", "comma-separated speaking VC counts for voice-fanout")
	fs.IntVar(&opts.StoreGuilds, "store-guilds", opts.StoreGuilds, "seeded guild count for store-cache")
	fs.IntVar(&opts.StoreUsers, "store-users", opts.StoreUsers, "seeded user count for store-cache")
	fs.IntVar(&opts.E2EVCs, "e2e-vcs", opts.E2EVCs, "virtual active VC count for e2e-mixed")
	fs.Float64Var(&opts.E2EDutyCycle, "e2e-duty", opts.E2EDutyCycle, "speaking duty cycle (0..1) for e2e-mixed")
	fs.IntVar(&opts.E2EGatewayEventsSec, "e2e-gw-eps", opts.E2EGatewayEventsSec, "background unconnected MESSAGE_CREATE rate for e2e-mixed")
	fs.BoolVar(&opts.SkipVoicevox, "skip-voicevox", false, "skip VOICEVOX cases")
	fs.BoolVar(&opts.SkipChibi, "skip-chibi", false, "skip Chibi-TTS cases")
	fs.BoolVar(&opts.SkipOpenJTalk, "skip-openjtalk", false, "skip Open JTalk cases")
	fs.StringVar(&jsonOut, "json-out", "", "write full JSON report to file path (or '-' for stdout)")
	fs.BoolVar(&ndjson, "ndjson", false, "emit one compact JSON line per scenario/subcase for lossless log capture")
	fs.BoolVar(&printProjection, "project", true, "print empirical cost projection table after benchmark completes")
	fs.BoolVar(&allowWithToken, "allow-with-discord-token", false, "override safety guard refusing to run when DISCORD_TOKEN is set")
	fs.BoolVar(&opts.Verbose, "verbose", false, "enable verbose internal logs on stderr")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	// Production safety guard: refuse accidental execution inside a live production container.
	if !allowWithToken && strings.TrimSpace(os.Getenv("DISCORD_TOKEN")) != "" {
		return errors.New("refusing to run benchmark while DISCORD_TOKEN is set (use an isolated bench environment with DISCORD_TOKEN empty, or pass --allow-with-discord-token only if intentional)")
	}
	if cleanDir := filepath.Clean(opts.DataDir); cleanDir == "/data" {
		return errors.New("refusing to use /data directly as --data-dir; use /tmp/voicett-bench or a dedicated subdir like /data/bench-tmp")
	}

	var err error
	if opts.Concurrencies, err = parseIntCSV(concsCSV, 1, 8); err != nil {
		return fmt.Errorf("--concurrencies: %w", err)
	}
	if opts.GatewayRates, err = parseIntCSV(gwRatesCSV, 10, 200000); err != nil {
		return fmt.Errorf("--gw-rates: %w", err)
	}
	if opts.VoiceVCs, err = parseIntCSV(voiceVCsCSV, 1, 2000); err != nil {
		return fmt.Errorf("--voice-vcs: %w", err)
	}

	scenarios, err := resolveScenarios(scenarioCSV)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	report := bench.SuiteReport{
		SchemaVersion: 1,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Host:          bench.CollectHostInfo(),
		Scenarios:     make([]bench.ScenarioResult, 0, len(scenarios)),
	}

	out := os.Stdout
	if jsonOut == "-" {
		out = os.Stderr
	}
	fmt.Fprintf(out, "voicett-bench starting on %s/%s (%d CPUs, cpu=%q, cgroup_v2=%v, GOMEMLIMIT=%d MiB, region=%q)\n",
		report.Host.OS, report.Host.Arch, report.Host.NumCPU, report.Host.CPUModel, report.Host.CgroupAvailable,
		report.Host.GoMemLimitBytes/(1024*1024), report.Host.Region)
	if ndjson {
		if b, err := json.Marshal(report.Host); err == nil {
			fmt.Fprintf(out, "BENCH_HOST_JSON:%s\n", b)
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
		case "tts-matrix":
			sc = bench.RunTTSMatrix(ctx, opts)
		case "gateway-storm":
			sc = bench.RunGatewayStorm(ctx, opts)
		case "voice-fanout":
			sc = bench.RunVoiceFanout(ctx, opts)
		case "store-cache":
			sc = bench.RunStoreCache(ctx, opts)
		case "e2e-mixed":
			e2eOpts := opts
			if e2eDuration > 0 {
				e2eOpts.Duration = e2eDuration
			}
			sc = bench.RunE2EMixed(ctx, e2eOpts)
		case "prewarm":
			sc = bench.RunPrewarm(ctx, opts)
		}
		report.Scenarios = append(report.Scenarios, sc)
		printScenarioLine(out, sc)
		if ndjson {
			if b, err := json.Marshal(sc); err == nil {
				fmt.Fprintf(out, "BENCH_SCENARIO_JSON:%s\n", b)
			}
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

	if printProjection {
		coeffs := bench.ExtractCoefficients(report, 1.0, 1.0)
		proj := bench.BuildProjections(coeffs)
		fmt.Fprintln(out)
		fmt.Fprint(out, bench.FormatProjectionMarkdown(proj))
		if ndjson {
			if b, err := json.Marshal(proj); err == nil {
				fmt.Fprintf(out, "BENCH_PROJECTION_JSON:%s\n", b)
			}
		}
	}
	return nil
}

func runProject(args []string) error {
	fs := flag.NewFlagSet("voicett-bench project", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		inputPath string
		calibCPU  float64
		calibMem  float64
		format    string
	)
	fs.StringVar(&inputPath, "input", "", "path to SuiteReport JSON generated by voicett-bench")
	fs.Float64Var(&calibCPU, "calib-cpu", 1.0, "Railway metrics / cgroup CPU calibration multiplier")
	fs.Float64Var(&calibMem, "calib-mem", 1.0, "Railway metrics / cgroup memory calibration multiplier")
	fs.StringVar(&format, "format", "md", "output format: md or json")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(inputPath) == "" {
		return errors.New("--input is required")
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", inputPath, err)
	}
	var rep bench.SuiteReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return fmt.Errorf("parse %s: %w", inputPath, err)
	}
	coeffs := bench.ExtractCoefficients(rep, calibCPU, calibMem)
	proj := bench.BuildProjections(coeffs)

	if strings.EqualFold(format, "json") {
		enc, err := json.MarshalIndent(proj, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(enc))
		return nil
	}
	fmt.Print(bench.FormatProjectionMarkdown(proj))
	return nil
}

func resolveScenarios(csv string) ([]string, error) {
	all := []string{"idle", "tts-matrix", "gateway-storm", "voice-fanout", "store-cache", "e2e-mixed", "prewarm"}
	allowed := map[string]bool{
		"idle":          true,
		"tts-matrix":    true,
		"gateway-storm": true,
		"voice-fanout":  true,
		"store-cache":   true,
		"e2e-mixed":     true,
		"prewarm":       true,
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
			return nil, fmt.Errorf("unknown scenario %q", name)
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
		if v, ok := sub.Metrics["throughput_audio_per_sec"]; ok {
			extra += fmt.Sprintf(" aud_x=%v", v)
		}
		if v, ok := sub.Metrics["vcpu_per_10k_events_sec"]; ok {
			extra += fmt.Sprintf(" vcpu/10keps=%v", v)
		}
		if v, ok := sub.Metrics["vcpu_per_100_speaking_vc"]; ok {
			extra += fmt.Sprintf(" vcpu/100vc=%v", v)
		}
		if sub.TTFBMs != nil && sub.TTFBMs.Count > 0 {
			extra += fmt.Sprintf(" ttfb_p50=%.1fms", sub.TTFBMs.P50Ms)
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
