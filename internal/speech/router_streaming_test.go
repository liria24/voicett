package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

// STR-1: streamingRescaleStream.WaitPrebuffer must surface rescale errors instead of returning nil.
func TestStreamingRescaleWaitPrebufferSurfacesRescaleError(t *testing.T) {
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

func BenchmarkStreamFlightAppend(b *testing.B) {
	pkt := make([]byte, 60)
	pkt[0] = 0x78
	now := time.Now()
	nowFn := func() time.Time { return now }

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f := newStreamFlight(context.Background(), func() {}, 40, now, nowFn)
		for range 100 {
			if err := f.appendFrame(pkt); err != nil {
				b.Fatal(err)
			}
		}
		f.markDone(nil)
	}
}

// controlledStreamProvider implements StreamingSpeechProvider for deterministic streaming tests.
type controlledStreamProvider struct {
	name     string
	calls    atomic.Int32
	onStream func(ctx context.Context, req SynthesisRequest, onFrame func([]byte) error) error
}

func (p *controlledStreamProvider) Name() string { return p.name }

func (p *controlledStreamProvider) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	var out bytes.Buffer
	var hdr [4]byte
	err := p.SynthesizeStream(ctx, req, func(frame []byte) error {
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
		out.Write(hdr[:])
		out.Write(frame)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (p *controlledStreamProvider) SynthesizeStream(ctx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
	p.calls.Add(1)
	if p.onStream != nil {
		return p.onStream(ctx, req, onFrame)
	}
	for _, f := range makeDistinctLE32OpusFrames(3) {
		if err := onFrame(f); err != nil {
			return err
		}
	}
	return nil
}

// 6. Multi-guild singleflight streaming coalescing & independent /skip (-race safe).
func TestRouterStreamingMultiGuildCoalescingAndIndependentSkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	slice1Sent := make(chan struct{})
	releaseSlice2 := make(chan struct{})
	allFrames := makeDistinctLE32OpusFrames(10)

	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
			for _, f := range allFrames[:5] {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			close(slice1Sent)
			select {
			case <-releaseSlice2:
			case <-sCtx.Done():
				return sCtx.Err()
			}
			for _, f := range allFrames[5:] {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}

	router := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel), WithSyncCacheWrites()}, prov)
	defer router.Shutdown(ctx)

	req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "マルチギルド合流ストリーミング", VolumePercent: 100}

	ctxA, cancelA := context.WithCancel(WithTelemetryGuildID(ctx, "g-a"))
	streamA, hitA, err := router.SynthesizeStream(ctxA, req)
	if err != nil || hitA {
		t.Fatalf("guild A SynthesizeStream: hit=%v err=%v", hitA, err)
	}
	<-slice1Sent
	if err := streamA.WaitPrebuffer(ctxA, 5); err != nil {
		t.Fatalf("guild A WaitPrebuffer: %v", err)
	}

	// Guild B joins the SAME live flight mid-stream and immediately sees frames 0..4!
	ctxB := WithTelemetryGuildID(ctx, "g-b")
	streamB, hitB, err := router.SynthesizeStream(ctxB, req)
	if err != nil || !hitB {
		t.Fatalf("guild B SynthesizeStream expected coalesced hit=true, got hit=%v err=%v", hitB, err)
	}
	if err := streamB.WaitPrebuffer(ctxB, 5); err != nil {
		t.Fatalf("guild B WaitPrebuffer: %v", err)
	}

	// Guild A skips mid-stream! Upstream must stay alive for Guild B.
	cancelA()
	streamA.Close()
	time.Sleep(25 * time.Millisecond)

	close(releaseSlice2)
	var gotB [][]byte
	for {
		fr, ok, fErr := streamB.TryNextFrame()
		if ok {
			gotB = append(gotB, append([]byte(nil), fr...))
			continue
		}
		if errors.Is(fErr, io.EOF) {
			break
		}
		if fErr != nil {
			t.Fatalf("guild B unexpected stream error after guild A skip: %v", fErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
	streamB.Close()

	if prov.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 backend streaming call across guilds A & B, got %d", prov.calls.Load())
	}
	if len(gotB) != len(allFrames) {
		t.Fatalf("guild B got %d frames, want %d", len(gotB), len(allFrames))
	}
	for i := range allFrames {
		if !bytes.Equal(gotB[i], allFrames[i]) {
			t.Fatalf("guild B frame %d mismatch: got %x want %x", i, gotB[i], allFrames[i])
		}
	}

	snap, err := tel.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrentWindow.Errors != 0 {
		t.Fatalf("expected 0 telemetry errors, got %+v", snap.CurrentWindow)
	}
	if vv := snap.CurrentWindow.Providers[ProviderVoicevox]; vv.Requests != 2 || vv.CacheHits != 1 {
		t.Fatalf("expected Requests=2 CacheHits=1 across coalesced streaming guilds, got %+v", vv)
	}
}

// 7. P2-1 & P2-5: Hybrid VolumePercent != 100 (<=24 runes canonical cache+rescale, >24 runes direct stream) + privacy-safe slow log.
func TestRouterStreamingHybridVolumeAndPrivacySafeSlowLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	var (
		mu       sync.Mutex
		seenReqs []SynthesisRequest
		logBuf   bytes.Buffer
	)
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	rescaler := &mockOpusRescaler{}

	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
			mu.Lock()
			seenReqs = append(seenReqs, req)
			mu.Unlock()
			if sink := metricsSinkFromContext(sCtx); sink != nil {
				sink.LoadMs = 15
				sink.QueryMs = 10
				sink.SynthMs = 200
				sink.OpusMs = 5
				sink.AudioMs = 2000
				sink.SlotHitKnown = true
				sink.SlotHit = true
			}
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}

	var clockNow atomic.Int64
	clockNow.Store(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, clockNow.Load()) }

	router := NewRouter(st, logger, []RouterOption{
		WithRouterOpusRescaler(rescaler),
		WithSyncCacheWrites(),
		WithRouterClock(clock),
	}, prov)
	defer router.Shutdown(ctx)

	// Non-100% streaming miss streams directly at vol80 (low TTFB, 0 rescaler calls)
	// AND persists under the exact-volume cache key for instant repeat hits.
	shortReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう", VolumePercent: 80}
	s1, hit1, err := router.SynthesizeStream(ctx, shortReq)
	if err != nil || hit1 {
		t.Fatalf("short vol80 stream: hit=%v err=%v", hit1, err)
	}
	if err := s1.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("short WaitPrebuffer: %v", err)
	}
	<-s1.UpstreamDone()
	s1.Close()

	mu.Lock()
	if len(seenReqs) != 1 || seenReqs[0].VolumePercent != 80 {
		mu.Unlock()
		t.Fatalf("expected vol80 miss to stream directly at vol80, got %+v", seenReqs)
	}
	mu.Unlock()
	rescaler.mu.Lock()
	rescaleCalls1 := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCalls1 != 0 {
		t.Fatalf("expected 0 rescaler calls on direct vol80 miss, got %d", rescaleCalls1)
	}
	// Repeat request hits exact-volume cache without invoking provider or rescaler.
	s1Hit, hit1Repeat, err := router.SynthesizeStream(ctx, shortReq)
	if err != nil || !hit1Repeat {
		t.Fatalf("expected repeat vol80 exact-volume cache hit, got hit=%v err=%v", hit1Repeat, err)
	}
	s1Hit.Close()

	// Pre-populated canonical vol100 entry is still reused via fast rescale for vol80 guilds.
	canonReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "こんにちは", VolumePercent: 100}
	sCanon, hitCanon, err := router.SynthesizeStream(ctx, canonReq)
	if err != nil || hitCanon {
		t.Fatalf("canonical vol100 seed failed: hit=%v err=%v", hitCanon, err)
	}
	<-sCanon.UpstreamDone()
	sCanon.Close()

	canonVol80 := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "こんにちは", VolumePercent: 80}
	sCanonHit, hitCanonVol80, err := router.SynthesizeStream(ctx, canonVol80)
	if err != nil || !hitCanonVol80 {
		t.Fatalf("expected cross-guild canonical vol100 cache hit for vol80, got hit=%v err=%v", hitCanonVol80, err)
	}
	sCanonHit.Close()
	rescaler.mu.Lock()
	rescaleCallsAfterCanon := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCallsAfterCanon != 1 {
		t.Fatalf("expected 1 rescaler call on cross-guild canonical hit, got %d", rescaleCallsAfterCanon)
	}

	// Long sentence (> maxCacheableChunkRunes = 70 runes) with VolumePercent=80 -> direct vol80 streaming, 0 extra rescaler calls, not cached!
	secretText := "これは秘密の長い発話本文なのでログに絶対出してはいけない七十一文字以上の非常に長いテスト用メッセージとして音声合成キャッシュ上限を超えることを検証する文章です"
	longReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: secretText, VolumePercent: 80}
	s2, hit2, err := router.SynthesizeStream(ctx, longReq)
	if err != nil || hit2 {
		t.Fatalf("long vol80 stream: hit=%v err=%v", hit2, err)
	}
	if err := s2.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("long WaitPrebuffer: %v", err)
	}
	<-s2.UpstreamDone()
	s2.Close()

	mu.Lock()
	if len(seenReqs) != 3 || seenReqs[2].VolumePercent != 80 {
		mu.Unlock()
		t.Fatalf("expected >70-rune vol80 to stream directly at vol80, got %+v", seenReqs)
	}
	mu.Unlock()
	rescaler.mu.Lock()
	rescaleCalls2 := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCalls2 != 1 {
		t.Fatalf("expected NO rescaler call for >70-rune direct stream, got %d", rescaleCalls2)
	}
	longKey, _ := CacheKeyV3(longReq)
	if cached, cErr := st.GetAudioCache(ctx, longKey, clock()); cErr != nil || cached != nil {
		t.Fatalf("expected >70-rune direct vol80 stream NOT cached, got entry=%+v err=%v", cached, cErr)
	}

	// Verify slow synthesis log emits on high TTFB without leaking utterance text!
	provSlow := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
			// Simulate 3s TTFB before first frames arrive.
			clockNow.Add(int64(3 * time.Second))
			if sink := metricsSinkFromContext(sCtx); sink != nil {
				sink.LoadMs = 1200
				sink.QueryMs = 300
				sink.SynthMs = 1500
				sink.AudioMs = 4000
				sink.SlotHitKnown = true
				sink.SlotHit = false
			}
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}
	routerSlow := NewRouter(nil, logger, []RouterOption{WithRouterClock(clock)}, provSlow)
	defer routerSlow.Shutdown(ctx)

	s3, _, err := routerSlow.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: secretText, VolumePercent: 100})
	if err != nil {
		t.Fatalf("slow stream: %v", err)
	}
	if err := s3.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("slow WaitPrebuffer: %v", err)
	}
	<-s3.UpstreamDone()
	s3.Close()

	logged := logBuf.String()
	if !strings.Contains(logged, "slow tts synthesis") {
		t.Fatalf("expected slow tts synthesis warning log, got: %q", logged)
	}
	if strings.Contains(logged, secretText) || strings.Contains(logged, "秘密") {
		t.Fatalf("PRIVACY VIOLATION: utterance text leaked into slow synthesis log: %s", logged)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logged)), &entry); err != nil {
		t.Fatalf("expected valid JSON slow log: %v (%q)", err, logged)
	}
	if _, ok := entry["ttfb_ms"]; !ok {
		t.Fatalf("expected ttfb_ms attribute in slow log: %+v", entry)
	}
}

