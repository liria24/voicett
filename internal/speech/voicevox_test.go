package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/store"
)

type headerOnlyStreamRT struct {
	firstSliceMs string
}

func (rt *headerOnlyStreamRT) RoundTrip(r *http.Request) (*http.Response, error) {
	blob := makeDummyOpusLE32(4)
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/x-opus-le32")
	hdr.Set("X-VV-First-Slice-Synth-Ms", rt.firstSliceMs)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     hdr,
		Body:       io.NopCloser(bytes.NewReader(blob)),
		Request:    r,
	}, nil
}

func TestVoicevoxAdaptivePrebufferThresholdsMultiSentenceAndUnderrunCooldown(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	rt := &headerOnlyStreamRT{firstSliceMs: "200"}
	client := &http.Client{Transport: rt}
	vv := NewVoicevoxClient("http://voicevox.local", nil, nil, WithVoicevoxHTTPClient(client))
	vv.nowFn = clock

	runTarget := func(text string, sliceMs string) int {
		rt.firstSliceMs = sliceMs
		gotTarget := -1
		ctx := withStreamPrebufferSetter(context.Background(), func(target int) {
			gotTarget = target
		})
		if err := vv.SynthesizeStream(ctx, SynthesisRequest{Text: text, StyleID: 3}, func([]byte) error { return nil }); err != nil {
			t.Fatalf("SynthesizeStream(%q, %s): %v", text, sliceMs, err)
		}
		return gotTarget
	}

	// 1. Threshold boundary: 200ms -> fast (24f), 201ms -> safe (48f).
	if got := runTarget("こんにちは", "200"); got != streamPrebufferFastFrames {
		t.Fatalf("expected 24f at firstSliceMs=200, got %d", got)
	}
	if got := runTarget("こんにちは", "201"); got != streamPrebufferSafeFrames {
		t.Fatalf("expected 48f at firstSliceMs=201, got %d", got)
	}

	// 2. Multi-sentence internal split (>68 runes with internal sentence boundary) -> 48f;
	// single 75-rune sentence with only trailing period stays fast (24f).
	singleLong := strings.Repeat("あ", 74) + "。"
	if likelyMultiSentenceInternalSplit(singleLong) {
		t.Fatal("single sentence with only trailing period must not be classified as multi-sentence split")
	}
	if got := runTarget(singleLong, "120"); got != streamPrebufferFastFrames {
		t.Fatalf("expected 24f for single 75-rune sentence, got %d", got)
	}
	multiLong := strings.Repeat("あ", 40) + "。" + strings.Repeat("い", 35) + "。"
	if !likelyMultiSentenceInternalSplit(multiLong) {
		t.Fatal("expected multi-sentence >68 rune text classified as internal split")
	}
	if got := runTarget(multiLong, "120"); got != streamPrebufferSafeFrames {
		t.Fatalf("expected 48f for multi-sentence >68 rune text, got %d", got)
	}

	// 3. Underrun cooldown: ObserveStreamUnderrun promotes to 48f for 60s, then auto-decays to 24f.
	router := NewRouter(nil, nil, nil, vv)
	router.ObserveStreamUnderrun(ProviderVoicevox)
	if got := runTarget("テスト", "100"); got != streamPrebufferSafeFrames {
		t.Fatalf("expected 48f immediately after ObserveStreamUnderrun, got %d", got)
	}
	advance(59 * time.Second)
	if got := runTarget("テスト", "100"); got != streamPrebufferSafeFrames {
		t.Fatalf("expected 48f at 59s within underrun cooldown, got %d", got)
	}
	advance(2 * time.Second) // 61s total
	if got := runTarget("テスト", "100"); got != streamPrebufferFastFrames {
		t.Fatalf("expected auto-decay back to 24f after 61s without underrun, got %d", got)
	}

	// 4. Concurrent activeInFlight >= 2 promotes to 48f even when VoicevoxPool is attached.
	vv.pool = &VoicevoxPool{} // non-nil sentinel to verify pool presence does NOT bypass activeInFlight>=2 guard
	vv.activity.mu.Lock()
	vv.activity.inFlight = 2
	vv.activity.mu.Unlock()
	var poolTarget int
	ctx := withStreamPrebufferSetter(context.Background(), func(target int) { poolTarget = target })
	_, _, err := vv.postV1TTSStreamOn(ctx, client, NormalizeRequest(SynthesisRequest{Provider: ProviderVoicevox, Text: "並行テスト", StyleID: 3}), func([]byte) error { return nil })
	vv.activity.mu.Lock()
	vv.activity.inFlight = 0
	vv.activity.mu.Unlock()
	vv.pool = nil
	if err != nil {
		t.Fatalf("postV1TTSStreamOn with pool+c2: %v", err)
	}
	if poolTarget != streamPrebufferSafeFrames {
		t.Fatalf("expected 48f when activeInFlight>=2 even with VoicevoxPool, got %d", poolTarget)
	}
}

