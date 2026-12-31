package speech

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"sync"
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

func (h *mockChunkRescalerHandle) Close() {}

// RTR-1: Cache-hit rescale failures, leader streaming rescale failures, and H6 sentence-split cache hits
// must not double-count logical synthesis requests in telemetry.
func TestRouterNoDoubleTelemetryOnRescaleFailureAndSentenceSplitHit(t *testing.T) {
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

func TestRouterRescaleFailureFallbackRecordsTelemetry(t *testing.T) {
	t.Parallel()
	tel := NewTelemetryCollector(TelemetryCollectorConfig{})
	var calls atomic.Int32
	prov := &callbackProvider{
		name: ProviderChibi,
		fn: func(_ context.Context, req SynthesisRequest) ([]byte, error) {
			if calls.Add(1) == 2 && req.Text == "失敗テスト" {
				return nil, errors.New("direct fallback failed")
			}
			return makeDummyOpusLE32(2), nil
		},
	}
	router := NewRouter(nil, nil, []RouterOption{
		WithRouterTelemetry(tel),
		WithRouterOpusRescaler(&mockOpusRescaler{err: errors.New("corrupt frame")}),
	}, prov)

	// 1. Rescale fails -> falls back to direct SynthesizeRaw -> telemetry records BOTH attempts.
	blob, hit, err := router.Synthesize(context.Background(), SynthesisRequest{
		Provider:      ProviderChibi,
		VoiceID:       "mio",
		Text:          "リスケール失敗",
		VolumePercent: 150,
	})
	if err != nil || hit || len(blob) == 0 {
		t.Fatalf("expected direct fallback success, hit=%v len=%d err=%v", hit, len(blob), err)
	}
	snap, err := tel.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	chibiStats := snap.CurrentWindow.Providers[ProviderChibi]
	if chibiStats.Requests != 2 || chibiStats.Errors != 0 {
		t.Fatalf("expected telemetry to record both canonical and fallback synthesis (req=2, err=0), got %+v", chibiStats)
	}

	// 2. When direct fallback errors, telemetry records the error.
	calls.Store(0)
	_, _, err = router.Synthesize(context.Background(), SynthesisRequest{
		Provider:      ProviderChibi,
		VoiceID:       "mio",
		Text:          "失敗テスト",
		VolumePercent: 150,
	})
	if err == nil {
		t.Fatal("expected direct fallback error")
	}
	snap2, err := tel.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot 2: %v", err)
	}
	chibiStats2 := snap2.CurrentWindow.Providers[ProviderChibi]
	if chibiStats2.Requests != 4 || chibiStats2.Errors != 1 {
		t.Fatalf("expected telemetry to record fallback error (req=4, err=1), got %+v", chibiStats2)
	}
}

func TestRouterMultiProviderAndV3CacheKeyIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	ojt := &stubProvider{name: ProviderOpenJTalk}
	vv := &stubProvider{name: ProviderVoicevox}
	router := NewRouter(st, nil, nil, ojt, vv)
	defer router.Shutdown(ctx)

	reqOJT := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "おはよう", SpeedScale: 1.0, VolumePercent: 100}
	reqVV := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう", SpeedScale: 1.0, VolumePercent: 100}

	b1, h1, err := router.Synthesize(ctx, reqOJT)
	if err != nil || h1 || len(b1) == 0 {
		t.Fatalf("ojt miss failed: hit=%v err=%v", h1, err)
	}
	b2, h2, err := router.Synthesize(ctx, reqVV)
	if err != nil || h2 || bytes.Equal(b1, b2) {
		t.Fatalf("voicevox separate cache key failed: hit=%v err=%v", h2, err)
	}
	if _, h, err := router.Synthesize(ctx, reqOJT); err != nil || !h {
		t.Fatalf("expected ojt hit: %v", err)
	}
	if _, h, err := router.Synthesize(ctx, reqVV); err != nil || !h {
		t.Fatalf("expected vv hit: %v", err)
	}
	if ojt.calls.Load() != 1 || vv.calls.Load() != 1 {
		t.Fatalf("expected 1 call each, got ojt=%d vv=%d", ojt.calls.Load(), vv.calls.Load())
	}
}