// 9. Neon XHigh audit regressions: C1 (AfterFunc race), H1 (non-100% volume pre-commit drain),
// H2 (default RPC timeout), H3 (follower guild audio_ms & mid-stream error), M1 (3-index slice cap),
// M3 (no Chunk 1 prefetch on Chunk 0 upstream error), M4 (partial SynthMs subtracts SemWait/Spawn),
// L1 (Open JTalk 2s prefetch lead), L2 (0ms TTFB), L4 (buffered missing trailer).
func TestRouterStreamingEdgeCasesAndCoalescing(t *testing.T) {
	t.Parallel()
	t.Run("C1_afterfunc_concurrent_cancel_and_close_race_free", func(t *testing.T) {
		r := NewRouter(nil, nil, nil)
		defer r.Shutdown(context.Background())

		for i := range 64 {
			ctx, cancel := context.WithCancel(context.Background())
			f := newStreamFlight(context.Background(), func() {}, 10, time.Now(), time.Now)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				cancel()
			}()
			var st OpusStream
			if i%2 == 0 {
				st = newFlightStreamReader(r, ctx, "k", f, nil)
			} else {
				st = newRescaledFlightStream(r, ctx, resolvedRoute{flightKey: "k", start: time.Now()}, f, false)
			}
			st.Close()
			wg.Wait()
		}
	})

	t.Run("H1_non100_volume_pre_commit_drain_cancels_and_requeues", func(t *testing.T) {
		ctx := context.Background()
		synthStarted := make(chan struct{})
		synthCanceled := make(chan struct{})

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				close(synthStarted)
				<-sCtx.Done()
				close(synthCanceled)
				return sCtx.Err()
			},
		}

		// Verify BOTH rescaledFlightStream (non-streaming provider + batch rescaler) AND
		// streamingRescaleStream (streaming provider + streaming rescaler) cancel and requeue cleanly.
		runDrainCase := func(t *testing.T, guildID snowflake.ID, prov SpeechProvider, rescaler OpusRescaler) {
			t.Helper()
			tSt, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer tSt.Close(ctx)
			tTel := NewTelemetryCollector(TelemetryCollectorConfig{Store: tSt})
			router := NewRouter(tSt, nil, []RouterOption{
				WithRouterTelemetry(tTel),
				WithRouterOpusRescaler(rescaler),
			}, prov)
			defer router.Shutdown(ctx)

			p := NewPipeline(router, nil)
			p.silenceFn = func() time.Duration { return 0 }
			p.drainTailFn = func() time.Duration { return 0 }

			conn := &handoffFakeVoiceConn{}
			mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
			p.SetVoiceManager(mgr, snowflake.ID(999))

			ready := make(chan error, 1)
			_ = p.Join(ctx, guildID, guildID+1, guildID+2, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
			<-ready

			_, _ = p.EnqueueTextWithMessageID(guildID, guildID+2, 8601, "おはよう", SynthesisRequest{
				Provider:      prov.Name(),
				StyleID:       3,
				VoiceID:       "mio",
				VolumePercent: 80,
			}, nil, 90, true)
			<-synthStarted

			p.BeginDrain()
			select {
			case <-synthCanceled:
			case <-time.After(time.Second):
				t.Fatal("H1 regression: BeginDrain did not cancel non-100% synthesis")
			}

			wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
			defer wCancel()
			if err := p.WaitDrain(wCtx); err != nil {
				t.Fatalf("WaitDrain: %v", err)
			}

			snaps := p.SnapshotForHandoff()
			if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 1 || snaps[0].PendingUtterances[0].MessageID != 8601 {
				t.Fatalf("expected unstarted vol80 task requeued for handoff, got %+v", snaps)
			}
			telSnap, err := tTel.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if telSnap.CurrentWindow.Errors != 0 {
				t.Fatalf("expected 0 telemetry errors on pre-commit vol80 drain, got %+v", telSnap.CurrentWindow)
			}
			p.ShutdownForHandoff(ctx)
		}

		// Case A: streamingRescaleStream (VOICEVOX streaming provider + StreamingOpusRescaler).
		sResc := &mockStreamingOpusRescaler{}
		runDrainCase(t, snowflake.ID(760), prov, sResc)
		if open := sResc.openHandles.Load(); open != 0 {
			t.Fatalf("H1 regression: streamingRescaleStream leaked rescaler handle on BeginDrain: open=%d", open)
		}

		// Case B: rescaledFlightStream (Chibi non-streaming provider + batch rescaler).
		synthStarted = make(chan struct{})
		synthCanceled = make(chan struct{})
		rawProv := &callbackProvider{
			name: ProviderChibi,
			fn: func(sCtx context.Context, _ SynthesisRequest) ([]byte, error) {
				close(synthStarted)
				<-sCtx.Done()
				close(synthCanceled)
				return nil, sCtx.Err()
			},
		}
		runDrainCase(t, snowflake.ID(770), rawProv, &mockOpusRescaler{})
	})

	t.Run("H2_default_timeout_and_fallback_direct_deadline", func(t *testing.T) {
		ctx, cancel := withDefaultTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected withDefaultTimeout to attach deadline to deadline-less ctx")
		}

		// Verify rescaleOrFallbackDirect passes a deadlined context to SynthesizeRaw.
		var sawDeadline atomic.Bool
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				if _, ok := sCtx.Deadline(); ok {
					sawDeadline.Store(true)
				}
				return onFrame([]byte{0x01, 0x02})
			},
		}
		failingRescaler := &mockOpusRescaler{err: errors.New("decode failure")}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(failingRescaler)}, prov)
		defer router.Shutdown(context.Background())

		route := resolvedRoute{
			norm:     SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テスト", VolumePercent: 80},
			provider: prov,
		}
		blob := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
		if _, _, err := router.rescaleOrFallbackDirect(context.Background(), route, blob, false); err != nil {
			t.Fatalf("rescaleOrFallbackDirect: %v", err)
		}
		if !sawDeadline.Load() {
			t.Fatal("H2 regression: rescaleOrFallbackDirect called SynthesizeRaw without a deadline")
		}
	})

	t.Run("H3_follower_guild_audio_ms_and_midstream_error_accuracy", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st, Now: clock})

		// Sub-case A: Clean completion records follower GuildUsageDaily.AudioMsSum > 0.
		slice1 := make(chan struct{})
		release2 := make(chan struct{})
		provOK := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range makeDistinctLE32OpusFrames(4) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(slice1)
				<-release2
				for _, f := range makeDistinctLE32OpusFrames(6) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}
		routerOK := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel), WithRouterClock(clock)}, provOK)
		defer routerOK.Shutdown(ctx)

		reqOK := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォロワー成功計測", VolumePercent: 100}
		sA, _, err := routerOK.SynthesizeStream(WithTelemetryGuildID(ctx, "g-lead"), reqOK)
		if err != nil {
			t.Fatal(err)
		}
		<-slice1
		sB, hitB, err := routerOK.SynthesizeStream(WithTelemetryGuildID(ctx, "g-follow"), reqOK)
		if err != nil || !hitB {
			t.Fatalf("expected follower join hitB=true, got hit=%v err=%v", hitB, err)
		}
		if err := sB.WaitPrebuffer(ctx, 4); err != nil {
			t.Fatalf("follower WaitPrebuffer: %v", err)
		}
		close(release2)
		for {
			_, ok, fErr := sB.TryNextFrame()
			if ok {
				continue
			}
			if errors.Is(fErr, io.EOF) {
				break
			}
			if fErr != nil {
				t.Fatalf("follower unexpected err: %v", fErr)
			}
			time.Sleep(2 * time.Millisecond)
		}
		sA.Close()
		sB.Close()

		if err := tel.FlushWindow(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := st.QueryGuildUsageSince(ctx, "2026-12-25")
		if err != nil {
			t.Fatal(err)
		}
		var followAudioMs int64
		for _, row := range rows {
			if row.GuildID == "g-follow" {
				followAudioMs = row.AudioMsSum
			}
		}
		if followAudioMs != 10*opusFrameDurationMs {
			t.Fatalf("H3 regression: follower GuildUsageDaily.AudioMsSum=%d, want %d", followAudioMs, 10*opusFrameDurationMs)
		}

		// Sub-case B: Mid-stream error after follower WaitPrebuffer must record Errors=1, CacheHits=0 (NOT CacheHits=1).
		telErr := NewTelemetryCollector(TelemetryCollectorConfig{Store: st, Now: clock})
		failSlice1 := make(chan struct{})
		triggerFail := make(chan struct{})
		provFail := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range makeDistinctLE32OpusFrames(4) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(failSlice1)
				<-triggerFail
				return io.ErrUnexpectedEOF
			},
		}
		routerFail := NewRouter(nil, nil, []RouterOption{WithRouterTelemetry(telErr), WithRouterClock(clock)}, provFail)
		defer routerFail.Shutdown(ctx)

		reqFail := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォロワー途中失敗", VolumePercent: 100}
		fA, _, err := routerFail.SynthesizeStream(WithTelemetryGuildID(ctx, "g-lead2"), reqFail)
		if err != nil {
			t.Fatal(err)
		}
		<-failSlice1
		fB, hitB2, err := routerFail.SynthesizeStream(WithTelemetryGuildID(ctx, "g-follow2"), reqFail)
		if err != nil || !hitB2 {
			t.Fatalf("expected follower join, got hit=%v err=%v", hitB2, err)
		}
		if err := fB.WaitPrebuffer(ctx, 4); err != nil {
			t.Fatalf("follower WaitPrebuffer: %v", err)
		}
		close(triggerFail)
		var gotErr error
		for {
			_, ok, fErr := fB.TryNextFrame()
			if ok {
				continue
			}
			if fErr != nil {
				gotErr = fErr
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		fA.Close()
		fB.Close()
		if !errors.Is(gotErr, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF on follower drain, got %v", gotErr)
		}
		snap, err := telErr.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vv := snap.CurrentWindow.Providers[ProviderVoicevox]
		if vv.Errors != 2 || vv.CacheHits != 0 {
			t.Fatalf("H3 regression: expected leader+follower Errors=2 CacheHits=0 on mid-stream failure, got %+v", vv)
		}
	})

	t.Run("M1_try_next_frame_returns_capacity_capped_slices", func(t *testing.T) {
		frames := makeDistinctLE32OpusFrames(3)
		blob := encodeLE32Frames(frames)

		rs := newReadyOpusStream(blob, time.Now())
		fr, ok, err := rs.TryNextFrame()
		if err != nil || !ok || cap(fr) != len(fr) {
			t.Fatalf("readyOpusStream cap=%d len=%d ok=%v err=%v", cap(fr), len(fr), ok, err)
		}

		f := newStreamFlight(context.Background(), func() {}, 20, time.Now(), time.Now)
		_ = f.appendFrame(frames[0])
		_ = f.appendFrame(frames[1])
		r := NewRouter(nil, nil, nil)
		rd := newFlightStreamReader(r, context.Background(), "cap", f, nil)
		defer rd.Close()
		ffr, ok, err := rd.TryNextFrame()
		if err != nil || !ok || cap(ffr) != len(ffr) {
			t.Fatalf("flightStreamReader cap=%d len=%d ok=%v err=%v", cap(ffr), len(ffr), ok, err)
		}

		utt := newUtteranceOpusProvider(blob)
		ufr, err := utt.ProvideOpusFrame()
		if err != nil || cap(ufr) != len(ufr) {
			t.Fatalf("utteranceOpusProvider cap=%d len=%d err=%v", cap(ufr), len(ufr), err)
		}
	})

	t.Run("M3_chunk0_midstream_error_skips_chunk1_prefetch", func(t *testing.T) {
		ctx := context.Background()
		var chunk1Calls atomic.Int32
		chunk0Prebuffered := make(chan struct{})
		triggerChunk0Err := make(chan struct{})
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				if req.Text == "chunk1" {
					chunk1Calls.Add(1)
					return onFrame([]byte{0x01, 0x02})
				}
				// Emit 8 frames (160ms playback) so chunk0 passes prebuffer (4) and enters waitChunkPlayback
				// with remaining frames still queued while we trigger the mid-stream upstream error.
				for _, fr := range makeDistinctLE32OpusFrames(8) {
					if err := onFrame(fr); err != nil {
						return err
					}
				}
				close(chunk0Prebuffered)
				select {
				case <-triggerChunk0Err:
				case <-sCtx.Done():
					return sCtx.Err()
				}
				return io.ErrUnexpectedEOF
			},
		}
		router := NewRouter(nil, nil, nil, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 0 }
		p.prebufferFrames = 4

		sCtx, sCancel := context.WithCancel(ctx)
		defer sCancel()
		sessStream := newSessionOpusProvider()
		go func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-sCtx.Done():
					return
				case <-ticker.C:
					_, _ = sessStream.ProvideOpusFrame()
				}
			}
		}()
		sess := &guildSession{
			guildID: 765,
			queue:   NewGuildQueue(MaxGuildQueueSize),
			ctx:     sCtx,
			cancel:  sCancel,
			stream:  sessStream,
		}
		go func() {
			<-chunk0Prebuffered
			for sCtx.Err() == nil && !sessStream.HasUtterance() {
				time.Sleep(2 * time.Millisecond)
			}
			close(triggerChunk0Err)
		}()
		err := p.playOne(sCtx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:  []string{"chunk0", "chunk1"},
		})
		if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "stream playback") {
			t.Fatalf("expected chunk0 stream playback mid-stream error, got %v", err)
		}
		if got := chunk1Calls.Load(); got != 0 {
			t.Fatalf("M3 regression: chunk1 prefetch should NOT run after chunk0 upstream error, got %d calls", got)
		}
	})

	t.Run("M4_partial_synth_ms_subtracts_sem_wait_and_spawn", func(t *testing.T) {
		ctx := context.Background()
		tel := NewTelemetryCollector(TelemetryCollectorConfig{})
		router := NewRouter(nil, nil, []RouterOption{WithRouterTelemetry(tel)})
		defer router.Shutdown(ctx)

		fCtx, fCancel := context.WithCancel(ctx)
		fCancel()
		f := newStreamFlight(fCtx, fCancel, 20, time.Now(), time.Now)
		f.canceledByWaiters.Store(true)
		f.prebufferReached.Store(true)

		sink := &SynthesisMetrics{
			LoadMs:    500,
			SemWaitMs: 300,
			SpawnMs:   400,
			Streamed:  true,
			TTFBKnown: true,
			TTFBMs:    0,
		}
		route := resolvedRoute{
			guildID:  "g-m4",
			synthReq: SynthesisRequest{Provider: ProviderVoicevox},
		}
		router.recordFlightTelemetry(route, f, sink, nil, 10, 1500, io.ErrUnexpectedEOF)
		snap, err := tel.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vv := snap.CurrentWindow.Providers[ProviderVoicevox]
		// wallMs(1500) - load(500) - semWait(300) - spawn(400) = 300ms
		if vv.Errors != 0 || vv.SynthMsSum != 300 || vv.P50Ms != 10 {
			t.Fatalf("M4/L2 regression: expected Errors=0 SynthMsSum=300 P50Ms=10 (0ms TTFB bucket), got %+v", vv)
		}
	})

	t.Run("L1_L4_openjtalk_prefetch_lead_and_buffered_missing_trailer", func(t *testing.T) {
		if lead := prefetchLeadForChunk(ProviderOpenJTalk, true, strings.Repeat("あ", 90), 1.0); lead != chunkPrefetchLead {
			t.Fatalf("L1 regression: Open JTalk prefetch lead=%s, want %s", lead, chunkPrefetchLead)
		}
		if lead := prefetchLeadForChunk(ProviderChibi, true, strings.Repeat("あ", 90), 1.0); lead <= chunkPrefetchLead {
			t.Fatalf("expected Chibi dynamic prefetch lead > %s for 90 runes, got %s", chunkPrefetchLead, lead)
		}

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"application/x-opus-le32"},
					"Trailer":      {"X-VV-Audio-Ms"},
				},
				Trailer: http.Header{"X-Vv-Audio-Ms": nil},
				Body:    io.NopCloser(bytes.NewReader(body)),
				Request: r,
			}, nil
		})
		hc := &http.Client{Transport: rt}
		vv := NewVoicevoxClient("http://127.0.0.1:1", nil, nil, WithVoicevoxHTTPClient(hc))
		if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{StyleID: 3, Text: "テスト"}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("L4 regression: expected io.ErrUnexpectedEOF from postUDSTTS on missing trailer, got %v", err)
		}
	})
}