// 4. P0-3: Mid-stream HTTP abort, missing X-VV-Audio-Ms trailer, empty EOF, and pre-200 vs post-200 retry semantics.
func TestVoicevoxStreamingMidStreamAbortTrailerAndRetrySemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("chunked_mid_stream_abort_never_caches_and_never_retries_after_frame0", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"0.17.1"`))
				return
			}
			calls.Add(1)
			w.Header().Set("Content-Type", "application/x-opus-le32")
			w.Header().Add("Trailer", "X-VV-Query-Ms, X-VV-Synth-Ms, X-VV-Opus-Ms, X-VV-Audio-Ms")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(3)))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Simulate voicevox-go post-commit mid-stream failure.
			panic(http.ErrAbortHandler)
		}))
		defer srv.Close()

		gate := NewWakeupGate(srv.URL, nil)
		vv := NewVoicevoxClient(srv.URL, gate, nil)
		router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, vv)
		defer router.Shutdown(ctx)

		req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "途中切断テスト", VolumePercent: 100}
		stream, _, err := router.SynthesizeStream(ctx, req)
		if err != nil {
			t.Fatalf("SynthesizeStream: %v", err)
		}
		defer stream.Close()

		// Even if prebuffer succeeds on 2 frames, draining to end MUST observe an error.
		preErr := stream.WaitPrebuffer(ctx, 2)
		var drainedFrames int
		var drainErr error
		if preErr == nil {
			for {
				_, ok, fErr := stream.TryNextFrame()
				if ok {
					drainedFrames++
					continue
				}
				if fErr != nil {
					drainErr = fErr
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
		} else {
			drainErr = preErr
		}
		if drainErr == nil || errors.Is(drainErr, io.EOF) {
			t.Fatalf("expected non-EOF error on mid-stream abort, got preErr=%v drainErr=%v (drained=%d)", preErr, drainErr, drainedFrames)
		}
		// Must NOT retry after frame 0 was emitted!
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 /v1/tts call (no retry after frame 0), got %d", got)
		}
		// Wait for flight goroutine to finalize, then verify audio_cache.db was NOT polluted.
		<-stream.UpstreamDone()
		key, _ := CacheKeyV3(req)
		if cached, cErr := st.GetAudioCache(ctx, key, time.Now()); cErr != nil || cached != nil {
			t.Fatalf("P0-3 regression: truncated stream MUST NOT be cached, got entry=%+v err=%v", cached, cErr)
		}
	})

	t.Run("missing_declared_audio_ms_trailer_rejected_and_not_cached", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		// Custom RoundTripper simulating a proxy that stripped chunked framing and turned a
		// mid-stream abort into clean EOF while leaving declared Trailer keys empty.
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/version" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`"0.17.1"`)),
					Request:    r,
				}, nil
			}
			body := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"application/x-opus-le32"},
					"Trailer":      {"X-VV-Query-Ms, X-VV-Synth-Ms, X-VV-Audio-Ms"},
				},
				Trailer: http.Header{
					"X-Vv-Audio-Ms": nil, // declared, never populated!
				},
				Body:    io.NopCloser(bytes.NewReader(body)),
				Request: r,
			}, nil
		})
		hc := &http.Client{Transport: rt}
		gate := NewWakeupGate("http://127.0.0.1:1", nil, WithWakeupHTTPClient(hc))
		vv := NewVoicevoxClient("http://127.0.0.1:1", gate, nil, WithVoicevoxHTTPClient(hc))
		router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, vv)
		defer router.Shutdown(ctx)

		req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "トレーラー欠落", VolumePercent: 100}
		if _, _, err := router.Synthesize(ctx, req); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF when declared X-VV-Audio-Ms trailer missing, got %v", err)
		}
		key, _ := CacheKeyV3(req)
		if cached, cErr := st.GetAudioCache(ctx, key, time.Now()); cErr != nil || cached != nil {
			t.Fatalf("expected missing-trailer response NOT cached, got entry=%+v err=%v", cached, cErr)
		}
	})

	t.Run("pre_200_503_retries_once_and_empty_200_errors", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"0.17.1"`))
				return
			}
			n := calls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"worker_draining"}`))
				return
			}
			if n == 2 {
				w.Header().Set("Content-Type", "application/x-opus-le32")
				w.Header().Set("X-VV-Audio-Ms", "60")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(3)))
				return
			}
			// 3rd call returns HTTP 200 with 0 frames.
			w.Header().Set("Content-Type", "application/x-opus-le32")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
		vv := NewVoicevoxClient(srv.URL, gate, nil)

		var gotFrames int
		if err := vv.SynthesizeStream(ctx, SynthesisRequest{StyleID: 3, Text: "リトライ成功"}, func([]byte) error {
			gotFrames++
			return nil
		}); err != nil || gotFrames != 3 {
			t.Fatalf("expected pre-200 503 retry success with 3 frames, got frames=%d err=%v", gotFrames, err)
		}

		if err := vv.SynthesizeStream(ctx, SynthesisRequest{StyleID: 3, Text: "空ストリーム"}, func([]byte) error {
			return nil
		}); err == nil {
			t.Fatal("expected error for HTTP 200 with 0 frames")
		}
	})
}

// 8. Verify missing X-VV-First-Slice-Synth-Ms header falls back to 65-frame prebuffer before WaitPrebuffer commits.
func TestVoicevoxAdaptivePrebufferMissingHeaderFallback65(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	frames70 := makeDistinctLE32OpusFrames(70)
	allowBatch2 := make(chan struct{})
	allowBatch3 := make(chan struct{})
	batch1Sent := make(chan struct{})

	writeFrames := func(w http.ResponseWriter, fl http.Flusher, batch [][]byte) {
		var lenBuf [4]byte
		for _, pkt := range batch {
			binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(pkt)))
			_, _ = w.Write(lenBuf[:])
			_, _ = w.Write(pkt)
		}
		fl.Flush()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-opus-le32")
		w.Header().Set("Trailer", "X-VV-Audio-Ms")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)

		writeFrames(w, fl, frames70[:48])
		close(batch1Sent)

		<-allowBatch2
		writeFrames(w, fl, frames70[48:65])

		<-allowBatch3
		writeFrames(w, fl, frames70[65:])
		w.Header().Set("X-VV-Audio-Ms", "1400")
	}))
	defer srv.Close()

	vv := NewVoicevoxClient(srv.URL, nil, nil, WithVoicevoxMaxConcurrency(2))
	router := NewRouter(nil, nil, nil, vv)
	defer router.Shutdown(ctx)

	stream, hit, err := router.SynthesizeStream(ctx, SynthesisRequest{
		Provider:      ProviderVoicevox,
		StyleID:       3,
		Text:          "動的プリバッファ検証",
		SpeedScale:    1.0,
		VolumePercent: 100,
	})
	if err != nil || hit {
		t.Fatalf("SynthesizeStream: hit=%v err=%v", hit, err)
	}
	defer stream.Close()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- stream.WaitPrebuffer(ctx, streamPrebufferFrames)
	}()

	<-batch1Sent
	select {
	case err := <-waitDone:
		t.Fatalf("WaitPrebuffer committed prematurely at 48 frames (want 65): err=%v", err)
	case <-time.After(60 * time.Millisecond):
	}

	close(allowBatch2)
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("WaitPrebuffer failed at 65 frames: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("expected WaitPrebuffer to commit at 65 frames")
	}
	close(allowBatch3)
	<-stream.UpstreamDone()
}

func TestVoicevoxSyncCatalogIfNeededAppliesFailureBackoff(t *testing.T) {
	t.Parallel()
	var failMode atomic.Bool
	failMode.Store(true)
	var speakerHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/speakers" {
			speakerHits.Add(1)
			if failMode.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"name":"ずんだもん","speaker_uuid":"z","styles":[{"id":3,"name":"ノーマル","type":"talk"}]}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	cat := NewSpeakerCatalog(nil, nil)
	vv := NewVoicevoxClient(srv.URL, nil, nil,
		WithSpeakerCatalog(cat),
		WithVoicevoxClock(clock),
	)
	vv.catalogSyncInitialBackoff = 30 * time.Second
	vv.catalogSyncMaxBackoff = 2 * time.Minute

	waitSyncIdle := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && vv.catalogSyncInFlight.Load() {
			time.Sleep(5 * time.Millisecond)
		}
	}

	// 1. First failure schedules 30s backoff.
	vv.SyncCatalogIfNeeded()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && speakerHits.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	waitSyncIdle()
	if speakerHits.Load() != 1 {
		t.Fatalf("expected 1 speaker hit, got %d", speakerHits.Load())
	}

	// Repeated calls inside 30s backoff must NOT hit /speakers.
	advance(10 * time.Second)
	for range 5 {
		vv.SyncCatalogIfNeeded()
	}
	time.Sleep(30 * time.Millisecond)
	if speakerHits.Load() != 1 {
		t.Fatalf("expected backoff to suppress retries within 30s, got %d hits", speakerHits.Load())
	}

	// 2. Past 30s -> 2nd failure doubles backoff to 60s.
	advance(21 * time.Second)
	vv.SyncCatalogIfNeeded()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && speakerHits.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	waitSyncIdle()

	// Within 60s doubled backoff -> suppressed.
	advance(45 * time.Second)
	vv.SyncCatalogIfNeeded()
	time.Sleep(30 * time.Millisecond)
	if speakerHits.Load() != 2 {
		t.Fatalf("expected doubled 60s backoff to suppress retry at 45s, got %d hits", speakerHits.Load())
	}

	// 3. Past 60s with server healthy -> succeeds and resets backoff.
	failMode.Store(false)
	advance(20 * time.Second)
	vv.SyncCatalogIfNeeded()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !cat.IsSynced() {
		time.Sleep(10 * time.Millisecond)
	}
	waitSyncIdle()
	if !cat.IsSynced() || speakerHits.Load() != 3 {
		t.Fatalf("expected catalog synced on 3rd attempt: synced=%v hits=%d", cat.IsSynced(), speakerHits.Load())
	}
	vv.catalogSyncMu.Lock()
	failures := vv.catalogSyncFailures
	vv.catalogSyncMu.Unlock()
	if failures != 0 {
		t.Fatalf("expected failure counter reset after success, got %d", failures)
	}
}

func TestVoicevoxBeforeLoadCoalescedAndSkippedWhenRunning(t *testing.T) {
	t.Parallel()
	sup, _ := newTestHelperSupervisor(t, nil, 2*time.Second)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	var beforeLoadCalls atomic.Int32
	vv := NewVoicevoxClient("", nil, nil,
		WithVoicevoxSupervisor(sup),
		WithVoicevoxMaxConcurrency(4),
		WithVoicevoxBeforeLoad(func(_ context.Context) {
			beforeLoadCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
		}),
	)

	// 4 concurrent cold SynthesizeRaw calls must coalesce BeforeLoad to strictly 1 invocation.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			_, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "同時コールド起動", StyleID: 3})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent cold SynthesizeRaw failed: %v", err)
		}
	}
	if got := beforeLoadCalls.Load(); got != 1 {
		t.Fatalf("expected BeforeLoad called strictly once on concurrent cold start, got %d", got)
	}

	// Subsequent warm SynthesizeRaw calls while running must NOT re-invoke BeforeLoad.
	for range 3 {
		if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "ウォーム合成", StyleID: 3}); err != nil {
			t.Fatalf("warm SynthesizeRaw failed: %v", err)
		}
	}
	if got := beforeLoadCalls.Load(); got != 1 {
		t.Fatalf("expected BeforeLoad skipped while voicevox-go is already running, got %d", got)
	}
}

func TestVoicevoxV1TTS1RTTAndStreamingTalkCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	var (
		versionCalls atomic.Int32
		ttsCalls     atomic.Int32
		useBE16      atomic.Bool
		lastAuth     atomic.Value
		lastReqBody  atomic.Value
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/version":
			if versionCalls.Add(1) < 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts":
			lastAuth.Store(r.Header.Get("Authorization"))
			body, _ := io.ReadAll(r.Body)
			lastReqBody.Store(string(body))
			if ttsCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if useBE16.Load() {
				w.Header().Set("Content-Type", "application/x-opus-framed")
				_, _ = w.Write(makeDummyOpusBE16(2))
				return
			}
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(2))
		case r.Method == http.MethodGet && r.URL.Path == "/speakers":
			// PR7-H1: VOICEVOX 0.17.x returns "streaming_talk" for talk models.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"name":"ずんだもん","speaker_uuid":"uuid-z","styles":[{"id":3,"name":"ノーマル","type":"streaming_talk"}]},
				{"name":"冥鳴ひまり","speaker_uuid":"uuid-h","styles":[{"id":14,"name":"ノーマル","type":"talk"},{"id":999,"name":"歌","type":"frame_decode"},{"id":998,"name":"教師","type":"singing_teacher"}]}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cat := NewSpeakerCatalog(st, nil)
	tracker := NewPrewarmTracker(30 * time.Second)
	gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	vv := NewVoicevoxClient(srv.URL, gate, nil,
		WithVoicevoxAPIKey("secret-tok"),
		WithSpeakerCatalog(cat),
		WithPrewarmTracker(tracker),
	)
	router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, vv)
	defer router.Shutdown(ctx)

	blob1, hit1, err := router.Synthesize(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, Text: "こんにちは", StyleID: 14, SpeedScale: 1.2, PitchScale: 0.5, VolumePercent: 150,
	})
	if err != nil || hit1 || len(blob1) == 0 {
		t.Fatalf("synthesis failed: hit=%v len=%d err=%v", hit1, len(blob1), err)
	}
	if auth, _ := lastAuth.Load().(string); auth != "Bearer secret-tok" {
		t.Fatalf("expected Bearer auth header, got %q", auth)
	}
	var parsed v1TTSRequest
	if err := json.Unmarshal([]byte(lastReqBody.Load().(string)), &parsed); err != nil {
		t.Fatalf("unmarshal /v1/tts body: %v", err)
	}
	if parsed.StyleID != 14 || parsed.OutputFormat != "length_prefixed_opus" || !parsed.Stream || math.Abs(parsed.PitchScale-0.15) > 1e-9 || math.Abs(parsed.VolumeScale-0.60) > 1e-9 {
		t.Fatalf("unexpected /v1/tts payload: %+v", parsed)
	}

	callsBefore := ttsCalls.Load()
	if blob2, hit2, err := router.Synthesize(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, Text: "こんにちは", StyleID: 14, SpeedScale: 1.2, PitchScale: 0.5, VolumePercent: 150,
	}); err != nil || !hit2 || !bytes.Equal(blob1, blob2) || ttsCalls.Load() != callsBefore {
		t.Fatalf("expected cache hit without calling /v1/tts: hit=%v err=%v calls=%d/%d", hit2, err, ttsCalls.Load(), callsBefore)
	}

	useBE16.Store(true)
	blobBE, hitBE, err := router.Synthesize(ctx, SynthesisRequest{
		Provider: ProviderVoicevox, Text: "フレーム変換テスト", StyleID: 14, SpeedScale: 1.0, VolumePercent: 100,
	})
	if err != nil || hitBE || !bytes.Equal(blobBE, makeDummyOpusLE32(2)) {
		t.Fatalf("BE16 transcode failed: hit=%v err=%v", hitBE, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !cat.IsSynced() {
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := cat.Lookup(3); !ok {
		t.Fatal("PR7-H1: expected streaming_talk style 3 included in dynamic catalog")
	}
	if _, ok := cat.Lookup(14); !ok {
		t.Fatal("expected talk style 14 included in dynamic catalog")
	}
	if _, ok := cat.Lookup(999); ok {
		t.Fatal("expected frame_decode style 999 excluded")
	}
	if _, ok := cat.Lookup(998); ok {
		t.Fatal("expected singing_teacher style 998 excluded")
	}
}

func TestSpeakersFallbackPrewarmRollbackAndUnloadSleepGuard(t *testing.T) {
	t.Parallel()
	var (
		prewarmBodies []prewarmRequest
		unloadCalls   atomic.Int32
		mu            sync.Mutex
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case r.URL.Path == "/speakers":
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/v1/speakers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"name":"ずんだもん","speaker_uuid":"z","styles":[{"id":3,"name":"ノーマル","type":"streaming_talk"}]}]`))
		case r.URL.Path == "/v1/prewarm":
			var req prewarmRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			prewarmBodies = append(prewarmBodies, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/v1/unload":
			unloadCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tracker := NewPrewarmTracker(30*time.Second, clock)
	gate := NewWakeupGate(srv.URL, nil, WithWakeupClock(clock), WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	cat := NewSpeakerCatalog(nil, nil)
	vv := NewVoicevoxClient(srv.URL, gate, nil, WithSpeakerCatalog(cat), WithPrewarmTracker(tracker), WithVoicevoxClock(clock))

	if err := vv.UnloadAll(context.Background()); err != nil || unloadCalls.Load() != 0 {
		t.Fatalf("UnloadAll while sleeping must skip HTTP: err=%v calls=%d", err, unloadCalls.Load())
	}
	if err := vv.SyncCatalog(context.Background()); err != nil || len(cat.All()) != 1 || cat.All()[0].ID != 3 {
		t.Fatalf("SyncCatalog fallback failed: err=%v catalog=%+v", err, cat.All())
	}

	// M-1: Lease rollback restores availability when HTTP prewarm fails; does not clobber newer success.
	lease1, ok := tracker.TryAcquirePrewarm(3)
	if !ok {
		t.Fatal("first prewarm acquire should succeed")
	}
	if _, ok := tracker.TryAcquirePrewarm(3); ok {
		t.Fatal("second acquire within 30s must be suppressed")
	}
	tracker.Rollback(lease1)
	lease2, ok := tracker.TryAcquirePrewarm(3)
	if !ok {
		t.Fatal("expected immediate re-acquire after Rollback")
	}
	now = now.Add(5 * time.Second)
	tracker.RecordActivity(3) // newer success supersedes lease2
	tracker.Rollback(lease2)
	if _, ok := tracker.TryAcquirePrewarm(3); ok {
		t.Fatal("stale rollback must not clobber newer RecordActivity")
	}
	now = now.Add(31 * time.Second)

	if err := vv.Prewarm(context.Background(), []int{3}, false); err != nil {
		t.Fatalf("Prewarm: %v", err)
	}
	if err := vv.UnloadAll(context.Background()); err != nil || unloadCalls.Load() != 1 {
		t.Fatalf("UnloadAll awake failed: err=%v calls=%d", err, unloadCalls.Load())
	}
	if _, ok := tracker.TryAcquirePrewarm(3); !ok {
		t.Fatal("expected tracker reset after UnloadAll")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prewarmBodies) != 1 || prewarmBodies[0].Unclaimed || prewarmBodies[0].StyleIDs[0] != 3 {
		t.Fatalf("unexpected prewarm bodies: %+v", prewarmBodies)
	}
}

func TestVoicevoxMidBodyResetRetriesAsTransportError(t *testing.T) {
	t.Parallel()
	rt := &truncatedBodyRoundTripper{}
	httpClient := &http.Client{Transport: rt}
	gate := NewWakeupGate("http://127.0.0.1:1", nil, WithWakeupHTTPClient(httpClient), WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	vv := NewVoicevoxClient("http://127.0.0.1:1", gate, nil, WithVoicevoxHTTPClient(httpClient))

	blob, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "テスト", StyleID: 3})
	if err != nil || len(blob) == 0 {
		t.Fatalf("expected retry success after mid-body socket reset, got len=%d err=%v", len(blob), err)
	}
	if rt.calls.Load() < 2 {
		t.Fatalf("expected >=2 /v1/tts attempts, got %d", rt.calls.Load())
	}
}

