package bench

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSummarizeLatencies(t *testing.T) {
	got := SummarizeLatencies([]float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100})
	if got.Count != 10 {
		t.Fatalf("count=%d, want 10", got.Count)
	}
	if got.P50Ms != 50 || got.P95Ms != 100 || got.P99Ms != 100 || got.MaxMs != 100 {
		t.Fatalf("unexpected percentiles: %+v", got)
	}
	if got.MeanMs != 55 {
		t.Fatalf("mean=%v, want 55", got.MeanMs)
	}
}

func TestSummarizeSamplesAndRailwayCost(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	samples := []ResourceSample{
		{
			OffsetSec:             0,
			CgroupAvailable:       true,
			CgroupMemCurrentBytes: 512 * 1024 * 1024,
			CgroupAnonBytes:       400 * 1024 * 1024,
			CgroupFileBytes:       100 * 1024 * 1024,
			CgroupCPUUsageUsec:    1_000_000,
			Parent:                ProcessUsage{PID: 1, Comm: "voicett-bench", RSSMiB: 50, PSSMiB: 45, CPUUsec: 500_000},
			GoGCCPUSeconds:        0.10,
			GoGCCycles:            10,
		},
		{
			OffsetSec:             10,
			CgroupAvailable:       true,
			CgroupMemCurrentBytes: 512 * 1024 * 1024,
			CgroupAnonBytes:       400 * 1024 * 1024,
			CgroupFileBytes:       100 * 1024 * 1024,
			CgroupCPUUsageUsec:    11_000_000, // +10s CPU over 10s wall = 1.0 vCPU
			Parent:                ProcessUsage{PID: 1, Comm: "voicett-bench", RSSMiB: 50, PSSMiB: 45, CPUUsec: 2_500_000},
			Children: []ProcessUsage{
				{PID: 2, Comm: "voicevox-go", RSSMiB: 400, PSSMiB: 380, CPUUsec: 8_000_000},
			},
			GoGCCPUSeconds: 0.50, // +0.4s GC CPU over 2.0s parent CPU = 20%
			GoGCCycles:     25,
		},
	}

	sum := SummarizeSamples(t0, t1, samples)
	if sum.AvgVCPU != 1.0 {
		t.Fatalf("AvgVCPU=%v, want 1.0", sum.AvgVCPU)
	}
	if sum.AvgMemMiB != 512.0 {
		t.Fatalf("AvgMemMiB=%v, want 512.0", sum.AvgMemMiB)
	}
	// 1.0 vCPU ($20) + 0.5 GB RAM ($5) = $25/mo
	if sum.RailwayEquivMonthlyUSD != 25.0 {
		t.Fatalf("RailwayEquivMonthlyUSD=%v, want 25.0", sum.RailwayEquivMonthlyUSD)
	}
	if sum.GoGCCPUShareOfParent != 0.2 {
		t.Fatalf("GoGCCPUShareOfParent=%v, want 0.2", sum.GoGCCPUShareOfParent)
	}
	if sum.GoGCCyclesDelta != 15 {
		t.Fatalf("GoGCCyclesDelta=%d, want 15", sum.GoGCCyclesDelta)
	}
	if ch, ok := sum.ChildByComm["voicevox-go"]; !ok || ch.AvgVCPU != 0.8 {
		t.Fatalf("unexpected voicevox-go child summary: %+v", ch)
	}
}

