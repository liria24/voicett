package speech

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/store"
)

// mockChunkRescaler implements both StreamingOpusRescaler and chunkOpusFrameRescaler (streaming-only
// when batchUnsupported is true) so tests exercise streamingRescaleStream's production batch pump path.
type mockChunkRescaler struct {
	batchUnsupported bool
	chunkErr         error
}

func (m *mockChunkRescaler) RescaleOpusMono(blob []byte, _ int, _ float64) ([]byte, error) {
	if m.batchUnsupported {
		return nil, ErrOpusRescaleUnsupported
	}
	if m.chunkErr != nil {
		return nil, m.chunkErr
	}
	return blob, nil
}

func (m *mockChunkRescaler) NewFrameRescalerMono(_ int, _ float64) (OpusFrameRescaler, error) {
	return &mockChunkRescalerHandle{chunkErr: m.chunkErr}, nil
}

type mockChunkRescalerHandle struct {
	chunkErr error
}

func (h *mockChunkRescalerHandle) RescaleFrame(pkt []byte) ([][]byte, error) {
	if h.chunkErr != nil {
		return nil, h.chunkErr
	}
	return [][]byte{pkt}, nil
}

func (h *mockChunkRescalerHandle) RescaleLE32Chunk(inLE32 []byte, _ []byte) ([]byte, int, error) {
	if h.chunkErr != nil {
		return nil, 0, h.chunkErr
	}
	return inLE32, CountLE32OpusFrames(inLE32), nil
}

func (h *mockChunkRescalerHandle) Flush() ([]byte, error) { return nil, nil }
func (h *mockChunkRescalerHandle) Close()                 {}

// SUP-01: Canceling the caller's ctx while RecoverFromError is gracefully stopping a worker
// must NOT SIGKILL the worker or record a global crash backoff; stopOrWait must return ctx.Err() on timeout.
func TestSUP01RecoverFromErrorCallerCancelDoesNotPoisonGlobalBackoff(t *testing.T) {
	t.Parallel()
	sup, _ := newTestHelperSupervisor(t, []string{
		"VV_WATCH_STDIN=true",
		"TEST_VV_STDIN_DELAY_MS=80",
	}, 2*time.Second)
	sup.spec.killGrace = 2 * time.Second
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	gen, err := sup.ensureRunningGen(context.Background())
	if err != nil {
		t.Fatalf("ensureRunningGen: %v", err)
	}

	// Cancel caller quickly (20ms) while helper gracefully drains on stdin EOF (80ms, well within 500ms grace).
	callCtx, callCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer callCancel()
	if err := sup.RecoverFromError(callCtx, gen); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from RecoverFromError, got %v", err)
	}

	// Wait for supervisor's own bounded stop to let the worker exit cleanly (exit 0, no SIGKILL).
	waitForSupervisorStopped(t, sup, 3*time.Second)
	sup.mu.Lock()
	crashCount := sup.crashCount
	backoff := sup.nextStartAllowed
	sup.mu.Unlock()
	if crashCount != 0 || !backoff.IsZero() {
		t.Fatalf("SUP-01 regression: caller cancel during RecoverFromError poisoned global crash backoff: crashCount=%d nextStartAllowed=%v", crashCount, backoff)
	}
}

// STR-1: streamingRescaleStream.WaitPrebuffer must surface rescale errors instead of returning nil.
func TestSTR1StreamingRescaleWaitPrebufferSurfacesRescaleError(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("corrupt opus frame in rescaler")
	fr := &mockChunkRescalerHandle{chunkErr: wantErr}
	blob := encodeLE32Frames(makeDistinctLE32OpusFrames(4))
	rs := newStreamingRescaleStream(context.Background(), newReadyOpusStream(blob, time.Now()), fr, nil, nil)
	defer rs.Close()

	err := rs.WaitPrebuffer(context.Background(), 2)
	if !errors.Is(err, wantErr) {
		t.Fatalf("STR-1 regression: expected WaitPrebuffer to return rescale error %v, got %v", wantErr, err)
	}
}

// URL-1: Adversarial hyphen-terminated labels must execute in O(N) time without quadratic backtracking.
func TestURL1AdversarialHyphenLabelsLinearTime(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("a-a.", 1000) + "b-"
	start := time.Now()
	out := SanitizeDiscordText(input)
	elapsed := time.Since(start)
	if out == "" {
		t.Fatal("expected non-empty sanitized output")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("URL-1 regression: SanitizeDiscordText took %s on 1000 hyphen-terminated labels (expected O(N))", elapsed)
	}
}