type mockStreamingOpusRescaler struct {
	mu              sync.Mutex
	batchCalls24k   int
	batchCalls48k   int
	streamCalls24k  int
	streamCalls48k  int
	openHandles     atomic.Int32
	batchErr        error
	initErr         error
	frameErrOnIndex int // 1-indexed; 0 = no error
	frameErr        error
	flushErr        error
	zeroOutOnIndex  int  // 1-indexed; emits 0 packets (simulates <20ms packet accumulation)
	splitEveryFrame bool // emits 2 packets per input packet
	emitFlushPkt    bool // emits 1 extra packet on Flush
}

type mockFrameRescalerHandle struct {
	parent *mockStreamingOpusRescaler
	tag    byte
	calls  int
	closed atomic.Bool
}

func (m *mockStreamingOpusRescaler) xorLE32(blob []byte, gainRatio float64) ([]byte, error) {
	m.mu.Lock()
	bErr := m.batchErr
	m.mu.Unlock()
	if bErr != nil {
		return nil, bErr
	}
	tag := byte(int(gainRatio * 100))
	out := make([]byte, len(blob))
	copy(out, blob)
	for pos := 0; pos+4 <= len(out); {
		n := int(binary.LittleEndian.Uint32(out[pos : pos+4]))
		pos += 4
		if pos+n > len(out) {
			break
		}
		if n > 0 {
			out[pos] ^= tag
		}
		pos += n
	}
	return out, nil
}