func TestBurstSpeedBoostPerMessageAndCacheBehavior(t *testing.T) {
	t.Parallel()
	if got := BurstSpeedBoostMultiplier(0); got != 1.0 {
		t.Fatalf("pending 0 = %v", got)
	}
	if got := BurstSpeedBoostMultiplier(1); got != 1.0 {
		t.Fatalf("pending 1 = %v", got)
	}
	if got := BurstSpeedBoostMultiplier(2); got != 1.15 {
		t.Fatalf("pending 2 = %v", got)
	}
	if got := BurstSpeedBoostMultiplier(3); got != 1.15 {
		t.Fatalf("pending 3 = %v", got)
	}
	if got := BurstSpeedBoostMultiplier(4); got != 1.30 {
		t.Fatalf("pending 4 = %v", got)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	prov := &recordingProvider{name: ProviderOpenJTalk}
	router := NewRouter(st, nil, nil, prov)
	defer router.Shutdown(ctx)

	// Normal speed cache miss -> cached.
	baseReq := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "キャッシュ済み", SpeedScale: 1.0, VolumePercent: 100}
	if _, hit, err := router.Synthesize(ctx, baseReq); err != nil || hit {
		t.Fatalf("seed cache: hit=%v err=%v", hit, err)
	}
	// Boosted request for already-cached text -> immediate cache HIT without invoking provider!
	boostedHitReq := baseReq
	boostedHitReq.SpeedBoostMultiplier = 1.30
	if _, hit, err := router.Synthesize(ctx, boostedHitReq); err != nil || !hit {
		t.Fatalf("expected cache hit at normal speed before boost: hit=%v err=%v", hit, err)
	}
	if len(prov.speeds) != 1 {
		t.Fatalf("expected provider not called on cache hit, got %d calls", len(prov.speeds))
	}

	// Short chunk (<= 20 runes) skips burst boost so reusable short phrases always populate normal cache.
	shortMissReq := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "未キャッシュ", SpeedScale: 1.0, VolumePercent: 100, SpeedBoostMultiplier: 1.30}
	if _, hit, err := router.Synthesize(ctx, shortMissReq); err != nil || hit {
		t.Fatalf("short miss failed: hit=%v err=%v", hit, err)
	}
	if math.Abs(prov.speeds[1]-1.0) > 1e-9 {
		t.Fatalf("expected short chunk (<=20 runes) to skip boost (1.0), got %v", prov.speeds[1])
	}
	if _, hit, err := router.Synthesize(ctx, shortMissReq); err != nil || !hit {
		t.Fatalf("expected short chunk cached for subsequent burst hit, got hit=%v err=%v", hit, err)
	}

	// Longer chunk (>= 21 runes) boosted cache miss -> synthesized at boosted speed AND NOT written to cache.
	missReq := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "これは二十一文字以上の長い未キャッシュ文章のテストです", SpeedScale: 1.0, VolumePercent: 100, SpeedBoostMultiplier: 1.30}
	if _, hit, err := router.Synthesize(ctx, missReq); err != nil || hit {
		t.Fatalf("boosted miss failed: hit=%v err=%v", hit, err)
	}
	if math.Abs(prov.speeds[2]-1.30) > 1e-9 {
		t.Fatalf("expected boosted speed 1.30 for >=21 rune chunk, got %v", prov.speeds[2])
	}
	normalKey, _ := CacheKeyV3(missReq)
	if cached, err := st.GetAudioCache(ctx, normalKey, time.Now()); err != nil || cached != nil {
		t.Fatalf("boosted miss must NOT pollute cache, got entry=%+v err=%v", cached, err)
	}

	// Multi-chunk message evaluated once per message in runSessionWorker:
	// with 4 remaining messages queued behind it, every >=21-rune chunk receives 1.30x (clamped at 2.00).
	rec := &recordingProvider{name: ProviderOpenJTalk, done: make(chan struct{}), target: 2}
	r2 := NewRouter(st, nil, nil, rec)
	defer r2.Shutdown(ctx)
	p := NewPipeline(r2, nil)
	p.silenceFn = func() time.Duration { return 0 }
	sess := &guildSession{
		guildID: 1,
		queue:   NewGuildQueue(MaxGuildQueueSize),
		ctx:     ctx,
		stream:  newSessionOpusProvider(),
	}
	_ = sess.queue.Push(UtteranceTask{
		Request: SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", SpeedScale: 1.0, VolumePercent: 100},
		Chunks:  []string{"これは一つ目の長いテストチャンク文章になりますよ", "これは二つ目の長いテストチャンク文章になりますよ"},
	})
	for i := 0; i < 4; i++ {
		_ = sess.queue.Push(UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", SpeedScale: 1.0, VolumePercent: 100},
			Chunks:  []string{"待機"},
		})
	}
	// Pop only the first task inside worker to verify both chunks share 1.30x even before other tasks drain.
	workerCtx, workerCancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-workerCtx.Done():
				return
			default:
				_, _ = sess.stream.ProvideOpusFrame()
				time.Sleep(time.Millisecond)
			}
		}
	})
	wg.Go(func() {
		p.runSessionWorker(workerCtx, sess)
	})
	select {
	case <-rec.done:
	case <-time.After(2 * time.Second):
		workerCancel()
		wg.Wait()
		t.Fatal("timed out waiting for multi-chunk boosted synthesis")
	}
	workerCancel()
	wg.Wait()
	rec.mu.Lock()
	if len(rec.speeds) < 2 || math.Abs(rec.speeds[0]-1.30) > 1e-9 || math.Abs(rec.speeds[1]-1.30) > 1e-9 {
		t.Fatalf("expected both chunks of message to use identical 1.30x boost, got %v", rec.speeds)
	}
	rec.mu.Unlock()
}