func TestExtractCoefficientsAndProject(t *testing.T) {
	rep := SuiteReport{
		SchemaVersion: 1,
		Scenarios: []ScenarioResult{
			{
				Name:    "idle",
				Summary: ResourceSummary{AvgMemMiB: 40},
			},
			{
				Name: "tts-matrix",
				Subcases: []SubcaseResult{
					{
						Name:    "voicevox_c2",
						Summary: ResourceSummary{PeakMemMiB: 720, ChildByComm: map[string]ChildSummary{"voicevox-go": {PeakPSSMiB: 680}}},
						Metrics: map[string]any{"vcpu_sec_per_audio_sec": 0.62},
					},
					{
						Name:    "chibi_c2",
						Summary: ResourceSummary{ChildByComm: map[string]ChildSummary{"chibi-worker": {PeakPSSMiB: 220}}},
						Metrics: map[string]any{"vcpu_sec_per_audio_sec": 0.24},
					},
					{
						Name:    "openjtalk_c2",
						Summary: ResourceSummary{ChildByComm: map[string]ChildSummary{"ojt-worker": {PeakPSSMiB: 110}}},
						Metrics: map[string]any{"vcpu_sec_per_audio_sec": 0.04},
					},
				},
			},
			{
				Name: "gateway-storm",
				Subcases: []SubcaseResult{
					{
						Name:    "current_5000eps",
						Metrics: map[string]any{"vcpu_per_10k_events_sec": 0.90, "go_gc_cpu_share_pct": 22.0},
					},
					{
						Name:    "prefilter_5000eps",
						Metrics: map[string]any{"vcpu_per_10k_events_sec": 0.25},
					},
				},
			},
			{
				Name: "voice-fanout",
				Subcases: []SubcaseResult{
					{
						Name:    "speaking_50vcs",
						Metrics: map[string]any{"vcpu_per_100_speaking_vc": 0.12, "mem_mib_per_100_vc": 55.0, "go_gc_cpu_share_pct": 8.0},
					},
				},
			},
		},
	}

	c := ExtractCoefficients(rep, 1.05, 1.0)
	if c.Sources["voicevox_vcpu_per_audio_sec"] != "measured:voicevox_c2" {
		t.Fatalf("unexpected voicevox source: %q", c.Sources["voicevox_vcpu_per_audio_sec"])
	}
	if c.GWCurrentVCPUPer10kEPS <= c.GWPrefiltVCPUPer10kEPS {
		t.Fatalf("expected current gateway vcpu > prefilter: %+v", c)
	}
	pr := BuildProjections(c)
	if len(pr.Projections) != 3 {
		t.Fatalf("expected 3 projection tiers, got %d", len(pr.Projections))
	}
	for _, p := range pr.Projections {
		if p.RailwayRustLower >= p.RailwayGoCurrent {
			t.Fatalf("expected Rust lower bound < Go current for %s: %+v", p.TierName, p)
		}
		if p.RailwayGoTuned > p.RailwayGoCurrent {
			t.Fatalf("expected Go tuned <= Go current for %s: %+v", p.TierName, p)
		}
	}
	md := FormatProjectionMarkdown(pr)
	if !strings.Contains(md, "Mega-Scale (100k guilds)") {
		t.Fatalf("expected Mega-Scale tier in markdown output:\n%s", md)
	}
}

func TestShortOfflineScenarios(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	opts := DefaultOptions()
	opts.DataDir = t.TempDir()
	opts.Duration = 400 * time.Millisecond
	opts.SampleInterval = 150 * time.Millisecond
	opts.GatewayRates = []int{200}
	opts.VoiceVCs = []int{2}
	opts.StoreGuilds = 30
	opts.StoreUsers = 60

	idle := RunIdle(ctx, opts)
	if idle.Errors != 0 || idle.Summary.SampleCount < 2 {
		t.Fatalf("idle failed: %+v", idle)
	}

	gw := RunGatewayStorm(ctx, opts)
	if gw.Errors != 0 || len(gw.Subcases) != 3 {
		t.Fatalf("gateway-storm failed: %+v", gw)
	}

	vc := RunVoiceFanout(ctx, opts)
	if vc.Errors != 0 || len(vc.Subcases) != 1 {
		t.Fatalf("voice-fanout failed: %+v", vc)
	}

	st := RunStoreCache(ctx, opts)
	if st.Errors != 0 || len(st.Subcases) != 4 {
		t.Fatalf("store-cache failed: %+v", st)
	}

	pwOpts := opts
	pwOpts.SkipVoicevox = true
	pw := RunPrewarm(ctx, pwOpts)
	if pw.Errors != 0 || len(pw.Subcases) != 1 {
		t.Fatalf("prewarm offline failed: %+v", pw)
	}
}