func TestVoicevoxPrewarmModelIDExtractionAndConcurrencyBound(t *testing.T) {
	t.Parallel()
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		ttsHits     atomic.Int32
	)
	entered := make(chan struct{}, 8)
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"results":[{"style_id":3,"model_id":"0.vvm","status":"loaded"}]}`))
		case "/v1/tts":
			ttsHits.Add(1)
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var (
		modelsMu sync.Mutex
		models   []string
	)
	gate := NewWakeupGate(srv.URL, nil)
	vv := NewVoicevoxClient(srv.URL, gate, nil,
		WithVoicevoxMaxConcurrency(2),
		WithVoicevoxOnModelUsed(func(modelID string) {
			modelsMu.Lock()
			models = append(models, modelID)
			modelsMu.Unlock()
		}),
	)

	// 1. Prewarm extracts actual results[].model_id ("0.vvm") rather than style:3 / speaker UUID.
	if err := vv.Prewarm(context.Background(), []int{3}, true); err != nil {
		t.Fatalf("Prewarm: %v", err)
	}
	modelsMu.Lock()
	if len(models) != 1 || models[0] != "0.vvm" {
		modelsMu.Unlock()
		t.Fatalf("expected onModelUsed([\"0.vvm\"]), got %v", models)
	}
	modelsMu.Unlock()

	// 2. MaxConcurrency=2 caps concurrent /v1/tts requests at 2; canceled waiter aborts cleanly without hitting /v1/tts.
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Go(func() {
			_, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "並行テスト"})
			errs <- err
		})
	}
	<-entered
	<-entered
	time.Sleep(30 * time.Millisecond)
	if got := inFlight.Load(); got != 2 {
		t.Fatalf("expected exactly 2 in-flight /v1/tts calls under MaxConcurrency=2, got %d", got)
	}

	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := vv.SynthesizeRaw(cancelCtx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "タイムアウト待ち"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected queued caller context deadline exceeded, got %v", err)
	}

	close(release)
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("SynthesizeRaw failed: %v", e)
		}
	}
	if maxInFlight.Load() != 2 {
		t.Fatalf("expected maxInFlight == 2, got %d", maxInFlight.Load())
	}
	if ttsHits.Load() != 3 {
		t.Fatalf("expected 3 /v1/tts hits (canceled waiter skipped), got %d", ttsHits.Load())
	}
}
