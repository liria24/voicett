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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/store"
)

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
	vv := NewVoicevoxClient(srv.URL, gate, st, nil,
		WithVoicevoxAPIKey("secret-tok"),
		WithSpeakerCatalog(cat),
		WithPrewarmTracker(tracker),
	)

	blob1, hit1, err := vv.Synthesize(ctx, SynthesisRequest{
		Text: "こんにちは", StyleID: 14, SpeedScale: 1.2, PitchScale: 0.5, VolumePercent: 150,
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
	if blob2, hit2, err := vv.Synthesize(ctx, SynthesisRequest{
		Text: "こんにちは", StyleID: 14, SpeedScale: 1.2, PitchScale: 0.5, VolumePercent: 150,
	}); err != nil || !hit2 || !bytes.Equal(blob1, blob2) || ttsCalls.Load() != callsBefore {
		t.Fatalf("expected cache hit without calling /v1/tts: hit=%v err=%v calls=%d/%d", hit2, err, ttsCalls.Load(), callsBefore)
	}

	useBE16.Store(true)
	blobBE, hitBE, err := vv.Synthesize(ctx, SynthesisRequest{
		Text: "フレーム変換テスト", StyleID: 14, SpeedScale: 1.0, VolumePercent: 100,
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
	vv := NewVoicevoxClient(srv.URL, gate, nil, nil, WithSpeakerCatalog(cat), WithPrewarmTracker(tracker), WithVoicevoxClock(clock))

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

func TestOpenJTalkProviderSubprocessArgsAndClampingAndAlphaOmission(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "ojt.json")
	t.Setenv("DISCORD_TOKEN", "secret-token-should-not-leak")
	t.Setenv("OAUTH_STATE_SECRET", "secret-oauth-should-not-leak")

	enc := &fakeOpusEncoder{}
	p := NewOpenJTalkProvider(OpenJTalkConfig{
		BinaryPath:     os.Args[0],
		DicDir:         "/dic/path",
		VoiceDir:       "/voices",
		MaxConcurrency: 2,
		OpusEncoder:    enc,
		testEnv: []string{
			"TEST_FAKE_OPENJTALK=1",
			"TEST_FAKE_OPENJTALK_LOG=" + logPath,
		},
	}, nil)

	blob, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "mei_happy", Text: "おはよう\nございます\r\nテスト",
		SpeedScale: 5.0, PitchScale: -99, AlphaScale: nil, VolumePercent: 100,
	})
	if err != nil || len(blob) == 0 {
		t.Fatalf("OpenJTalk SynthesizeRaw failed: len=%d err=%v", len(blob), err)
	}
	if got := int16(binary.LittleEndian.Uint16(enc.lastMonoPCM[0:2])); got != 4000 {
		t.Fatalf("expected scaled mono sample 4000, got %d", got)
	}
	var rec struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
		Env   []string `json:"env"`
	}
	raw, _ := os.ReadFile(logPath)
	_ = json.Unmarshal(raw, &rec)
	envJoined := strings.Join(rec.Env, "\n")
	if strings.Contains(envJoined, "DISCORD_TOKEN=") || strings.Contains(envJoined, "OAUTH_STATE_SECRET=") || strings.Contains(envJoined, "secret-token-should-not-leak") {
		t.Fatalf("parent secrets leaked into open_jtalk env: %s", envJoined)
	}
	argsJoined := strings.Join(rec.Args, " ")
	if !strings.Contains(argsJoined, "-r 2.00") || !strings.Contains(argsJoined, "-fm -12.00") || strings.Contains(argsJoined, " -a ") {
		t.Fatalf("unexpected args: %q", argsJoined)
	}
	if !strings.Contains(argsJoined, "-ow /dev/stdout") || strings.Contains(rec.Stdin, "\n") {
		t.Fatalf("unexpected stdout/stdin: args=%q stdin=%q", argsJoined, rec.Stdin)
	}

	alpha := 0.99
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "takumi_sad", Text: "てすと", SpeedScale: 1.0, AlphaScale: &alpha, VolumePercent: 100,
	}); err != nil {
		t.Fatalf("OpenJTalk with alpha failed: %v", err)
	}
	raw, _ = os.ReadFile(logPath)
	_ = json.Unmarshal(raw, &rec)
	if !strings.Contains(strings.Join(rec.Args, " "), "-a 0.700") {
		t.Fatalf("expected clamped -a 0.700, got %v", rec.Args)
	}
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "../../etc/passwd", Text: "bad"}); err == nil {
		t.Fatal("expected traversal voice ID rejected")
	}
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: strings.Repeat("あ", HardMaxChunkRunes+1)}); err == nil {
		t.Fatal("expected >HardMaxChunkRunes rejected")
	}

	pOverflow := NewOpenJTalkProvider(OpenJTalkConfig{
		BinaryPath:     os.Args[0],
		DicDir:         "/dic/path",
		VoiceDir:       "/voices",
		MaxConcurrency: 1,
		Timeout:        10 * time.Second,
		OpusEncoder:    enc,
		testEnv: []string{
			"TEST_FAKE_OPENJTALK=1",
			"TEST_FAKE_OPENJTALK_OVERFLOW=1",
		},
	}, nil)
	start := time.Now()
	_, err = pOverflow.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "テスト",
	})
	if err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("expected 16 MiB overflow error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected early abort on overflow, took %v", elapsed)
	}
}

