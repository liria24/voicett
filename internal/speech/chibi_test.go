package speech

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/store"
)

func TestPreprocessChibiText(t *testing.T) {
	t.Parallel()
	// Fraction expansion preserves dates, URLs, zero denominators, and normalizes NFKC.
	cases := map[string]string{
		"1/4の確率":        "4分の1の確率",
		"本日は１／４で晴れ":     "本日は4分の1で晴れ",
		"約2/3が賛成":       "約3分の2が賛成",
		"2026/12/20の予定": "2026/12/20の予定",
		"12/20/2026":    "12/20/2026",
		"v1/2テスト":       "v1/2テスト",
		"1/0エラー":        "1/0エラー",
	}
	for in, want := range cases {
		if got := preprocessChibiText(in); got != want {
			t.Fatalf("preprocessChibiText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChibiProviderCacheIsolationAndUnavailableWorker(t *testing.T) {
	t.Parallel()

	var beforeLoadCalls atomic.Int32
	chibi := NewChibiProvider(ChibiConfig{
		IdleTTL:        80 * time.Millisecond,
		StopGrace:      50 * time.Millisecond,
		MaxConcurrency: 2,
		BeforeLoad: func(_ context.Context) {
			beforeLoadCalls.Add(1)
		},
	}, nil)
	defer func() { _ = chibi.Close() }()

	if chibi.UsingWorker() || chibi.IsLoaded() || chibi.IsBusy() {
		t.Fatal("expected unconfigured ChibiProvider unloaded, idle, and without worker")
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	ojt := &stubProvider{name: ProviderOpenJTalk}
	vv := &stubProvider{name: ProviderVoicevox}
	router := NewRouter(st, nil, nil, ojt, chibi, vv)
	defer router.Shutdown(ctx)

	// CacheKeyV3 isolates chibi from openjtalk and voicevox.
	kOJT, _ := CacheKeyV3(SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mio", Text: "こんにちは"})
	kChibi, _ := CacheKeyV3(SynthesisRequest{Provider: ProviderChibi, VoiceID: "mio", Text: "こんにちは"})
	kVV, _ := CacheKeyV3(SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "こんにちは"})
	if kOJT == kChibi || kVV == kChibi {
		t.Fatalf("expected distinct CacheKeyV3 keys: ojt=%s chibi=%s vv=%s", kOJT, kChibi, kVV)
	}

	// Pre-seed cache for chibi -> Router cache hit must NOT invoke BeforeLoad or fail on missing worker.
	reqCached := SynthesisRequest{Provider: ProviderChibi, VoiceID: "mio", Text: "キャッシュ済み", SpeedScale: 1.0, VolumePercent: 100}
	keyCached, hashCached := CacheKeyV3(reqCached)
	if err := st.PutAudioCache(ctx, store.AudioCacheEntry{
		CacheKey: keyCached, Provider: ProviderChibi, VoiceID: "mio", TextHash: hashCached,
		OpusBlob: makeDummyOpusLE32(1), ByteSize: 8, LastAccessedAt: time.Now(), CreatedAt: time.Now(),
	}, DefaultTTSCacheMaxBytes); err != nil {
		t.Fatal(err)
	}
	if _, hit, err := router.Synthesize(ctx, reqCached); err != nil || !hit {
		t.Fatalf("expected cache hit for chibi: hit=%v err=%v", hit, err)
	}
	if beforeLoadCalls.Load() != 0 {
		t.Fatalf("cache hit must not invoke BeforeLoad, got %d", beforeLoadCalls.Load())
	}

	// Without chibi-worker configured, Prewarm and SynthesizeRaw fail immediately without invoking BeforeLoad
	// (so healthy VOICEVOX/Open JTalk workers are not evicted solely to fail).
	if err := chibi.Prewarm(ctx); !errors.Is(err, errChibiWorkerUnavailable) {
		t.Fatalf("Prewarm = %v, want %v", err, errChibiWorkerUnavailable)
	}
	if _, err := chibi.SynthesizeRaw(ctx, SynthesisRequest{Provider: ProviderChibi, VoiceID: "mio", Text: "確率1/4です"}); !errors.Is(err, errChibiWorkerUnavailable) {
		t.Fatalf("SynthesizeRaw = %v, want %v", err, errChibiWorkerUnavailable)
	}
	if beforeLoadCalls.Load() != 0 {
		t.Fatalf("unavailable worker must not invoke BeforeLoad, got %d", beforeLoadCalls.Load())
	}

	// Idle/eviction helpers are safe no-ops when worker is not configured.
	chibi.ScheduleUnload()
	chibi.CancelScheduledUnload()
	chibi.UnloadNow()
	if chibi.TryUnloadIfIdleFor(0) {
		t.Fatal("expected TryUnloadIfIdleFor false when worker is not configured")
	}
}
