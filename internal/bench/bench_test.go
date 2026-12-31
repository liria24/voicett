package bench

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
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

func TestShortOfflineScenarios(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	opts := DefaultOptions()
	opts.DataDir = t.TempDir()
	opts.Duration = 350 * time.Millisecond
	opts.SampleInterval = 150 * time.Millisecond
	opts.VoiceVCs = []int{2}
	opts.StoreGuilds = 30
	opts.StoreUsers = 60
	opts.SkipVoicevox = true

	idle := RunIdle(ctx, opts)
	if idle.Errors != 0 || idle.Summary.SampleCount < 2 {
		t.Fatalf("idle failed: %+v", idle)
	}

	pb := RunPlayback(ctx, opts)
	if pb.Errors != 0 || len(pb.Subcases) != 1 || pb.Subcases[0].Name != "fanout_2vcs" {
		t.Fatalf("playback failed: %+v", pb)
	}

	vol := RunVolume(ctx, opts)
	if vol.Errors != 0 || len(vol.Subcases) != 2 {
		t.Fatalf("volume failed: %+v", vol)
	}
	if v, ok := metricFloat(vol.Subcases[1].Metrics, "volume_peak_bytes"); !ok || v <= 0 {
		t.Fatalf("expected positive volume_peak_bytes on audio_cache_io, got %+v", vol.Subcases[1].Metrics)
	}

	mixOpts := opts
	mixOpts.SkipChibi = true
	mixOpts.SkipOpenJTalk = true
	mix := RunMixed(ctx, mixOpts)
	if !mix.Skipped {
		t.Fatalf("expected mixed to skip cleanly when all TTS engines skipped, got %+v", mix)
	}
}

func TestPlaybackJitterSampleDenominator(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer sink.Close()

	client, err := net.DialUDP("udp", nil, sink.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer client.Close()

	var key [chacha20poly1305.KeySize]byte
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		t.Fatalf("NewX: %v", err)
	}

	var framesSent, bytesSent, writeErrs, jitterSamples, jitterOver20 atomic.Int64
	now := time.Unix(1750000000, 0)
	u := &benchVoiceUDPConn{
		conn:       client,
		ssrc:       1,
		aead:       aead,
		nowFn:      func() time.Time { return now },
		framesSent: &framesSent,
		bytesSent:  &bytesSent,
		writeErrs:  &writeErrs,
		recordJitter: func(absJitterMs float64) {
			jitterSamples.Add(1)
			if absJitterMs > 20.0 {
				jitterOver20.Add(1)
			}
		},
	}

	pkt := []byte{0xf8, 0xff, 0xfe}
	// First write establishes lastWriteAt; next 25 writes trigger 5 subsampled jitter measurements (1-in-5).
	if _, err := u.Write(pkt); err != nil {
		t.Fatalf("initial Write: %v", err)
	}
	for i := 1; i <= 25; i++ {
		if i == 5 {
			// Inject a 60ms interval on the 5th inter-frame write (40ms jitter > 20ms).
			now = now.Add(60 * time.Millisecond)
		} else {
			// Nominal 20ms pacing interval (0ms jitter).
			now = now.Add(20 * time.Millisecond)
		}
		if _, err := u.Write(pkt); err != nil {
			t.Fatalf("Write(%d): %v", i, err)
		}
	}

	if got := framesSent.Load(); got != 26 {
		t.Fatalf("framesSent = %d, want 26", got)
	}
	if got := jitterSamples.Load(); got != 5 {
		t.Fatalf("jitterSamples = %d, want 5", got)
	}
	if got := jitterOver20.Load(); got != 1 {
		t.Fatalf("jitterOver20 = %d, want 1", got)
	}
	if got := jitterOverPct(jitterOver20.Load(), jitterSamples.Load()); got != 20.0 {
		t.Fatalf("jitterOverPct(1, 5) = %v, want 20.0", got)
	}
	if got := jitterOverPct(1, 0); got != 0 {
		t.Fatalf("jitterOverPct(1, 0) = %v, want 0", got)
	}
	if got := jitterOverPct(10, 5); got != 100.0 {
		t.Fatalf("jitterOverPct(10, 5) = %v, want 100.0 (clamped)", got)
	}
}