func TestAssignOpenJTalkVoiceForUserDeterminismAndDistribution(t *testing.T) {
	t.Parallel()
	v1, p1 := AssignOpenJTalkVoiceForUser("1234567890")
	v2, p2 := AssignOpenJTalkVoiceForUser("1234567890")
	if v1 != v2 || p1 != p2 {
		t.Fatalf("expected deterministic mapping, got (%s,%v) vs (%s,%v)", v1, p1, v2, p2)
	}
	seen := make(map[string]bool)
	for i := 0; i < 200; i++ {
		v, pitch := AssignOpenJTalkVoiceForUser("user-" + string(rune('a'+(i%26))) + "-" + time.Unix(int64(i), 0).String())
		if _, ok := LookupOpenJTalkVoice(v); !ok || pitch < -2.0 || pitch > 2.0 {
			t.Fatalf("invalid assignment voice=%s pitch=%v", v, pitch)
		}
		seen[v] = true
	}
	if len(seen) < 8 {
		t.Fatalf("expected good distribution across 10 voices, got %d", len(seen))
	}
}

func TestRandomVoicePoolFilteringAndCollisionAvoidance(t *testing.T) {
	t.Parallel()
	ojtPool := RandomVoicePool(ProviderOpenJTalk, nil)
	if len(ojtPool) != 6 {
		t.Fatalf("expected 6 curated Open JTalk voices, got %d", len(ojtPool))
	}
	for _, c := range ojtPool {
		if strings.Contains(c.VoiceID, "angry") || strings.Contains(c.VoiceID, "sad") {
			t.Fatalf("special style %q must be excluded from random pool", c.VoiceID)
		}
	}

	// VOICEVOX stays strictly within bundled 0.vvm clear styles [3,2,8,10,1,0].
	vvPool := RandomVoicePool(ProviderVoicevox, nil)
	allowedVV := map[int]bool{3: true, 2: true, 8: true, 10: true, 1: true, 0: true}
	for _, c := range vvPool {
		if !allowedVV[c.StyleID] {
			t.Fatalf("VOICEVOX random pool must stay inside 0.vvm clear styles, got %d", c.StyleID)
		}
	}

	// Custom catalog with none of the 0.vvm IDs falls back to clear styles excluding whisper/crying/etc.
	cat := NewSpeakerCatalog(nil, nil)
	_ = cat.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 50, SpeakerName: "A", StyleName: "ノーマル"},
		{ID: 51, SpeakerName: "A", StyleName: "ささやき"},
		{ID: 52, SpeakerName: "A", StyleName: "泣き"},
		{ID: 53, SpeakerName: "B", StyleName: "元気"},
	})
	customVV := RandomVoicePool(ProviderVoicevox, cat)
	if len(customVV) != 2 || customVV[0].StyleID != 50 || customVV[1].StyleID != 53 {
		t.Fatalf("expected only clear custom styles [50, 53], got %+v", customVV)
	}

	// PickRandomVoiceCandidate prefers unused candidates and excludes previous voice on reroll.
	used := map[RandomVoiceCandidate]int{
		ojtPool[0]: 2,
		ojtPool[1]: 2,
		ojtPool[2]: 1,
		ojtPool[3]: 1,
		ojtPool[4]: 1,
	}
	pick, ok := PickRandomVoiceCandidate(ojtPool, used, nil, nil)
	if !ok || pick != ojtPool[5] {
		t.Fatalf("expected least-used candidate %+v, got %+v (ok=%v)", ojtPool[5], pick, ok)
	}
	excl := ojtPool[5]
	pick2, ok := PickRandomVoiceCandidate(ojtPool, used, &excl, nil)
	if !ok || pick2 == excl {
		t.Fatalf("expected reroll to exclude %+v, got %+v (ok=%v)", excl, pick2, ok)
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

func TestWakeupGateDecoupledCallerCancelAndV1TTS503Recovery(t *testing.T) {
	t.Parallel()
	var versionCalls atomic.Int32
	var ttsMode atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			if versionCalls.Add(1) == 1 {
				time.Sleep(40 * time.Millisecond)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/tts":
			if ttsMode.CompareAndSwap(1, 0) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("sleeping"))
				return
			}
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(1))
		}
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	ctx1, cancel1 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel1()
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()

	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() { errCh1 <- gate.EnsureAwake(ctx1) }()
	go func() { errCh2 <- gate.EnsureAwake(ctx2) }()

	if err1 := <-errCh1; !errors.Is(err1, context.DeadlineExceeded) {
		t.Fatalf("expected caller 1 deadline exceeded, got %v", err1)
	}
	if err2 := <-errCh2; err2 != nil {
		t.Fatalf("expected caller 2 to succeed despite caller 1 cancellation, got %v", err2)
	}

	vv := NewVoicevoxClient(srv.URL, gate, nil, nil)
	ttsMode.Store(1)
	if _, _, err := vv.Synthesize(context.Background(), SynthesisRequest{Text: "テスト", StyleID: 3, SpeedScale: 1.0, VolumePercent: 100}); err != nil {
		t.Fatalf("expected /v1/tts 503 recovery, got %v", err)
	}
}

