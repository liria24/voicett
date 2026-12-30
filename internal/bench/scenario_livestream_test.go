package bench

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestRunLivestreamOfflineBurst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	opts := DefaultOptions()
	opts.DataDir = t.TempDir()
	opts.Duration = 1200 * time.Millisecond
	opts.SampleInterval = 200 * time.Millisecond
	opts.SkipVoicevox = true

	res := RunLivestream(ctx, opts)
	if res.Errors != 0 {
		t.Fatalf("RunLivestream errors=%d metrics=%+v", res.Errors, res.Metrics)
	}
	if res.Name != "livestream" {
		t.Fatalf("res.Name = %q, want livestream", res.Name)
	}
	injected, _ := metricFloat(res.Metrics, "messages_injected")
	if injected < 2 {
		t.Fatalf("expected >=2 injected burst messages, got %v (metrics=%+v)", injected, res.Metrics)
	}
	frames, _ := metricFloat(res.Metrics, "obs_frames_received")
	if frames <= 0 {
		t.Fatalf("expected positive obs_frames_received over loopback WS, got %v (metrics=%+v)", frames, res.Metrics)
	}
	entries, err := os.ReadDir(opts.DataDir)
	if err != nil {
		t.Fatalf("ReadDir(DataDir): %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected synthetic livestream scratch dir cleaned up, left %d entries", len(entries))
	}
}