func TestRouterSingleflightCoalescingCancelAndTelemetry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	prov := &blockingRawProvider{
		name:    ProviderVoicevox,
		started: make(chan SynthesisRequest, 4),
		release: make(chan struct{}),
		blob:    makeDummyOpusLE32(2),
	}
	router := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel)}, prov)
	defer router.Shutdown(ctx)

	req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時リクエストテスト", SpeedScale: 1.0, VolumePercent: 100}

	type res struct {
		blob []byte
		hit  bool
		err  error
	}
	ch1 := make(chan res, 1)
	ch2 := make(chan res, 1)
	go func() {
		b, h, e := router.Synthesize(ctx, req)
		ch1 <- res{b, h, e}
	}()
	<-prov.started
	go func() {
		b, h, e := router.Synthesize(ctx, req)
		ch2 <- res{b, h, e}
	}()
	// Give follower a moment to attach to the in-flight entry.
	time.Sleep(30 * time.Millisecond)
	close(prov.release)

	r1, r2 := <-ch1, <-ch2
	if r1.err != nil || r2.err != nil {
		t.Fatalf("coalesced calls failed: r1=%v r2=%v", r1.err, r2.err)
	}
	if prov.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 backend synthesis call, got %d", prov.calls.Load())
	}
	if r1.hit == r2.hit {
		t.Fatalf("expected exactly one leader (hit=false) and one follower (hit=true), got r1=%v r2=%v", r1.hit, r2.hit)
	}
	telResp, err := tel.Snapshot(ctx)
	if err != nil {
		t.Fatalf("tel.Snapshot: %v", err)
	}
	snap := telResp.CurrentWindow.Providers[ProviderVoicevox]
	if snap.Requests != 2 || snap.CacheHits != 1 {
		t.Fatalf("unexpected telemetry after coalesced flight: %+v", snap)
	}

	// Waiter-refcounted cancellation: canceling 1 of 2 waiters keeps flight alive; canceling all cancels backend.
	provCancel := &blockingRawProvider{
		name:     ProviderVoicevox,
		started:  make(chan SynthesisRequest, 4),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	rCancel := NewRouter(nil, nil, nil, provCancel)
	defer rCancel.Shutdown(ctx)

	reqC := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "キャンセル検証", SpeedScale: 1.0, VolumePercent: 100}
	ctxA, cancelA := context.WithCancel(ctx)
	ctxB, cancelB := context.WithCancel(ctx)
	errA := make(chan error, 1)
	errB := make(chan error, 1)
	go func() { _, _, e := rCancel.Synthesize(ctxA, reqC); errA <- e }()
	<-provCancel.started
	go func() { _, _, e := rCancel.Synthesize(ctxB, reqC); errB <- e }()
	time.Sleep(25 * time.Millisecond)

	cancelA()
	if e := <-errA; !errors.Is(e, context.Canceled) {
		t.Fatalf("expected waiter A canceled, got %v", e)
	}
	select {
	case <-provCancel.canceled:
		t.Fatal("backend flight must NOT cancel while waiter B is still attached")
	case <-time.After(30 * time.Millisecond):
	}
	cancelB()
	if e := <-errB; !errors.Is(e, context.Canceled) {
		t.Fatalf("expected waiter B canceled, got %v", e)
	}
	select {
	case <-provCancel.canceled:
	case <-time.After(time.Second):
		t.Fatal("expected backend flight canceled promptly when all waiters left")
	}
}