func TestWakeupGateRefCountCancelsWhenAllWaitersLeave(t *testing.T) {
	t.Parallel()
	var blocking atomic.Bool
	blocking.Store(true)
	var versionAttempts atomic.Int32
	probeStarted := make(chan struct{}, 4)
	probeCanceled := make(chan struct{})
	var closeCancelOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		versionAttempts.Add(1)
		if blocking.Load() {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			closeCancelOnce.Do(func() { close(probeCanceled) })
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`"0.17.1"`))
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, 5*time.Second))
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() { errCh1 <- gate.EnsureAwake(ctx1) }()
	go func() { errCh2 <- gate.EnsureAwake(ctx2) }()

	<-probeStarted
	cancel1()
	if err1 := <-errCh1; !errors.Is(err1, context.Canceled) {
		t.Fatalf("expected caller 1 context.Canceled, got %v", err1)
	}
	select {
	case <-probeCanceled:
		t.Fatal("shared probe must NOT cancel while caller 2 is still waiting")
	case <-time.After(30 * time.Millisecond):
	}
	cancel2()
	if err2 := <-errCh2; !errors.Is(err2, context.Canceled) {
		t.Fatalf("expected caller 2 context.Canceled, got %v", err2)
	}
	select {
	case <-probeCanceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected shared probeCtx cancelled promptly when all waiters left")
	}
	blocking.Store(false)
	ctx3, cancel3 := context.WithTimeout(context.Background(), time.Second)
	defer cancel3()
	if err := gate.EnsureAwake(ctx3); err != nil {
		t.Fatalf("expected fresh flight to succeed, got %v", err)
	}
}

