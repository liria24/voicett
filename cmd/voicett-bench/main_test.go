package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunBenchSafetyGuards(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "prod-token-should-block")
	err := runBench([]string{"--scenario", "idle", "--duration", "100ms"})
	if err == nil || !strings.Contains(err.Error(), "DISCORD_TOKEN") {
		t.Fatalf("expected DISCORD_TOKEN safety guard error, got: %v", err)
	}

	t.Setenv("DISCORD_TOKEN", "")
	err = runBench([]string{"--scenario", "idle", "--data-dir", "/data", "--duration", "100ms"})
	if err == nil || !strings.Contains(err.Error(), "/data") {
		t.Fatalf("expected /data safety guard error, got: %v", err)
	}
}

func TestRunBenchEnvDefaultsAndScratchCleanup(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "")
	scratch := filepath.Join(t.TempDir(), "bench-tmp")
	staleRun := filepath.Join(scratch, "run-stale-123")
	if err := os.MkdirAll(staleRun, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleRun, "leftover.bin"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(t.TempDir(), "out.json")
	t.Setenv("BENCH_DATA_DIR", scratch)
	t.Setenv("BENCH_SCENARIO", "idle")
	t.Setenv("BENCH_DURATION", "150ms")
	t.Setenv("BENCH_LABEL", "test-env")

	if err := runBench([]string{"--sample-interval", "50ms", "--json-out", outFile}); err != nil {
		t.Fatalf("runBench with BENCH_* env defaults failed: %v", err)
	}
	if _, err := os.Stat(staleRun); !os.IsNotExist(err) {
		t.Fatalf("expected stale run dir cleaned up, stat err=%v", err)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read json-out: %v", err)
	}
	text := string(raw)
	for _, needle := range []string{`"label": "test-env"`, `"run_cost"`, `"estimated_total_usd"`} {
		if !strings.Contains(text, needle) {
			t.Fatalf("expected %s in report JSON:\n%s", needle, text)
		}
	}
}

func TestRunCompareAndAssemble(t *testing.T) {
	dir := t.TempDir()
	ndjsonLog := filepath.Join(dir, "raw.log")
	logContent := strings.Join([]string{
		`{"message":"BENCH_META_JSON:{\"schema_version\":1,\"generated_at_utc\":\"2026-12-28T01:00:00Z\",\"label\":\"base\"}"}`,
		`{"message":"BENCH_HOST_JSON:{\"os\":\"linux\",\"arch\":\"amd64\",\"num_cpu\":4}"}`,
		`{"message":"BENCH_SCENARIO_JSON:{\"name\":\"idle\",\"resources\":{\"duration_sec\":5,\"avg_vcpu\":0.02,\"avg_mem_mib\":44,\"peak_mem_mib\":48,\"sample_count\":5}}"}`,
		`{"message":"BENCH_DONE"}`,
	}, "\n")
	if err := os.WriteFile(ndjsonLog, []byte(logContent), 0o644); err != nil {
		t.Fatal(err)
	}

	baseJSON := filepath.Join(dir, "base.json")
	if err := runAssemble([]string{"--input", ndjsonLog, "--out", baseJSON, "--label", "main"}); err != nil {
		t.Fatalf("runAssemble failed: %v", err)
	}

	headJSON := filepath.Join(dir, "head.json")
	headRaw := `{"schema_version":1,"label":"feat","scenarios":[{"name":"idle","resources":{"duration_sec":5,"avg_vcpu":0.015,"avg_mem_mib":38,"peak_mem_mib":40,"sample_count":5}}]}`
	if err := os.WriteFile(headJSON, []byte(headRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runCompare([]string{"--base", baseJSON, "--head", headJSON, "--format", "md"}); err != nil {
		t.Fatalf("runCompare md failed: %v", err)
	}
	if err := runCompare([]string{"--base", ndjsonLog, "--head", headJSON, "--format", "json"}); err != nil {
		t.Fatalf("runCompare raw ndjson + json failed: %v", err)
	}
}

func TestEnvDurationOrDefaultKeyword(t *testing.T) {
	t.Setenv("BENCH_DURATION", "default")
	got, err := envDurationOr("BENCH_DURATION", 15_000_000_000)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 15_000_000_000 {
		t.Fatalf("got %v, want 15s", got)
	}
}