func TestRouterCacheAdmissionAndCanonicalVol100Rescale(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	rescaler := &mockOpusRescaler{}
	prov := &blockingRawProvider{
		name:    ProviderVoicevox,
		started: make(chan SynthesisRequest, 4),
		release: make(chan struct{}),
	}
	router := NewRouter(st, nil, []RouterOption{WithRouterOpusRescaler(rescaler), WithSyncCacheWrites()}, prov)
	defer router.Shutdown(ctx)

	// 1. Concurrent misses at VolumePercent=80 and VolumePercent=120 coalesce into ONE vol100 VOICEVOX synthesis!
	req80 := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おつかれ", SpeedScale: 1.0, VolumePercent: 80}
	req120 := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おつかれ", SpeedScale: 1.0, VolumePercent: 120}

	type res struct {
		blob []byte
		hit  bool
		err  error
	}
	c80 := make(chan res, 1)
	c120 := make(chan res, 1)
	go func() { b, h, e := router.Synthesize(ctx, req80); c80 <- res{b, h, e} }()
	firstReq := <-prov.started
	if firstReq.VolumePercent != DefaultVolumePercent {
		t.Fatalf("expected canonical vol100 sent to VOICEVOX, got vol=%d", firstReq.VolumePercent)
	}
	go func() { b, h, e := router.Synthesize(ctx, req120); c120 <- res{b, h, e} }()
	time.Sleep(25 * time.Millisecond)
	close(prov.release)

	r80, r120 := <-c80, <-c120
	if r80.err != nil || r120.err != nil {
		t.Fatalf("cross-volume coalesced synth failed: r80=%v r120=%v", r80.err, r120.err)
	}
	if prov.calls.Load() != 1 {
		t.Fatalf("expected 1 canonical VOICEVOX call across vol80 & vol120 guilds, got %d", prov.calls.Load())
	}
	if bytes.Equal(r80.blob, r120.blob) {
		t.Fatal("expected vol80 and vol120 guilds to receive distinct rescaled blobs")
	}

	// 2. Subsequent guild at VolumePercent=75 hits canonical vol100 cache with 0 backend calls!
	req75 := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おつかれ", SpeedScale: 1.0, VolumePercent: 75}
	b75, hit75, err := router.Synthesize(ctx, req75)
	if err != nil || !hit75 || len(b75) == 0 || prov.calls.Load() != 1 {
		t.Fatalf("expected vol75 cache hit via vol100 rescale: hit=%v calls=%d err=%v", hit75, prov.calls.Load(), err)
	}

	// 3. Long one-off chunk (> 55 runes) skips SQLite cache admission.
	prov2 := &blockingRawProvider{name: ProviderVoicevox}
	router2 := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, prov2)
	defer router2.Shutdown(ctx)

	longText := strings.Repeat("あ", maxCacheableChunkRunes+5)
	longReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: longText, SpeedScale: 1.0, VolumePercent: 100}
	if _, hit, err := router2.Synthesize(ctx, longReq); err != nil || hit {
		t.Fatalf("long chunk synth failed: hit=%v err=%v", hit, err)
	}
	longKey, _ := CacheKeyV3(longReq)
	if cached, err := st.GetAudioCache(ctx, longKey, time.Now()); err != nil || cached != nil {
		t.Fatalf("expected >%d-rune chunk NOT admitted to cache, got entry=%+v err=%v", maxCacheableChunkRunes, cached, err)
	}
}