// RTR-1: Cache-hit rescale failures, leader streaming rescale failures, and H6 sentence-split cache hits
// must not double-count logical synthesis requests in telemetry.
func TestRTR1NoDoubleTelemetryOnRescaleFailureAndSentenceSplitHit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	prov := &callbackProvider{
		name: ProviderVoicevox,
		fn: func(_ context.Context, _ SynthesisRequest) ([]byte, error) {
			return makeDummyOpusLE32(3), nil
		},
	}
	// Seed L1 cache with canonical 100% volume blob for "おはよう。".
	seedRouter := NewRouter(st, nil, nil, prov)
	if _, _, err := seedRouter.Synthesize(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう。", SpeedScale: 1.0, VolumePercent: 100,
	}); err != nil {
		t.Fatalf("seed synthesize: %v", err)
	}
	seedRouter.Shutdown(ctx)

	// 1. Cache-hit streaming rescale failure must record 1 request (the cache hit) and 1 error, NOT 2 requests.
	failResc := &mockChunkRescaler{batchUnsupported: true, chunkErr: errors.New("boom")}
	r1 := NewRouter(st, nil, []RouterOption{
		WithRouterTelemetry(tel),
		WithRouterOpusRescaler(failResc),
	}, prov)
	defer r1.Shutdown(ctx)

	stream, hit, err := r1.SynthesizeStream(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう。", SpeedScale: 1.0, VolumePercent: 80,
	})
	if err != nil || !hit {
		t.Fatalf("expected cache hit stream, hit=%v err=%v", hit, err)
	}
	if err := stream.WaitPrebuffer(ctx, 1); err == nil {
		t.Fatal("expected rescale error from WaitPrebuffer")
	}
	stream.Close()

	snap, err := tel.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	vvStats := snap.CurrentWindow.Providers[ProviderVoicevox]
	if vvStats.Requests != 1 || vvStats.CacheHits != 1 || vvStats.Errors != 1 {
		t.Fatalf("RTR-1 regression (cache-hit rescale err): want req=1 hit=1 err=1, got %+v", vvStats)
	}

	// 2. Leader streaming rescale failure on cache miss must record 1 request and 1 error, NOT 2 requests.
	telMiss := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	streamProv := &controlledStreamProvider{name: ProviderVoicevox}
	rMiss := NewRouter(st, nil, []RouterOption{
		WithRouterTelemetry(telMiss),
		WithRouterOpusRescaler(&mockChunkRescaler{chunkErr: errors.New("leader-boom")}),
	}, streamProv)
	defer rMiss.Shutdown(ctx)

	missStream, missHit, err := rMiss.SynthesizeStream(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, StyleID: 3, Text: "キャッシュにない発話", SpeedScale: 1.0, VolumePercent: 80,
	})
	if err != nil || missHit {
		t.Fatalf("expected cache miss stream, hit=%v err=%v", missHit, err)
	}
	if err := missStream.WaitPrebuffer(ctx, 1); err == nil {
		t.Fatal("expected leader rescale error from WaitPrebuffer")
	}
	<-missStream.UpstreamDone()
	missStream.Close()
	snapMiss, err := telMiss.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot miss: %v", err)
	}
	vvMiss := snapMiss.CurrentWindow.Providers[ProviderVoicevox]
	if vvMiss.Requests != 1 || vvMiss.CacheHits != 0 || vvMiss.Errors != 1 {
		t.Fatalf("RTR-1 regression (leader rescale err): want req=1 hit=0 err=1, got %+v", vvMiss)
	}

	// 3. H6 sentence-split full L1 hit ("おはよう。おはよう。") must count 1 logical request, NOT 2.
	tel2 := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	r2 := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel2)}, prov)
	defer r2.Shutdown(ctx)
	if _, allHits, err := r2.Synthesize(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう。おはよう。", SpeedScale: 1.0, VolumePercent: 100, PreferBuffered: true,
	}); err != nil || !allHits {
		t.Fatalf("expected sentence-split full L1 hit, allHits=%v err=%v", allHits, err)
	}
	snap2, err := tel2.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot 2: %v", err)
	}
	vvStats2 := snap2.CurrentWindow.Providers[ProviderVoicevox]
	if vvStats2.Requests != 1 || vvStats2.CacheHits != 1 {
		t.Fatalf("RTR-1 regression (sentence-split hit): want req=1 hit=1, got %+v", vvStats2)
	}
}