func (m *mockStreamingOpusRescaler) RescaleOpusMono(blob []byte, sampleRate int, gainRatio float64) ([]byte, error) {
	m.mu.Lock()
	if sampleRate == ExpectedSampleRate {
		m.batchCalls48k++
	} else {
		m.batchCalls24k++
	}
	m.mu.Unlock()
	return m.xorLE32(blob, gainRatio)
}

func (m *mockStreamingOpusRescaler) counts() (batch24, batch48, stream24, stream48 int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.batchCalls24k, m.batchCalls48k, m.streamCalls24k, m.streamCalls48k
}

func (m *mockStreamingOpusRescaler) NewFrameRescalerMono(sampleRate int, gainRatio float64) (OpusFrameRescaler, error) {
	m.mu.Lock()
	if sampleRate == ExpectedSampleRate {
		m.streamCalls48k++
	} else {
		m.streamCalls24k++
	}
	initErr := m.initErr
	m.mu.Unlock()
	if initErr != nil {
		return nil, initErr
	}
	m.openHandles.Add(1)
	return &mockFrameRescalerHandle{
		parent: m,
		tag:    byte(int(gainRatio * 100)),
	}, nil
}

func (h *mockFrameRescalerHandle) RescaleFrame(pkt []byte) ([][]byte, error) {
	if h.closed.Load() {
		return nil, errors.New("mock frame rescaler closed")
	}
	h.calls++
	h.parent.mu.Lock()
	errIdx := h.parent.frameErrOnIndex
	errVal := h.parent.frameErr
	zeroIdx := h.parent.zeroOutOnIndex
	split := h.parent.splitEveryFrame
	h.parent.mu.Unlock()
	if errIdx > 0 && h.calls == errIdx {
		return nil, errVal
	}
	if zeroIdx > 0 && h.calls == zeroIdx {
		return nil, nil
	}
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	if len(cp) > 0 {
		cp[0] ^= h.tag
	}
	if split {
		cp2 := make([]byte, len(cp))
		copy(cp2, cp)
		if len(cp2) > 0 {
			cp2[len(cp2)-1] ^= 0x55
		}
		return [][]byte{cp, cp2}, nil
	}
	return [][]byte{cp}, nil
}