func TestParseWAVMonoAndStereoValidation(t *testing.T) {
	t.Parallel()
	bad := makeTestWAV48kStereo(100)
	binary.LittleEndian.PutUint32(bad[24:28], 24000)
	if _, err := ParsePCM48kStereoWAV(bad); err == nil {
		t.Fatal("expected 24kHz stereo WAV rejected")
	}
	mono := makeTestWAV48kMono(100)
	if pcm, err := ParsePCM48kMonoWAV(mono); err != nil || len(pcm) != 200 {
		t.Fatalf("expected 200 bytes mono PCM, got len=%d err=%v", len(pcm), err)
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
	go func() {
		for {
			select {
			case <-workerCtx.Done():
				return
			default:
				_, _ = sess.stream.ProvideOpusFrame()
				time.Sleep(time.Millisecond)
			}
		}
	}()
	go p.runSessionWorker(workerCtx, sess)
	select {
	case <-rec.done:
	case <-time.After(2 * time.Second):
		workerCancel()
		t.Fatal("timed out waiting for multi-chunk boosted synthesis")
	}
	workerCancel()
	rec.mu.Lock()
	if len(rec.speeds) < 2 || math.Abs(rec.speeds[0]-1.30) > 1e-9 || math.Abs(rec.speeds[1]-1.30) > 1e-9 {
		t.Fatalf("expected both chunks of message to use identical 1.30x boost, got %v", rec.speeds)
	}
	rec.mu.Unlock()
}

func TestReadBoundedOpusBody(t *testing.T) {
	t.Parallel()
	payload := []byte("0123456789abcdef")

	// Exact Content-Length fast path.
	got, err := readBoundedOpusBody(bytes.NewReader(payload), int64(len(payload)), 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("exact length: got=%q err=%v", got, err)
	}

	// Unknown Content-Length (-1) path.
	got, err = readBoundedOpusBody(bytes.NewReader(payload), -1, 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("unknown length: got=%q err=%v", got, err)
	}

	// Content-Length exceeds maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(payload), 100, 64); err == nil {
		t.Fatal("expected error for Content-Length > maxBytes")
	}

	// Unknown length exceeds maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(bytes.Repeat([]byte("a"), 65)), -1, 64); err == nil {
		t.Fatal("expected error for unknown-length body > maxBytes")
	}

	// Truncated body shorter than Content-Length.
	if _, err := readBoundedOpusBody(bytes.NewReader(payload[:5]), int64(len(payload)), 64); err == nil {
		t.Fatal("expected error for truncated body")
	}

	// Body with extra trailing bytes beyond positive Content-Length (still within maxBytes).
	got, err = readBoundedOpusBody(bytes.NewReader(payload), 10, 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("extra trailing within limit: got=%q err=%v", got, err)
	}

	// Body with extra trailing bytes exceeding maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(bytes.Repeat([]byte("x"), 65)), 10, 64); err == nil {
		t.Fatal("expected error for trailing bytes pushing past maxBytes")
	}
}

