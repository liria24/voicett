package bench

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestComputeRunCostAndCleanScratchDir(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	t1 := t0.Add(100 * time.Second)
	scenarios := []ScenarioResult{
		{
			Name: "idle",
			Summary: ResourceSummary{
				DurationSec: 40,
				AvgVCPU:     0.1,
				AvgMemMiB:   64,
				PeakMemMiB:  70,
			},
		},
		{
			Name: "tts-matrix",
			Summary: ResourceSummary{
				DurationSec: 60,
				AvgVCPU:     1.5,
				AvgMemMiB:   512,
				PeakMemMiB:  600,
			},
		},
		{
			Name:    "skipped-case",
			Skipped: true,
			Summary: ResourceSummary{
				DurationSec: 999,
				AvgVCPU:     10,
				AvgMemMiB:   4096,
			},
		},
	}

	cost := ComputeRunCost(t0, t1, scenarios, 1024, 0)
	if cost.WallDurationSec != 100 {
		t.Fatalf("WallDurationSec=%v, want 100", cost.WallDurationSec)
	}
	// 40*0.1 + 60*1.5 = 4 + 90 = 94 vCPU-sec
	if cost.TotalVCPUSeconds != 94 {
		t.Fatalf("TotalVCPUSeconds=%v, want 94", cost.TotalVCPUSeconds)
	}
	if cost.PeakMemMiB != 600 {
		t.Fatalf("PeakMemMiB=%v, want 600", cost.PeakMemMiB)
	}
	if cost.EstimatedTotalUSD <= 0 {
		t.Fatalf("expected positive EstimatedTotalUSD, got %+v", cost)
	}
	if cost.ScratchDirBytesBefore != 1024 || cost.ScratchDirBytesAfter != 0 {
		t.Fatalf("unexpected scratch dir byte tracking: %+v", cost)
	}

	if err := CleanScratchDir("/data"); err == nil {
		t.Fatal("expected CleanScratchDir(/data) to be refused")
	}
	if err := CleanScratchDir("/"); err == nil {
		t.Fatal("expected CleanScratchDir(/) to be refused")
	}

	// Whole-run summary includes warmup/teardown outside per-scenario windows and takes max peak across whole+scenarios.
	whole := ResourceSummary{
		DurationSec: 120,
		AvgVCPU:     1.0,
		AvgMemMiB:   256,
		PeakMemMiB:  500,
		SampleCount: 120,
	}
	wholeCost := ComputeRunCostFromSummary(t0, t0.Add(120*time.Second), whole, scenarios, 2048, 0)
	if wholeCost.TotalVCPUSeconds != 120 {
		t.Fatalf("wholeCost.TotalVCPUSeconds=%v, want 120", wholeCost.TotalVCPUSeconds)
	}
	if wholeCost.PeakMemMiB != 600 {
		t.Fatalf("wholeCost.PeakMemMiB=%v, want 600 (max of whole and scenarios)", wholeCost.PeakMemMiB)
	}
}

func TestAssembleFromNDJSONAndRailwayEnvelope(t *testing.T) {
	logs := strings.Join([]string{
		`{"message":"voicett-bench starting on linux/amd64"}`,
		`{"message":"BENCH_META_JSON:{\"schema_version\":1,\"generated_at_utc\":\"2026-12-28T01:00:00Z\",\"label\":\"main\",\"environment\":\"staging\"}"}`,
		`BENCH_HOST_JSON:{"os":"linux","arch":"amd64","num_cpu":4,"region":"asia-southeast1-eqsg3a"}`,
		`{"message":"BENCH_SCENARIO_JSON:{\"name\":\"idle\",\"resources\":{\"duration_sec\":10,\"avg_vcpu\":0.02,\"avg_mem_mib\":48,\"peak_mem_mib\":52,\"sample_count\":10}}"}`,
		`{"message":"BENCH_RUN_COST_JSON:{\"started_at_utc\":\"2026-12-28T01:00:00Z\",\"ended_at_utc\":\"2026-12-28T01:00:10Z\",\"wall_duration_sec\":10,\"total_vcpu_seconds\":0.2,\"total_mem_gb_seconds\":0.47,\"peak_mem_mib\":52,\"estimated_total_usd\":0.000003}"}`,
		`{"message":"BENCH_DONE"}`,
	}, "\n")

	rep, err := ParseSuiteReportOrNDJSON([]byte(logs))
	if err != nil {
		t.Fatalf("ParseSuiteReportOrNDJSON: %v", err)
	}
	if rep.Label != "main" || rep.Environment != "staging" || rep.Host.Region != "asia-southeast1-eqsg3a" {
		t.Fatalf("unexpected assembled metadata: %+v", rep)
	}
	if len(rep.Scenarios) != 1 || rep.Scenarios[0].Name != "idle" {
		t.Fatalf("unexpected assembled scenarios: %+v", rep.Scenarios)
	}
	if rep.RunCost == nil || rep.RunCost.WallDurationSec != 10 {
		t.Fatalf("unexpected assembled run cost: %+v", rep.RunCost)
	}

	if _, err := AssembleFromNDJSON(bytes.NewBufferString("no bench records here\n")); err == nil {
		t.Fatal("expected error when no BENCH_SCENARIO_JSON lines exist")
	}
}

