package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"sync"
	"testing"

	"github.com/liria24/voicett/internal/store"
)

func TestSplitSentenceTerminalProsodySafe(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "never_splits_commas_or_single_sentence",
			in:   "今日は雨が降って、とても寒いですね。",
			want: nil,
		},
		{
			name: "splits_japanese_sentence_terminals_keeping_punctuation",
			in:   "こんにちは！今日はよろしくお願いします。",
			want: []string{"こんにちは！", "今日はよろしくお願いします。"},
		},
		{
			name: "keeps_consecutive_punct_and_closing_quote",
			in:   "「ナイスプレイ！？」次はボス戦だ！",
			want: []string{"「ナイスプレイ！？」", "次はボス戦だ！"},
		},
		{
			name: "splits_on_newlines_dropping_blank_lines",
			in:   "初見です\n\n応援してます！",
			want: []string{"初見です", "応援してます！"},
		},
		{
			name: "caps_at_max_segments",
			in:   "一。二。三。四。五。六。七。",
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SplitSentenceTerminal(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SplitSentenceTerminal(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func makeMarkedLE32OpusBlob(marker byte, frameCount int) []byte {
	var buf bytes.Buffer
	pkt := []byte{0xF8, marker, 0xFE}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
	for range frameCount {
		buf.Write(hdr[:])
		buf.Write(pkt)
	}
	return buf.Bytes()
}

func TestJoinLE32OpusWithSilence(t *testing.T) {
	t.Parallel()

	b1 := makeMarkedLE32OpusBlob(0x11, 3)
	b2 := makeMarkedLE32OpusBlob(0x22, 4)

	joined, err := JoinLE32OpusWithSilence([][]byte{b1, b2}, sentenceSplitSilenceFrames)
	if err != nil {
		t.Fatalf("JoinLE32OpusWithSilence failed: %v", err)
	}
	if err := validateLE32OpusStream(joined); err != nil {
		t.Fatalf("joined stream invalid: %v", err)
	}
	wantFrames := 3 + sentenceSplitSilenceFrames + 4
	if got := CountLE32OpusFrames(joined); got != wantFrames {
		t.Fatalf("CountLE32OpusFrames = %d, want %d", got, wantFrames)
	}

	// Verify corrupt segment is rejected cleanly.
	if _, err := JoinLE32OpusWithSilence([][]byte{b1, {0x05, 0x00, 0x00, 0x00, 0x01}}, 12); err == nil {
		t.Fatal("expected error for truncated LE32 segment")
	}
}

type recordingBufferedProvider struct {
	mu    sync.Mutex
	texts []string
}

func (p *recordingBufferedProvider) Name() string { return ProviderVoicevox }

func (p *recordingBufferedProvider) SynthesizeRaw(_ context.Context, req SynthesisRequest) ([]byte, error) {
	p.mu.Lock()
	p.texts = append(p.texts, req.Text)
	idx := byte(len(p.texts))
	p.mu.Unlock()
	return makeMarkedLE32OpusBlob(idx, 5), nil
}

func (p *recordingBufferedProvider) recorded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.texts)
}

func TestRouterSentenceSplitL1ConfirmedOnlyAndEvictionTelemetry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	prov := &recordingBufferedProvider{}
	router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, prov)
	defer router.Shutdown(ctx)

	base := SynthesisRequest{
		Provider:       ProviderVoicevox,
		StyleID:        3,
		SpeedScale:     1.15,
		VolumePercent:  100,
		PreferBuffered: true,
	}

	// Case 1: 0 segments in L1 -> MUST synthesize whole text in 1 pass (zero splitting).
	reqCold := base
	reqCold.Text = "今日はいい天気ですね。明日も晴れるといいな。"
	blobCold, hit, err := router.Synthesize(ctx, reqCold)
	if err != nil {
		t.Fatalf("Synthesize cold failed: %v", err)
	}
	if hit {
		t.Fatal("expected cold miss")
	}
	if CountLE32OpusFrames(blobCold) != 5 {
		t.Fatalf("cold frames = %d, want 5 (single pass)", CountLE32OpusFrames(blobCold))
	}
	if got := prov.recorded(); !slices.Equal(got, []string{reqCold.Text}) {
		t.Fatalf("cold synthesized %#v, want single whole-text pass", got)
	}
	if router.SentenceSplitHits() != 0 {
		t.Fatalf("SentenceSplitHits = %d, want 0", router.SentenceSplitHits())
	}

	// Case 2: Warm L1 with a common greeting sentence ("こんにちは！").
	reqWarm := base
	reqWarm.Text = "こんにちは！"
	if _, _, err := router.Synthesize(ctx, reqWarm); err != nil {
		t.Fatalf("Synthesize warm failed: %v", err)
	}

	// Now send a multi-sentence livestream utterance containing the cached sentence via SynthesizeStream
	// (the exact path used by ReadingSession with PreferBuffered=true).
	reqSplit := base
	reqSplit.Text = "こんにちは！初見で遊びに来ました。"
	stream, allHits, err := router.SynthesizeStream(ctx, reqSplit)
	if err != nil {
		t.Fatalf("SynthesizeStream split failed: %v", err)
	}
	defer stream.Close()
	if allHits {
		t.Fatal("expected partial hit (allHits=false) because second sentence was uncached")
	}

	// Only the uncached second sentence should have been synthesized!
	gotTexts := prov.recorded()
	wantTexts := []string{
		reqCold.Text,
		"こんにちは！",
		"初見で遊びに来ました。",
	}
	if !slices.Equal(gotTexts, wantTexts) {
		t.Fatalf("provider calls = %#v, want %#v (first sentence reused from L1)", gotTexts, wantTexts)
	}
	if router.SentenceSplitHits() != 1 {
		t.Fatalf("SentenceSplitHits = %d, want 1", router.SentenceSplitHits())
	}

	// Drain frames: 5 (cached seg 1) + 12 (DTX silence) + 5 (seg 2) = 22 frames.
	frames := 0
	for {
		f, ok, err := stream.TryNextFrame()
		if ok && len(f) > 0 {
			frames++
			continue
		}
		if err != nil {
			break
		}
	}
	if frames != 5+sentenceSplitSilenceFrames+5 {
		t.Fatalf("stream frames = %d, want %d", frames, 5+sentenceSplitSilenceFrames+5)
	}

	// Case 3: Both sentences are now cached -> a new combination hits L1 100% with 0 provider calls!
	reqBothCached := base
	reqBothCached.Text = "初見で遊びに来ました。こんにちは！"
	blobBoth, hitBoth, err := router.Synthesize(ctx, reqBothCached)
	if err != nil {
		t.Fatalf("Synthesize both-cached failed: %v", err)
	}
	if !hitBoth {
		t.Fatal("expected allHits=true when every sentence segment is cached in L1")
	}
	if CountLE32OpusFrames(blobBoth) != 5+sentenceSplitSilenceFrames+5 {
		t.Fatalf("both-cached frames = %d, want %d", CountLE32OpusFrames(blobBoth), 5+sentenceSplitSilenceFrames+5)
	}
	if len(prov.recorded()) != len(wantTexts) {
		t.Fatalf("expected 0 additional provider calls, got %#v", prov.recorded())
	}

	// Case 4: Verify C8 L1 eviction counter increments on small-cap PutAudioCache eviction.
	beforeEvict := router.AudioCacheEvictions()
	if err := st.PutAudioCache(ctx, store.AudioCacheEntry{
		CacheKey: "evict-trigger-key",
		OpusBlob: makeMarkedLE32OpusBlob(0x77, 10),
	}, 100); err != nil {
		t.Fatalf("PutAudioCache small cap: %v", err)
	}
	if after := router.AudioCacheEvictions(); after <= beforeEvict {
		t.Fatalf("expected AudioCacheEvictions to increase after eviction, before=%d after=%d", beforeEvict, after)
	}

	// Case 5: Punctuation-only tails merge safely and never produce unpronounceable segments.
	if got := SplitSentenceTerminal("こんにちは！ ？"); got != nil {
		t.Fatalf("expected nil split for single pronounceable sentence with trailing punctuation, got %#v", got)
	}
	if got := SplitSentenceTerminal("テスト。\n！」\n次です。"); !slices.Equal(got, []string{"テスト。！」", "次です。"}) {
		t.Fatalf("punctuation-only middle line merge = %#v", got)
	}
	if got := SplitSentenceTerminal("！？\nこんにちは！ありがとう！"); got != nil {
		t.Fatalf("expected nil split on leading punctuation-only segment, got %#v", got)
	}

	// Case 6: Corrupt cached segment blob falls back cleanly to single-pass synthesis instead of erroring.
	corruptSegReq := base
	corruptSegReq.Text = "壊れた文。"
	corruptKey, _ := CacheKeyV3(NormalizeRequest(corruptSegReq))
	if err := st.PutAudioCache(ctx, store.AudioCacheEntry{
		CacheKey: corruptKey,
		OpusBlob: []byte{0xFF, 0xFF}, // truncated invalid LE32 stream
	}, 1024*1024); err != nil {
		t.Fatalf("PutAudioCache corrupt blob: %v", err)
	}
	reqCorrupt := base
	reqCorrupt.Text = "壊れた文。正常な文。"
	callsBeforeCorrupt := len(prov.recorded())
	blobFallback, hitFallback, err := router.Synthesize(ctx, reqCorrupt)
	if err != nil {
		t.Fatalf("expected fallback single-pass synthesis on corrupt cached segment, got err=%v", err)
	}
	if hitFallback || CountLE32OpusFrames(blobFallback) != 5 {
		t.Fatalf("unexpected fallback result: hit=%v frames=%d", hitFallback, CountLE32OpusFrames(blobFallback))
	}
	// Verify split ran (synthesizing segment 2), failed JoinLE32OpusWithSilence on corrupt seg 1,
	// and fell back to single-pass synthesis of the full utterance.
	afterCorrupt := prov.recorded()[callsBeforeCorrupt:]
	if !slices.Equal(afterCorrupt, []string{"正常な文。", "壊れた文。正常な文。"}) {
		t.Fatalf("expected split miss + full fallback synthesis, got %#v", afterCorrupt)
	}

	// Case 7: JoinLE32OpusWithSilence caps silenceFrames at maxSentenceSplitSilenceFrames.
	joinedCap, err := JoinLE32OpusWithSilence([][]byte{makeMarkedLE32OpusBlob(0x11, 2), makeMarkedLE32OpusBlob(0x22, 2)}, 100000)
	if err != nil {
		t.Fatalf("JoinLE32OpusWithSilence cap: %v", err)
	}
	if CountLE32OpusFrames(joinedCap) != 2+maxSentenceSplitSilenceFrames+2 {
		t.Fatalf("capped silence frames = %d, want %d", CountLE32OpusFrames(joinedCap), 2+maxSentenceSplitSilenceFrames+2)
	}
}