func TestNormalizedPitchScaleConversion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		provider string
		native   float64
		norm     float64
	}{
		{ProviderOpenJTalk, 0, 0},
		{ProviderOpenJTalk, 12, 5},
		{ProviderOpenJTalk, -12, -5},
		{ProviderOpenJTalk, 6, 2.5},
		{ProviderOpenJTalk, 99, 5},
		{ProviderChibi, 0, 0},
		{ProviderChibi, 6, 5},
		{ProviderChibi, -3, -2.5},
		{ProviderVoicevox, 0, 0},
		{ProviderVoicevox, 0.15, 5},
		{ProviderVoicevox, -0.075, -2.5},
		{ProviderVoicevox, -1.0, -5},
	}
	for _, tc := range cases {
		got := NormalizePitchToScale(tc.provider, tc.native)
		if math.Abs(got-tc.norm) > 1e-6 {
			t.Fatalf("NormalizePitchToScale(%s, %v) = %v, want %v", tc.provider, tc.native, got, tc.norm)
		}
		if math.Signbit(got) && got == 0 {
			t.Fatalf("NormalizePitchToScale(%s, %v) returned -0.0", tc.provider, tc.native)
		}
	}

	// Denormalization + clamping + rounding.
	if got := DenormalizePitchFromScale(ProviderOpenJTalk, 5); got != 12 {
		t.Fatalf("openjtalk +5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderChibi, -5); got != -6 {
		t.Fatalf("chibi -5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderVoicevox, 2.5); got != 0.075 {
		t.Fatalf("voicevox +2.5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderVoicevox, 99); got != 0.15 {
		t.Fatalf("voicevox clamp => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderOpenJTalk, math.Copysign(0, -1)); got != 0 || math.Signbit(got) {
		t.Fatalf("expected +0.0, got %v", got)
	}
}

func TestSpeakerCatalogGrouping(t *testing.T) {
	t.Parallel()
	cat := NewSpeakerCatalog(nil, nil)
	if err := cat.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 1, SpeakerName: "ずんだもん", StyleName: "あまあま", SpeakerUUID: "z"},
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル", SpeakerUUID: "z"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル", SpeakerUUID: "m"},
		{ID: 8, SpeakerName: "春日部つむぎ", StyleName: "あまあま", SpeakerUUID: "t"},
	}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}

	groups := cat.Speakers()
	if len(groups) != 3 {
		t.Fatalf("expected 3 speaker groups, got %d", len(groups))
	}
	if groups[0].SpeakerName != "ずんだもん" || groups[0].PreferredStyle().ID != 3 {
		t.Fatalf("expected zundamon first with preferred style 3, got %+v", groups[0])
	}
	if groups[1].SpeakerName != "四国めたん" || groups[1].PreferredStyle().ID != 2 {
		t.Fatalf("expected metan second with preferred style 2, got %+v", groups[1])
	}
	if groups[2].SpeakerName != "春日部つむぎ" || groups[2].PreferredStyle().ID != 8 {
		t.Fatalf("expected tsumugi third falling back to first style 8, got %+v", groups[2])
	}
	zStyles := cat.StylesForSpeaker("ずんだもん")
	if len(zStyles) != 2 || zStyles[0].ID != 1 || zStyles[1].ID != 3 {
		t.Fatalf("unexpected zundamon styles: %+v", zStyles)
	}
}

func TestVoicevoxMidBodyResetRetriesAsTransportError(t *testing.T) {
	t.Parallel()
	rt := &truncatedBodyRoundTripper{}
	httpClient := &http.Client{Transport: rt}
	gate := NewWakeupGate("http://127.0.0.1:1", nil, WithWakeupHTTPClient(httpClient), WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	vv := NewVoicevoxClient("http://127.0.0.1:1", gate, nil, nil, WithVoicevoxHTTPClient(httpClient))

	blob, _, err := vv.Synthesize(context.Background(), SynthesisRequest{Text: "テスト", StyleID: 3})
	if err != nil || len(blob) == 0 {
		t.Fatalf("expected retry success after mid-body socket reset, got len=%d err=%v", len(blob), err)
	}
	if rt.calls.Load() < 2 {
		t.Fatalf("expected >=2 /v1/tts attempts, got %d", rt.calls.Load())
	}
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
	vv := NewVoicevoxClient(srv.URL, gate, nil, nil,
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

	rescaler := &mockDualOpusRescaler{}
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
