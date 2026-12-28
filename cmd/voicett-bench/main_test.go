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

func TestRunProjectFromJSON(t *testing.T) {
	dir := t.TempDir()
	inPath := filepath.Join(dir, "report.json")
	raw := `{"schema_version":1,"scenarios":[{"name":"idle","resources":{"avg_mem_mib":42}}]}`
	if err := os.WriteFile(inPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runProject([]string{"--input", inPath, "--calib-cpu", "1.05", "--calib-mem", "1.02", "--format", "json"}); err != nil {
		t.Fatalf("runProject failed: %v", err)
	}
}