func TestCacheKeyV3NormalizationQuantizationAndProsodyPreservation(t *testing.T) {
	t.Parallel()
	base := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, SpeedScale: 1.0, PitchScale: 0.0, VolumePercent: 100}
	keyFor := func(text string) string {
		r := base
		r.Text = text
		k, _ := CacheKeyV3(r)
		return k
	}

	// Surface equivalents share the same cache key.
	samePairs := [][2]string{
		{"こんにちは。", "こんにちは"},
		{"こんにちは。。", "こんにちは"},
		{"ﾊﾝｶｸ", "ハンカク"},
		{"１２３", "123"},
		{"OK", "ｏｋ"},
		{"草wwwwww", "草ｗｗｗ"},
		{"草wwww", "草www"},
		{"すごい!", "すごい！！！"},
		{"すごい！", "すごい!"},
		{"マジ?", "マジ？？？"},
		{"マジ？", "マジ?"},
	}
	for _, pair := range samePairs {
		if keyFor(pair[0]) != keyFor(pair[1]) {
			t.Fatalf("expected identical CacheKeyV3 for %q and %q", pair[0], pair[1])
		}
	}

	// Sentence-final prosody markers ('！', '？', '！？') MUST remain strictly distinct!
	distinct := []string{"こんにちは", "こんにちは！", "こんにちは？", "こんにちは！？"}
	for i := range distinct {
		for j := i + 1; j < len(distinct); j++ {
			if keyFor(distinct[i]) == keyFor(distinct[j]) {
				t.Fatalf("prosody collision: %q and %q must have distinct CacheKeyV3 keys", distinct[i], distinct[j])
			}
		}
	}
	// Short laughter counts ('w', 'ww', 'www') stay distinct from each other.
	if keyFor("草w") == keyFor("草www") || keyFor("草ww") == keyFor("草www") {
		t.Fatal("expected single/double 'w' to stay distinct from 'www'")
	}

	// Speed quantization (0.05 step) and pitch quantization (0.5 normalized step).
	rSpd1 := base
	rSpd1.Text = "速度テスト"
	rSpd1.SpeedScale = 1.00
	rSpd2 := rSpd1
	rSpd2.SpeedScale = 1.02
	rSpd3 := rSpd1
	rSpd3.SpeedScale = 1.05
	k1, _ := CacheKeyV3(rSpd1)
	k2, _ := CacheKeyV3(rSpd2)
	k3, _ := CacheKeyV3(rSpd3)
	if k1 != k2 {
		t.Fatal("expected speed 1.00 and 1.02 to share 0.05-quantized cache key")
	}
	if k1 == k3 {
		t.Fatal("expected speed 1.00 and 1.05 to remain distinct")
	}

	rPit1 := base
	rPit1.Text = "ピッチテスト"
	rPit1.PitchScale = 0.0
	rPit2 := rPit1
	rPit2.PitchScale = 0.005 // norm ~0.17 -> rounds to 0.0
	rPit3 := rPit1
	rPit3.PitchScale = 0.015 // norm 0.50 -> rounds to 0.5
	kp1, _ := CacheKeyV3(rPit1)
	kp2, _ := CacheKeyV3(rPit2)
	kp3, _ := CacheKeyV3(rPit3)
	if kp1 != kp2 {
		t.Fatal("expected tiny pitch diff within 0.5 normalized bucket to share cache key")
	}
	if kp1 == kp3 {
		t.Fatal("expected distinct 0.5 normalized pitch buckets to remain distinct")
	}
}

func TestRouterCanonicalVol100RescaleAllProviders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	rescaler := &mockOpusRescaler{}
	vvProv := &blockingRawProvider{name: ProviderVoicevox}
	chibiProv := &blockingRawProvider{name: ProviderChibi}
	ojtProv := &blockingRawProvider{name: ProviderOpenJTalk}
	router := NewRouter(st, nil, []RouterOption{WithRouterOpusRescaler(rescaler), WithSyncCacheWrites()}, vvProv, chibiProv, ojtProv)
	defer router.Shutdown(ctx)

	cases := []struct {
		name string
		req  SynthesisRequest
		prov *blockingRawProvider
	}{
		{"voicevox", SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テスト", SpeedScale: 1.0, VolumePercent: 100}, vvProv},
		{"chibi", SynthesisRequest{Provider: ProviderChibi, VoiceID: "mio", Text: "テスト", SpeedScale: 1.0, VolumePercent: 100}, chibiProv},
		{"openjtalk", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "テスト", SpeedScale: 1.0, VolumePercent: 100}, ojtProv},
	}

	for _, tc := range cases {
		b100, hit1, err := router.Synthesize(ctx, tc.req)
		if err != nil || hit1 || len(b100) == 0 {
			t.Fatalf("%s initial miss failed: hit=%v err=%v", tc.name, hit1, err)
		}
		req75 := tc.req
		req75.VolumePercent = 75
		b75, hit2, err := router.Synthesize(ctx, req75)
		if err != nil || !hit2 || len(b75) == 0 || bytes.Equal(b100, b75) {
			t.Fatalf("%s vol75 canonical cache rescale failed: hit=%v same=%v err=%v", tc.name, hit2, bytes.Equal(b100, b75), err)
		}
		if tc.prov.calls.Load() != 1 {
			t.Fatalf("%s expected 1 backend call across vol100 and vol75, got %d", tc.name, tc.prov.calls.Load())
		}
	}
	if rescaler.calls48k.Load() != 1 {
		t.Fatalf("expected Open JTalk to invoke 48kHz rescaler once, got %d", rescaler.calls48k.Load())
	}
}