func (h *mockFrameRescalerHandle) Flush() ([]byte, error) {
	if h.closed.Load() {
		return nil, nil
	}
	h.parent.mu.Lock()
	fErr := h.parent.flushErr
	emit := h.parent.emitFlushPkt
	h.parent.mu.Unlock()
	if fErr != nil {
		return nil, fErr
	}
	if !emit {
		return nil, nil
	}
	return []byte{0xFE, h.tag}, nil
}

func (h *mockFrameRescalerHandle) Close() {
	if h.closed.CompareAndSwap(false, true) {
		h.parent.openHandles.Add(-1)
	}
}

func drainOpusStream(t *testing.T, st OpusStream) ([][]byte, error) {
	t.Helper()
	var out [][]byte
	for {
		fr, ok, err := st.TryNextFrame()
		if ok {
			out = append(out, fr)
			continue
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		select {
		case <-st.UpstreamDone():
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestRouterStreamingCanonicalVolumeFullSharingAndLowLatency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("vol75_miss_commits_before_eof_and_shares_vol100_cache_bidirectionally", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		rescaler := &mockStreamingOpusRescaler{}
		batch1Done := make(chan struct{})
		releaseTail := make(chan struct{})
		var seenReqs []SynthesisRequest
		var mu sync.Mutex
		frames6 := makeDistinctLE32OpusFrames(6)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				mu.Lock()
				seenReqs = append(seenReqs, req)
				mu.Unlock()
				for _, f := range frames6[:3] {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(batch1Done)
				<-releaseTail
				for _, f := range frames6[3:] {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}

		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, prov)
		defer router.Shutdown(ctx)

		// 1. vol=75% miss synthesizes canonical vol=100% AND commits at 3 frames BEFORE upstream EOF!
		s75, hit75, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 75,
		})
		if err != nil || hit75 {
			t.Fatalf("vol75 miss: hit=%v err=%v", hit75, err)
		}
		<-batch1Done
		if err := s75.WaitPrebuffer(ctx, 3); err != nil {
			t.Fatalf("vol75 WaitPrebuffer must commit before upstream EOF: %v", err)
		}
		select {
		case <-s75.UpstreamDone():
			t.Fatal("expected upstream still running when vol75 WaitPrebuffer committed")
		default:
		}
		close(releaseTail)
		got75, err := drainOpusStream(t, s75)
		s75.Close()
		if err != nil || len(got75) != 6 {
			t.Fatalf("vol75 frames=%d err=%v, want 6", len(got75), err)
		}
		if got75[0][0] != (frames6[0][0] ^ 75) {
			t.Fatalf("expected frame 0 rescaled with vol75 tag, got %#x want %#x", got75[0][0], frames6[0][0]^75)
		}
		mu.Lock()
		if len(seenReqs) != 1 || seenReqs[0].VolumePercent != DefaultVolumePercent {
			mu.Unlock()
			t.Fatalf("expected canonical vol100 backend request, got %+v", seenReqs)
		}
		mu.Unlock()

		// 2. Subsequent vol=100% guild gets instant cache hit populated by the vol=75% guild!
		s100, hit100, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 100,
		})
		if err != nil || !hit100 {
			t.Fatalf("expected vol100 hit from vol75-populated canonical cache: hit=%v err=%v", hit100, err)
		}
		got100, err := drainOpusStream(t, s100)
		s100.Close()
		if err != nil || len(got100) != 6 || !bytes.Equal(got100[0], frames6[0]) {
			t.Fatalf("vol100 cached playback mismatch: len=%d err=%v", len(got100), err)
		}

		// 3. Subsequent vol=130% guild gets instant batch-rescaled cache hit (0 synth calls, 0 pinned streaming handles)!
		s130, hit130, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 130,
		})
		if err != nil || !hit130 {
			t.Fatalf("expected vol130 hit from canonical cache: hit=%v err=%v", hit130, err)
		}
		got130, err := drainOpusStream(t, s130)
		s130.Close()
		if err != nil || len(got130) != 6 || got130[0][0] != (frames6[0][0]^130) {
			t.Fatalf("vol130 cached stream mismatch: len=%d err=%v", len(got130), err)
		}

		b24, _, s24, _ := rescaler.counts()
		if b24 != 1 || s24 != 1 {
			t.Fatalf("expected 1 batch rescale (vol130 cache hit) and 1 streaming rescaler (vol75 miss), got batch=%d stream=%d", b24, s24)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
		mu.Lock()
		totalSynth := len(seenReqs)
		mu.Unlock()
		if totalSynth != 1 {
			t.Fatalf("expected exactly 1 backend synthesis across vol75/vol100/vol130, got %d", totalSynth)
		}
	})

	t.Run("concurrent_vol75_vol100_vol125_coalesce_single_flight", func(t *testing.T) {
		rescaler := &mockStreamingOpusRescaler{}
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		frames4 := makeDistinctLE32OpusFrames(4)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				calls.Add(1)
				if req.VolumePercent != DefaultVolumePercent {
					return fmt.Errorf("unexpected non-canonical volume %d", req.VolumePercent)
				}
				for _, f := range frames4[:2] {
					_ = onFrame(f)
				}
				close(started)
				<-release
				for _, f := range frames4[2:] {
					_ = onFrame(f)
				}
				return nil
			},
		}

		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		s75, j75, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 75})
		if err != nil || j75 {
			t.Fatalf("leader vol75: joined=%v err=%v", j75, err)
		}
		<-started
		s100, j100, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 100})
		if err != nil || !j100 {
			t.Fatalf("follower vol100 expected joined=true, got joined=%v err=%v", j100, err)
		}
		s125, j125, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 125})
		if err != nil || !j125 {
			t.Fatalf("follower vol125 expected joined=true, got joined=%v err=%v", j125, err)
		}

		// All 3 commit BEFORE upstream finishes!
		for _, st := range []OpusStream{s75, s100, s125} {
			if err := st.WaitPrebuffer(ctx, 2); err != nil {
				t.Fatalf("WaitPrebuffer failed: %v", err)
			}
		}
		close(release)

		f75, err1 := drainOpusStream(t, s75)
		f100, err2 := drainOpusStream(t, s100)
		f125, err3 := drainOpusStream(t, s125)
		s75.Close()
		s100.Close()
		s125.Close()

		if err1 != nil || err2 != nil || err3 != nil || len(f75) != 4 || len(f100) != 4 || len(f125) != 4 {
			t.Fatalf("unexpected drain results: errs=(%v,%v,%v) lens=(%d,%d,%d)", err1, err2, err3, len(f75), len(f100), len(f125))
		}
		if bytes.Equal(f75[0], f100[0]) || bytes.Equal(f125[0], f100[0]) || bytes.Equal(f75[0], f125[0]) {
			t.Fatal("expected distinct volume outputs across vol75, vol100, and vol125")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced synthesis across 3 volumes, got %d", got)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
	})

	t.Run("corrupt_cached_vol100_blob_falls_back_to_direct_synthesis", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		// Seed a corrupt canonical vol100 entry in audio_cache.db.
		canonReq := NormalizeRequest(SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "破損キャッシュテスト", VolumePercent: 100})
		canonKey, canonHash := CacheKeyV3(canonReq)
		if err := st.PutAudioCache(ctx, store.AudioCacheEntry{
			CacheKey: canonKey,
			Provider: ProviderVoicevox,
			TextHash: canonHash,
			OpusBlob: encodeLE32Frames([][]byte{{0xFF, 0xFF, 0xFF}}),
		}, DefaultTTSCacheMaxBytes); err != nil {
			t.Fatal(err)
		}

		// Batch rescale fails on the corrupt cached blob -> Router must fall back cleanly to direct synthesis!
		rescaler := &mockStreamingOpusRescaler{batchErr: errors.New("corrupt opus payload")}
		var directVol int
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				directVol = req.VolumePercent
				return onFrame([]byte{0x42, 0x43})
			},
		}
		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, prov)
		defer router.Shutdown(ctx)

		s75, hit75, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "破損キャッシュテスト", VolumePercent: 75,
		})
		if err != nil || hit75 {
			t.Fatalf("expected fallback miss on corrupt cache hit, got hit=%v err=%v", hit75, err)
		}
		got, err := drainOpusStream(t, s75)
		s75.Close()
		if err != nil || len(got) != 1 || directVol != 75 {
			t.Fatalf("expected direct vol75 fallback playback after corrupt cache, got len=%d vol=%d err=%v", len(got), directVol, err)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak: open=%d", open)
		}
	})

	t.Run("midstream_rescale_and_flush_errors_record_follower_and_leader_telemetry", func(t *testing.T) {
		frames3 := makeDistinctLE32OpusFrames(3)

		// 1. Coalesced follower RescaleFrame failure must record Errors=1, CacheHits=0 (NOT false success).
		telF := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescF := &mockStreamingOpusRescaler{frameErrOnIndex: 2, frameErr: errors.New("follower decode err")}
		startedF := make(chan struct{})
		releaseF := make(chan struct{})
		provF := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame(frames3[0])
				close(startedF)
				<-releaseF
				_ = onFrame(frames3[1])
				_ = onFrame(frames3[2])
				return nil
			},
		}
		routerF := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telF),
			WithRouterOpusRescaler(rescF),
		}, provF)
		defer routerF.Shutdown(ctx)

		sLead, _, err := routerF.SynthesizeStream(WithTelemetryGuildID(ctx, "1"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テレメトリ検証", VolumePercent: 100})
		if err != nil {
			t.Fatal(err)
		}
		<-startedF
		sFoll, joined, err := routerF.SynthesizeStream(WithTelemetryGuildID(ctx, "2"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テレメトリ検証", VolumePercent: 75})
		if err != nil || !joined {
			t.Fatalf("expected joined follower, got joined=%v err=%v", joined, err)
		}
		close(releaseF)
		if err := sFoll.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatal(err)
		}
		_, fErr := drainOpusStream(t, sFoll)
		sFoll.Close()
		_, _ = drainOpusStream(t, sLead)
		sLead.Close()
		<-sLead.UpstreamDone()
		if fErr == nil {
			t.Fatal("expected follower RescaleFrame error")
		}
		snapF, err := telF.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vvF := snapF.CurrentWindow.Providers[ProviderVoicevox]
		if vvF.Errors != 1 || vvF.CacheHits != 0 {
			t.Fatalf("H2 regression: follower rescale failure must record Errors=1 CacheHits=0, got %+v", vvF)
		}

		// 2. Coalesced follower Flush() failure must ALSO record Errors=1, CacheHits=0.
		telFl := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescFl := &mockStreamingOpusRescaler{flushErr: errors.New("follower flush err")}
		startedFl := make(chan struct{})
		releaseFl := make(chan struct{})
		provFl := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame(frames3[0])
				close(startedFl)
				<-releaseFl
				return nil
			},
		}
		routerFl := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telFl),
			WithRouterOpusRescaler(rescFl),
		}, provFl)
		defer routerFl.Shutdown(ctx)

		sL2, _, _ := routerFl.SynthesizeStream(WithTelemetryGuildID(ctx, "1"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フラッシュ検証", VolumePercent: 100})
		<-startedFl
		sF2, j2, _ := routerFl.SynthesizeStream(WithTelemetryGuildID(ctx, "2"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フラッシュ検証", VolumePercent: 75})
		if !j2 {
			t.Fatal("expected joined=true")
		}
		close(releaseFl)
		_ = sF2.WaitPrebuffer(ctx, 1)
		_, flErr := drainOpusStream(t, sF2)
		sF2.Close()
		_, _ = drainOpusStream(t, sL2)
		sL2.Close()
		<-sL2.UpstreamDone()
		if flErr == nil {
			t.Fatal("expected follower Flush error")
		}
		snapFl, _ := telFl.Snapshot(ctx)
		vvFl := snapFl.CurrentWindow.Providers[ProviderVoicevox]
		if vvFl.Errors != 1 || vvFl.CacheHits != 0 {
			t.Fatalf("H2 regression: follower flush failure must record Errors=1 CacheHits=0, got %+v", vvFl)
		}

		// 3. Sole leader RescaleFrame failure must record Errors=1 (not masked as benign cancel).
		telL := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescL := &mockStreamingOpusRescaler{frameErrOnIndex: 1, frameErr: errors.New("leader decode err")}
		provL := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range frames3 {
					_ = onFrame(f)
				}
				return nil
			},
		}
		routerL := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telL),
			WithRouterOpusRescaler(rescL),
		}, provL)
		defer routerL.Shutdown(ctx)

		sOnly, _, err := routerL.SynthesizeStream(WithTelemetryGuildID(ctx, "9"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "単独リーダー検証", VolumePercent: 75})
		if err != nil {
			t.Fatal(err)
		}
		_ = sOnly.WaitPrebuffer(ctx, 1)
		_, lErr := drainOpusStream(t, sOnly)
		sOnly.Close()
		<-sOnly.UpstreamDone()
		if lErr == nil {
			t.Fatal("expected leader RescaleFrame error")
		}
		snapL, _ := telL.Snapshot(ctx)
		vvL := snapL.CurrentWindow.Providers[ProviderVoicevox]
		if vvL.Errors != 1 {
			t.Fatalf("H2 regression: sole leader rescale failure must record Errors=1, got %+v", vvL)
		}
		if rescF.openHandles.Load() != 0 || rescFl.openHandles.Load() != 0 || rescL.openHandles.Load() != 0 {
			t.Fatal("rescaler handle leak after rescale/flush errors")
		}
	})

	t.Run("nonstreaming_openjtalk_and_boosted_vol75_behavior", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		rescaler := &mockStreamingOpusRescaler{}
		ojtProv := &blockingRawProvider{name: ProviderOpenJTalk}
		var vvReqs []SynthesisRequest
		var vvMu sync.Mutex
		vvProv := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				vvMu.Lock()
				vvReqs = append(vvReqs, req)
				vvMu.Unlock()
				return onFrame([]byte{0x09, 0x0A})
			},
		}
		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, ojtProv, vvProv)
		defer router.Shutdown(ctx)

		// Open JTalk (!isStreamProv) miss uses rescaledFlightStream (batch rescale, 0 streaming handles pinned).
		sOJT, hitOJT, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "おはよう", VolumePercent: 60})
		if err != nil || hitOJT {
			t.Fatalf("ojt vol60 miss: hit=%v err=%v", hitOJT, err)
		}
		if err := sOJT.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatalf("ojt WaitPrebuffer: %v", err)
		}
		gotOJT, err := drainOpusStream(t, sOJT)
		sOJT.Close()
		if err != nil || len(gotOJT) == 0 {
			t.Fatalf("ojt drain: len=%d err=%v", len(gotOJT), err)
		}
		_, b48, _, s48 := rescaler.counts()
		if b48 != 1 || s48 != 0 {
			t.Fatalf("M1: expected Open JTalk non-streaming miss to use batch rescale (1) and 0 streaming handles, got batch=%d stream=%d", b48, s48)
		}

		// Boosted >=21 runes + vol=75% bypasses canonical cache and streams directly without pinning rescaler.
		boostText := "これはバースト加速が適用される二十一文字以上の発話テスト文章です"
		sBoost, hitBoost, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: boostText, VolumePercent: 75, SpeedBoostMultiplier: 1.3,
		})
		if err != nil || hitBoost {
			t.Fatalf("boosted vol75: hit=%v err=%v", hitBoost, err)
		}
		_, err = drainOpusStream(t, sBoost)
		sBoost.Close()
		if err != nil {
			t.Fatalf("boosted drain: %v", err)
		}
		vvMu.Lock()
		if len(vvReqs) != 1 || vvReqs[0].VolumePercent != 75 || vvReqs[0].SpeedScale <= 1.0 {
			vvMu.Unlock()
			t.Fatalf("expected boosted vol75 direct synthesis, got %+v", vvReqs)
		}
		vvMu.Unlock()
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak: open=%d", open)
		}
	})

	t.Run("underrun_after_zero_output_and_concurrent_close_cancel_race", func(t *testing.T) {
		// 1. Temporary underrun after 0-output RescaleFrame returns (nil, false, nil) without stalling.
		rescaler := &mockStreamingOpusRescaler{zeroOutOnIndex: 1}
		f1Sent := make(chan struct{})
		releaseF2 := make(chan struct{})
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame([]byte{0x01, 0x02})
				close(f1Sent)
				<-releaseF2
				return onFrame([]byte{0x03, 0x04})
			},
		}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		s, _, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "アンダーラン", VolumePercent: 75})
		if err != nil {
			t.Fatal(err)
		}
		<-f1Sent
		if err := s.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatal(err)
		}
		// Frame 1 produces 0 output packets -> loops to inner -> inner temporarily empty -> returns (nil, false, nil).
		pkt, ok, err := s.TryNextFrame()
		if ok || err != nil || pkt != nil {
			t.Fatalf("expected temporary underrun (nil, false, nil), got pkt=%v ok=%v err=%v", pkt, ok, err)
		}
		close(releaseF2)
		got, err := drainOpusStream(t, s)
		s.Close()
		if err != nil || len(got) != 1 {
			t.Fatalf("expected 1 frame after release, got len=%d err=%v", len(got), err)
		}

		// 2. Concurrent TryNextFrame + Close + ctx cancel race test under -race (0 leaks).
		rawBlob := encodeLE32Frames(makeDistinctLE32OpusFrames(20))
		raceResc := &mockStreamingOpusRescaler{}
		for range 32 {
			rCtx, rCancel := context.WithCancel(ctx)
			fr, err := raceResc.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
			if err != nil {
				t.Fatal(err)
			}
			rs := newStreamingRescaleStream(rCtx, newReadyOpusStream(rawBlob, time.Now()), fr, nil, nil)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				for range 25 {
					_, ok, tErr := rs.TryNextFrame()
					if !ok && tErr != nil {
						return
					}
				}
			}()
			go func() {
				defer wg.Done()
				rCancel()
			}()
			go func() {
				defer wg.Done()
				rs.Close()
			}()
			wg.Wait()
			rs.Close()
		}
		if open := raceResc.openHandles.Load(); open != 0 {
			t.Fatalf("race test leaked rescaler handles: open=%d", open)
		}
	})

	t.Run("rescaler_init_error_falls_back_to_direct_volume_stream", func(t *testing.T) {
		rescaler := &mockStreamingOpusRescaler{initErr: errors.New("decoder alloc failed")}
		var seenVol int
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				seenVol = req.VolumePercent
				return onFrame([]byte{0x11, 0x22})
			},
		}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		st, hit, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォールバック", VolumePercent: 80})
		if err != nil || hit {
			t.Fatalf("expected direct fallback success: hit=%v err=%v", hit, err)
		}
		frames, err := drainOpusStream(t, st)
		st.Close()
		if err != nil || len(frames) != 1 || seenVol != 80 {
			t.Fatalf("expected direct vol80 fallback (1 frame), got frames=%d vol=%d err=%v", len(frames), seenVol, err)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
	})

	t.Run("multiframe_flush_and_midstream_rescale_error", func(t *testing.T) {
		// 1. Multi-frame output (2 packets per input packet) + final Flush packet on EOF.
		rescaler := &mockStreamingOpusRescaler{splitEveryFrame: true, emitFlushPkt: true}
		rawBlob := encodeLE32Frames(makeDistinctLE32OpusFrames(3))
		fr, err := rescaler.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
		if err != nil {
			t.Fatal(err)
		}
		s := newStreamingRescaleStream(ctx, newReadyOpusStream(rawBlob, time.Now()), fr, nil, nil)
		got, err := drainOpusStream(t, s)
		s.Close()
		if err != nil || len(got) != 7 {
			t.Fatalf("expected 3*2+1=7 packets from split+flush, got %d err=%v", len(got), err)
		}
		if got[6][0] != 0xFE {
			t.Fatalf("expected final flush marker 0xFE, got %#x", got[6][0])
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("expected handle closed after EOF flush, open=%d", open)
		}

		// 2. Mid-stream RescaleFrame error propagates cleanly and closes handle immediately.
		errRescaler := &mockStreamingOpusRescaler{frameErrOnIndex: 2, frameErr: errors.New("corrupt opus packet")}
		fr2, err := errRescaler.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
		if err != nil {
			t.Fatal(err)
		}
		s2 := newStreamingRescaleStream(ctx, newReadyOpusStream(rawBlob, time.Now()), fr2, nil, nil)
		got2, err2 := drainOpusStream(t, s2)
		if err2 == nil || !strings.Contains(err2.Error(), "corrupt opus packet") {
			t.Fatalf("expected corrupt opus packet error, got err=%v", err2)
		}
		if len(got2) != 1 {
			t.Fatalf("expected 1 frame emitted before frame 2 error, got %d", len(got2))
		}
		if s2.UpstreamErr() == nil {
			t.Fatal("expected UpstreamErr() to surface rescale error")
		}
		if open := errRescaler.openHandles.Load(); open != 0 {
			t.Fatalf("expected handle closed immediately on mid-stream rescale error, open=%d", open)
		}
		s2.Close()
	})
}