func TestCompareReportsUXAndCost(t *testing.T) {
	base := SuiteReport{
		SchemaVersion: 1,
		Label:         "main",
		RunCost: &RunCostSummary{
			StartedAtUTC:      "2026-12-28T01:00:00Z",
			EndedAtUTC:        "2026-12-28T01:01:00Z",
			WallDurationSec:   60,
			TotalVCPUSeconds:  30,
			TotalMemGBSeconds: 20,
			PeakMemMiB:        500,
			EstimatedTotalUSD: 0.000309,
		},
		Scenarios: []ScenarioResult{
			{
				Name: "tts-matrix",
				Subcases: []SubcaseResult{
					{
						Name:      "voicevox_c2",
						TTFBMs:    &LatencySummary{Count: 10, P50Ms: 220},
						LatencyMs: &LatencySummary{Count: 10, P50Ms: 500, P99Ms: 700},
						Summary:   ResourceSummary{AvgVCPU: 1.2, AvgMemMiB: 450, PeakMemMiB: 500, RailwayEquivMonthlyUSD: 28.4, SampleCount: 10},
						Metrics:   map[string]any{"post_exit_cgroup_mem_mib": 48.0},
					},
				},
			},
			{
				Name: "voice-fanout",
				Subcases: []SubcaseResult{
					{
						Name:     "speaking_50vcs",
						JitterMs: &LatencySummary{Count: 100, P99Ms: 1.5},
						Summary:  ResourceSummary{AvgVCPU: 0.15, AvgMemMiB: 60, PeakMemMiB: 65, RailwayEquivMonthlyUSD: 3.59, SampleCount: 10},
						Metrics:  map[string]any{"jitter_over_20ms_pct": 0.0},
					},
				},
			},
		},
	}

	head := SuiteReport{
		SchemaVersion: 1,
		Label:         "feat/opt",
		RunCost: &RunCostSummary{
			StartedAtUTC:      "2026-12-28T01:02:00Z",
			EndedAtUTC:        "2026-12-28T01:03:00Z",
			WallDurationSec:   60,
			TotalVCPUSeconds:  24,
			TotalMemGBSeconds: 18,
			PeakMemMiB:        440,
			EstimatedTotalUSD: 0.000255,
		},
		Scenarios: []ScenarioResult{
			{
				Name: "tts-matrix",
				Subcases: []SubcaseResult{
					{
						Name:      "voicevox_c2",
						TTFBMs:    &LatencySummary{Count: 10, P50Ms: 160},
						LatencyMs: &LatencySummary{Count: 10, P50Ms: 380, P99Ms: 520},
						Summary:   ResourceSummary{AvgVCPU: 0.95, AvgMemMiB: 400, PeakMemMiB: 440, RailwayEquivMonthlyUSD: 22.9, SampleCount: 10},
						Metrics:   map[string]any{"post_exit_cgroup_mem_mib": 46.0},
					},
				},
			},
			{
				Name: "voice-fanout",
				Subcases: []SubcaseResult{
					{
						Name:     "speaking_50vcs",
						JitterMs: &LatencySummary{Count: 100, P99Ms: 4.2},
						Summary:  ResourceSummary{AvgVCPU: 0.15, AvgMemMiB: 60, PeakMemMiB: 65, RailwayEquivMonthlyUSD: 3.59, SampleCount: 10},
						Metrics:  map[string]any{"jitter_over_20ms_pct": 0.8},
					},
				},
			},
		},
	}

	cmp := CompareReports(base, head, 10.0)
	if cmp.ImprovedCount != 1 || cmp.RegressedCount != 1 {
		t.Fatalf("expected 1 improved and 1 regressed, got improved=%d regressed=%d rows=%+v", cmp.ImprovedCount, cmp.RegressedCount, cmp.Rows)
	}
	if cmp.CombinedCostUSD != 0.000564 {
		t.Fatalf("CombinedCostUSD=%v, want 0.000564", cmp.CombinedCostUSD)
	}

	md := FormatComparisonMarkdown(cmp)
	for _, needle := range []string{
		"voicett-bench A/B Comparison (`main` -> `feat/opt`)",
		"`tts-matrix/voicevox_c2` | IMPROVED",
		"`voice-fanout/speaking_50vcs` | REGRESSED",
		"Benchmark Run Cost",
		"Combined estimated compute cost",
	} {
		if !strings.Contains(md, needle) {
			t.Fatalf("expected %q in markdown:\n%s", needle, md)
		}
	}
}