// POOL-1: Burst worker OnExit must invoke OnReady to restore worker[0]'s full memory budget when
// primary is still running, and skip it when no worker is running (Sleep-Safe).
func TestPOOL1BurstWorkerOnExitRestoresPrimaryBudgetOnlyWhileRunning(t *testing.T) {
	t.Parallel()
	var readyCalls atomic.Int32
	readyCh := make(chan struct{}, 2)

	pool := NewVoicevoxPool(VoicevoxPoolConfig{
		MaxWorkers: 2,
		BaseConfig: VoicevoxSupervisorConfig{
			BinaryPath: "/nonexistent/voicevox-go",
			SocketPath: t.TempDir() + "/vv.sock",
			OnReady: func(context.Context) {
				readyCalls.Add(1)
				select {
				case readyCh <- struct{}{}:
				default:
				}
			},
		},
	}, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = pool.Shutdown(ctx)
	}()

	burstOnExit := pool.workers[1].sup.spec.onExitFn()
	if burstOnExit == nil {
		t.Fatal("POOL-1 regression: expected burst worker OnExit to be wired when BaseConfig.OnReady is set")
	}

	// When no workers are running, burst OnExit must be a Sleep-Safe no-op.
	burstOnExit()
	time.Sleep(25 * time.Millisecond)
	if got := readyCalls.Load(); got != 0 {
		t.Fatalf("expected 0 OnReady calls while all workers stopped, got %d", got)
	}

	// Simulate worker[0] running -> burst OnExit must trigger OnReady to reclaim full budget.
	pool.workers[0].sup.mu.Lock()
	pool.workers[0].sup.state = StateRunning
	pool.workers[0].sup.proc = &managedProcess{}
	pool.workers[0].sup.mu.Unlock()
	defer func() {
		pool.workers[0].sup.mu.Lock()
		pool.workers[0].sup.state = StateStopped
		pool.workers[0].sup.proc = nil
		pool.workers[0].sup.mu.Unlock()
	}()

	burstOnExit()
	select {
	case <-readyCh:
	case <-time.After(time.Second):
		t.Fatal("POOL-1 regression: burst worker OnExit did not invoke OnReady while primary worker was running")
	}
}

type countingProcessMetrics struct {
	running atomic.Bool
	calls   atomic.Int32
}

func (m *countingProcessMetrics) IsRunning() bool {
	return m.running.Load()
}

func (m *countingProcessMetrics) RuntimeMetrics(_ context.Context, _ func(pid int) (float64, error)) ProcessRuntimeMetrics {
	m.calls.Add(1)
	if !m.running.Load() {
		return ProcessRuntimeMetrics{}
	}
	return ProcessRuntimeMetrics{Running: true, PID: 1234, RSSMB: 42.5}
}

// SPEC-02 & Telemetry non-guild delta: Verify TelemetryCollector.Run stays strictly event-driven
// (zero idle polling before activity and after returning idle) and DailyActivitySince includes
// non-guild livestream requests from nonGuildPending.
func TestTelemetryCollectorEventDrivenAndNonGuildDailyActivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	chibiSrc := &countingProcessMetrics{}
	tel := NewTelemetryCollector(TelemetryCollectorConfig{
		Store:          st,
		ChibiMetrics:   chibiSrc,
		Now:            func() time.Time { return now },
		RollupInterval: time.Hour,
		SampleInterval: 20 * time.Millisecond,
	})

	runCtx, runCancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		tel.Run(runCtx)
	}()

	// 1. Sleep-Safe idle: before any activity, Run() must not poll RuntimeMetrics on a background ticker.
	time.Sleep(70 * time.Millisecond)
	if got := chibiSrc.calls.Load(); got != 0 {
		t.Fatalf("SPEC-02 regression: expected 0 idle RuntimeMetrics polls before activity, got %d", got)
	}

	// 2. When Chibi worker is active and activity is recorded, Run() starts sampling and captures Chibi RSS.
	chibiSrc.running.Store(true)
	tel.RecordForGuild("", ProviderVoicevox, false, nil, 120, nil, makeDummyOpusLE32(12))
	tel.RecordErrorOnly("", ProviderVoicevox)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && chibiSrc.calls.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if chibiSrc.calls.Load() == 0 {
		t.Fatal("expected TelemetryCollector.Run to sample running ChibiMetrics after activity")
	}

	// 3. Once workers stop and a quiet tick elapses, the sample ticker stops (zero further polls while idle).
	chibiSrc.running.Store(false)
	time.Sleep(70 * time.Millisecond)
	afterIdle := chibiSrc.calls.Load()
	time.Sleep(70 * time.Millisecond)
	if got := chibiSrc.calls.Load(); got != afterIdle {
		t.Fatalf("SPEC-02 regression: expected sample ticker to stop while idle, calls grew %d -> %d", afterIdle, got)
	}

	days, err := tel.DailyActivitySince(ctx, now.AddDate(0, 0, -7))
	if err != nil {
		t.Fatalf("DailyActivitySince: %v", err)
	}
	var totalReqs int64
	for _, d := range days {
		totalReqs += d.Requests
	}
	if totalReqs != 1 {
		t.Fatalf("expected DailyActivitySince to include non-guild livestream request delta (1), got %d (%+v)", totalReqs, days)
	}

	runCancel()
	select {
	case <-runDone:
	case <-time.After(time.Second):
		t.Fatal("TelemetryCollector.Run did not exit promptly on cancel")
	}
}