type modeTrackingStreamProvider struct {
	rawCalls    atomic.Int32
	streamCalls atomic.Int32
	blockRaw    chan struct{}
	rawStarted  chan struct{}
	blob        []byte
	frames      [][]byte
}

func (p *modeTrackingStreamProvider) Name() string { return ProviderVoicevox }

func (p *modeTrackingStreamProvider) SynthesizeRaw(ctx context.Context, _ SynthesisRequest) ([]byte, error) {
	p.rawCalls.Add(1)
	if p.rawStarted != nil {
		select {
		case p.rawStarted <- struct{}{}:
		default:
		}
	}
	if p.blockRaw != nil {
		select {
		case <-p.blockRaw:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return p.blob, nil
}

func (p *modeTrackingStreamProvider) SynthesizeStream(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
	p.streamCalls.Add(1)
	for _, f := range p.frames {
		if err := onFrame(f); err != nil {
			return err
		}
	}
	return nil
}

func TestRouterPreferBufferedAndLongFlightKeySeparation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. CacheKeyV3 must NOT depend on transient PreferBuffered hint.
	baseReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "キャッシュキー同一性テスト", VolumePercent: 100}
	bufReq := baseReq
	bufReq.PreferBuffered = true
	k1, h1 := CacheKeyV3(baseReq)
	k2, h2 := CacheKeyV3(bufReq)
	if k1 != k2 || h1 != h2 {
		t.Fatalf("CacheKeyV3 must ignore PreferBuffered: got (%q,%q) vs (%q,%q)", k1, h1, k2, h2)
	}

	// 2. VoicevoxClient sends stream=false on SynthesizeRaw and stream=true on SynthesizeStream.
	var lastStreamFlag atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
			return
		}
		var payload v1TTSRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if payload.Stream {
			lastStreamFlag.Store(1)
		} else {
			lastStreamFlag.Store(0)
		}
		w.Header().Set("Content-Type", "application/x-opus-le32")
		_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(2)))
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil)
	vv := NewVoicevoxClient(srv.URL, gate, nil)
	rVV := NewRouter(nil, nil, nil, vv)
	defer rVV.Shutdown(ctx)

	if blob, _, err := rVV.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "シングルパス", VolumePercent: 100, PreferBuffered: true}); err != nil || len(blob) == 0 {
		t.Fatalf("PreferBuffered Synthesize failed: len=%d err=%v", len(blob), err)
	}
	if lastStreamFlag.Load() != 0 {
		t.Fatalf("expected stream=false for PreferBuffered=true, got stream=true")
	}
	st, _, err := rVV.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "ストリーミング", VolumePercent: 100, PreferBuffered: false})
	if err != nil {
		t.Fatalf("SynthesizeStream failed: %v", err)
	}
	_, _ = drainOpusStream(t, st)
	st.Close()
	if lastStreamFlag.Load() != 1 {
		t.Fatalf("expected stream=true for PreferBuffered=false, got stream=false")
	}

	// 3. Exact 20-rune (coalesced) vs 21-rune (separated) boundary check for PreferBuffered vs streaming flights.
	frames := makeDistinctLE32OpusFrames(3)
	exact20 := strings.Repeat("あ", 20)
	exact21 := strings.Repeat("い", 21)
	bProv := &modeTrackingStreamProvider{
		blockRaw:   make(chan struct{}),
		rawStarted: make(chan struct{}, 2),
		blob:       encodeLE32Frames(frames),
		frames:     frames,
	}
	bRouter := NewRouter(nil, nil, nil, bProv)
	defer bRouter.Shutdown(ctx)

	done20 := make(chan error, 1)
	go func() {
		_, _, err := bRouter.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact20, VolumePercent: 100, PreferBuffered: true})
		done20 <- err
	}()
	<-bProv.rawStarted

	done20Stream := make(chan bool, 1)
	go func() {
		s, joined, err := bRouter.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact20, VolumePercent: 100, PreferBuffered: false})
		if err == nil {
			_, _ = drainOpusStream(t, s)
			s.Close()
		}
		done20Stream <- joined
	}()
	time.Sleep(25 * time.Millisecond)

	// Concurrently test 21-rune separation while blockRaw is still held.
	done21 := make(chan error, 1)
	go func() {
		_, _, err := bRouter.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact21, VolumePercent: 100, PreferBuffered: true})
		done21 <- err
	}()
	<-bProv.rawStarted

	done21Stream := make(chan error, 1)
	go func() {
		s, _, err := bRouter.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact21, VolumePercent: 100, PreferBuffered: false})
		if err != nil {
			done21Stream <- err
			return
		}
		_, dErr := drainOpusStream(t, s)
		s.Close()
		done21Stream <- dErr
	}()
	select {
	case err := <-done21Stream:
		if err != nil {
			t.Fatalf("21-rune stream failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(bProv.blockRaw)
		t.Fatal("exact 21-rune streaming call stalled behind PreferBuffered flight")
	}
	close(bProv.blockRaw)
	if err := <-done20; err != nil {
		t.Fatalf("exact 20-rune buffered failed: %v", err)
	}
	if err := <-done21; err != nil {
		t.Fatalf("exact 21-rune buffered failed: %v", err)
	}
	if joined := <-done20Stream; !joined {
		t.Fatal("expected exact 20-rune streaming caller to coalesce with PreferBuffered flight")
	}

	// 6. SynthesizeStream with PreferBuffered=true and non-100% volume routes via SynthesizeRaw + batch rescaler without pinning stream rescaler.
	rescaledProv := &modeTrackingStreamProvider{
		blob:   encodeLE32Frames(frames),
		frames: frames,
	}
	mockRescaler := &mockStreamingOpusRescaler{}
	rescaledRouter := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(mockRescaler)}, rescaledProv)
	defer rescaledRouter.Shutdown(ctx)

	sVol75, _, err := rescaledRouter.SynthesizeStream(ctx, SynthesisRequest{
		Provider:       ProviderVoicevox,
		StyleID:        3,
		Text:           "配信リスケール確認",
		VolumePercent:  75,
		PreferBuffered: true,
	})
	if err != nil {
		t.Fatalf("PreferBuffered vol75 SynthesizeStream failed: %v", err)
	}
	if err := sVol75.WaitPrebuffer(ctx, 1); err != nil {
		sVol75.Close()
		t.Fatalf("PreferBuffered vol75 WaitPrebuffer failed: %v", err)
	}
	gotVol75, err := drainOpusStream(t, sVol75)
	sVol75.Close()
	if err != nil || len(gotVol75) != len(frames) {
		t.Fatalf("PreferBuffered vol75 frames=%d want=%d err=%v", len(gotVol75), len(frames), err)
	}
	if rescaledProv.rawCalls.Load() != 1 || rescaledProv.streamCalls.Load() != 0 {
		t.Fatalf("expected SynthesizeRaw only for PreferBuffered vol75, got raw=%d stream=%d",
			rescaledProv.rawCalls.Load(), rescaledProv.streamCalls.Load())
	}
	b24, b48, s24, s48 := mockRescaler.counts()
	if b24 != 1 || b48 != 0 || s24 != 0 || s48 != 0 {
		t.Fatalf("expected batch24=1 only (no streaming rescaler) for PreferBuffered vol75, got b24=%d b48=%d s24=%d s48=%d", b24, b48, s24, s48)
	}
	if got := mockRescaler.openHandles.Load(); got != 0 {
		t.Fatalf("expected 0 open streaming rescaler handles, got %d", got)
	}
}
