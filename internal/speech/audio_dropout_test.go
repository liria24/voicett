package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

type controllableGateway struct {
	voice.Gateway
	status    atomic.Int32
	daveProto atomic.Int32
}

func (g *controllableGateway) Status() voice.Status     { return voice.Status(g.status.Load()) }
func (g *controllableGateway) DaveProtocolVersion() int { return int(g.daveProto.Load()) }
func (g *controllableGateway) Close()                   {}

type timestampedUDP struct {
	voice.UDPConn
	mu           sync.Mutex
	writes       [][]byte
	timestamps   []time.Time
	failCount    int
	failErr      error
	failOnlyData bool
}

func (u *timestampedUDP) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	isSilence := bytes.Equal(p, voice.SilenceAudioFrame)
	if u.failCount > 0 && (!u.failOnlyData || !isSilence) {
		u.failCount--
		return 0, u.failErr
	}
	u.writes = append(u.writes, append([]byte(nil), p...))
	u.timestamps = append(u.timestamps, time.Now())
	return len(p), nil
}

func (u *timestampedUDP) Close() error { return nil }

type f1TestConn struct {
	voice.Conn
	gw         voice.Gateway
	udp        voice.UDPConn
	dave       godave.Session
	mu         sync.Mutex
	speaking   []voice.SpeakingFlags
	speakingFn func(voice.SpeakingFlags) error
}

func (c *f1TestConn) Gateway() voice.Gateway { return c.gw }
func (c *f1TestConn) UDP() voice.UDPConn     { return c.udp }
func (c *f1TestConn) DAVE() godave.Session   { return c.dave }
func (c *f1TestConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	if c.speakingFn != nil {
		if err := c.speakingFn(flags); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.speaking = append(c.speaking, flags)
	c.mu.Unlock()
	return nil
}

type capturingLogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *capturingLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *capturingLogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *capturingLogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *capturingLogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *capturingLogHandler) warnCount(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.records {
		if r.Level == slog.LevelWarn && r.Message == msg {
			n++
		}
	}
	return n
}

func TestF1_NoBurstAfterSlowSetSpeaking(t *testing.T) {
	t.Parallel()

	stream := newSessionOpusProvider()
	gw := &controllableGateway{}
	gw.status.Store(int32(voice.StatusReady))
	gw.daveProto.Store(0)
	udp := &timestampedUDP{}
	logH := &capturingLogHandler{}

	conn := &f1TestConn{
		gw:   gw,
		udp:  udp,
		dave: stubDaveReady{},
		speakingFn: func(flags voice.SpeakingFlags) error {
			if flags == voice.SpeakingFlagMicrophone {
				// Exceeds one full 20ms tick; without post-SetSpeaking rebase, frame 1 would burst at ~0ms.
				time.Sleep(25 * time.Millisecond)
			}
			return nil
		},
	}

	sender := NewVoiceAudioSender(slog.New(logH), stream, conn)
	sender.Open()
	defer sender.Close()

	// Wait for initial 5 silence frames and idle park.
	waitUntil(t, 2*time.Second, "initial silence flushed", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) == 5
	})

	// Build a 3-frame utterance with distinct payloads.
	var blob bytes.Buffer
	for i := byte(1); i <= 3; i++ {
		pkt := []byte{0x78, i, 0x01}
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
		blob.Write(hdr[:])
		blob.Write(pkt)
	}
	stream.SetUtterance(newUtteranceOpusProvider(blob.Bytes()))

	waitUntil(t, 2*time.Second, "3 speech frames + 5 trailing silence written", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) >= 13 // 5 init silence + 3 speech + 5 trailing silence
	})

	udp.mu.Lock()
	gap01 := udp.timestamps[6].Sub(udp.timestamps[5])
	gap12 := udp.timestamps[7].Sub(udp.timestamps[6])
	udp.mu.Unlock()

	if gap01 < 12*time.Millisecond {
		t.Fatalf("expected frame 0->1 gap >= 12ms after 25ms slow SetSpeaking (no burst), got %s", gap01)
	}
	if gap12 < 12*time.Millisecond {
		t.Fatalf("expected steady frame 1->2 gap >= 12ms, got %s", gap12)
	}
	if warns := logH.warnCount("voice audio sender jitter/retry detected"); warns != 0 {
		t.Fatalf("expected 0 jitter/retry warnings on clean utterance, got %d", warns)
	}

	// Verify fast SetSpeaking (<5ms) does NOT trigger spurious resetPacer on steady-state send().
	fastConn := &f1TestConn{gw: gw, udp: &timestampedUDP{}, dave: stubDaveReady{}}
	fastProv := &stubAudioProvider{frames: [][]byte{{0x01, 0x02}}}
	fastSender := NewVoiceAudioSender(slog.New(logH), fastProv, fastConn).(*resilientAudioSender)
	_, reset := fastSender.send(nil)
	if reset {
		t.Fatal("expected fast SetSpeaking (<5ms) not to trigger ticker.Reset")
	}
}

func TestF1_GatewayNotReadyPausesAndMultiTickUDPRetry(t *testing.T) {
	t.Parallel()

	stream := newSessionOpusProvider()
	gw := &controllableGateway{}
	gw.status.Store(int32(voice.StatusConnecting))
	gw.daveProto.Store(0)

	udp := &timestampedUDP{
		failCount:    5, // 5 consecutive 20ms ticks = 100ms transient hiccup
		failErr:      net.ErrClosed,
		failOnlyData: true,
	}
	logH := &capturingLogHandler{}
	conn := &f1TestConn{
		gw:   gw,
		udp:  udp,
		dave: stubDaveReady{},
	}

	sender := NewVoiceAudioSender(slog.New(logH), stream, conn)
	sender.Open()
	defer sender.Close()

	var blob bytes.Buffer
	wantFrames := [][]byte{{0x78, 0xA1}, {0x78, 0xB2}, {0x78, 0xC3}}
	for _, pkt := range wantFrames {
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
		blob.Write(hdr[:])
		blob.Write(pkt)
	}
	prov := newUtteranceOpusProvider(blob.Bytes())
	stream.SetUtterance(prov)

	// While gateway is not StatusReady, 0 frames may be consumed or written.
	time.Sleep(60 * time.Millisecond)
	if prov.PlayedFrames() != 0 {
		t.Fatalf("expected 0 frames consumed while gateway status != StatusReady, got %d", prov.PlayedFrames())
	}
	udp.mu.Lock()
	if len(udp.writes) != 0 {
		udp.mu.Unlock()
		t.Fatalf("expected 0 UDP writes while gateway not ready, got %d", len(udp.writes))
	}
	udp.mu.Unlock()

	// Transition gateway to StatusReady: 5 transient UDP failures must all retry without dropping frame 0.
	gw.status.Store(int32(voice.StatusReady))

	waitUntil(t, 2*time.Second, "all speech frames delivered after 5 transient retries + speaking stopped", func() bool {
		conn.mu.Lock()
		n := len(conn.speaking)
		var last voice.SpeakingFlags
		if n > 0 {
			last = conn.speaking[n-1]
		}
		conn.mu.Unlock()
		return n >= 2 && last == voice.SpeakingFlagNone
	})

	udp.mu.Lock()
	var gotSpeech [][]byte
	for _, w := range udp.writes {
		if !bytes.Equal(w, voice.SilenceAudioFrame) {
			gotSpeech = append(gotSpeech, w)
		}
	}
	udp.mu.Unlock()

	if len(gotSpeech) != len(wantFrames) {
		t.Fatalf("expected %d speech frames without drops after 5 retries, got %d", len(wantFrames), len(gotSpeech))
	}
	for i := range wantFrames {
		if !bytes.Equal(gotSpeech[i], wantFrames[i]) {
			t.Fatalf("frame[%d] mismatch: got %x want %x", i, gotSpeech[i], wantFrames[i])
		}
	}
	// F7: Abnormal utterance with retries must emit a single summary Warn log.
	// flushUtteranceTelemetry() runs immediately after SetSpeaking(SpeakingFlagNone) returns,
	// so wait for the summary log before asserting the exact count.
	waitUntil(t, 2*time.Second, "F7 jitter/retry summary warning emitted", func() bool {
		return logH.warnCount("voice audio sender jitter/retry detected") >= 1
	})
	if warns := logH.warnCount("voice audio sender jitter/retry detected"); warns != 1 {
		t.Fatalf("expected exactly 1 F7 jitter/retry warning after 5 UDP retries, got %d", warns)
	}
}

type multiChunkTestConn struct {
	voice.Conn
	gw       *controllableGateway
	udp      *timestampedUDP
	dave     godave.Session
	mu       sync.Mutex
	speaking []voice.SpeakingFlags
	sender   voice.AudioSender
	provider voice.OpusFrameProvider
	openCh   chan struct{}
	closeCh  chan struct{}
}

func (c *multiChunkTestConn) Gateway() voice.Gateway { return c.gw }
func (c *multiChunkTestConn) UDP() voice.UDPConn     { return c.udp }
func (c *multiChunkTestConn) DAVE() godave.Session   { return c.dave }
func (c *multiChunkTestConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error {
	if c.openCh != nil {
		select {
		case c.openCh <- struct{}{}:
		default:
		}
	}
	return nil
}
func (c *multiChunkTestConn) Close(_ context.Context) {
	c.mu.Lock()
	s := c.sender
	c.sender = nil
	c.mu.Unlock()
	if s != nil {
		s.Close()
	}
	if c.closeCh != nil {
		select {
		case c.closeCh <- struct{}{}:
		default:
		}
	}
}
func (c *multiChunkTestConn) SetOpusFrameProvider(p voice.OpusFrameProvider) {
	c.mu.Lock()
	c.provider = p
	s := NewVoiceAudioSender(nil, p, c)
	c.sender = s
	c.mu.Unlock()
	s.Open()
}
func (c *multiChunkTestConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	c.mu.Lock()
	c.speaking = append(c.speaking, flags)
	c.mu.Unlock()
	return nil
}

type taggedChunkSynth struct {
	blobs map[string][]byte
}

func (s *taggedChunkSynth) Synthesize(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
	if b, ok := s.blobs[req.Text]; ok {
		return b, false, nil
	}
	return makeDummyOpusLE32(4), false, nil
}

func makeTaggedOpusLE32(tag byte, frames int) []byte {
	var buf bytes.Buffer
	for i := 0; i < frames; i++ {
		pkt := []byte{0x78, tag, byte(i)}
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
		buf.Write(hdr[:])
		buf.Write(pkt)
	}
	return buf.Bytes()
}

func TestF2_SeamlessChunkChainingNoInterChunkSilence(t *testing.T) {
	t.Parallel()

	gw := &controllableGateway{}
	gw.status.Store(int32(voice.StatusReady))
	gw.daveProto.Store(0)
	udp := &timestampedUDP{}
	conn := &multiChunkTestConn{
		gw:      gw,
		udp:     udp,
		dave:    stubDaveReady{},
		closeCh: make(chan struct{}, 1),
	}

	mgr := &fakeVoiceMgr{
		factory: func(_ snowflake.ID) voice.Conn { return conn },
	}
	const (
		chunk1Text = "本日は晴天なり、音声読み上げのテストを実施しています。"
		chunk2Text = "次のチャンクも途切れずにシームレスに再生されることを確認します。"
	)
	synth := &taggedChunkSynth{
		blobs: map[string][]byte{
			chunk1Text: makeTaggedOpusLE32(0x11, 10), // 200ms -> triggers immediate prefetch (< 1500ms lead)
			chunk2Text: makeTaggedOpusLE32(0x22, 6),  // 120ms -> prefetched & chained before chunk1 ends
		},
	}

	p := NewPipeline(synth, nil)
	p.SetVoiceManager(mgr, 900)
	p.silenceFn = func() time.Duration { return 160 * time.Millisecond }
	readyCh := make(chan error, 1)
	if err := p.Join(context.Background(), 1001, 2001, 3001, nil, func(err error) { readyCh <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := <-readyCh; err != nil {
		t.Fatalf("Join ready: %v", err)
	}
	defer func() {
		_ = p.Leave(context.Background(), 1001)
		select {
		case <-conn.closeCh:
		case <-time.After(2 * time.Second):
		}
	}()

	// Wait for initial 5 silence frames to flush before enqueuing the 2-chunk utterance.
	waitUntil(t, 2*time.Second, "initial silence flushed", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) >= 5
	})

	chunksQueued, err := p.EnqueueTextWithMessageID(
		1001,
		3001,
		0,
		chunk1Text+chunk2Text,
		SynthesisRequest{Provider: ProviderOpenJTalk},
		nil,
		40,
		false,
	)
	if err != nil {
		t.Fatalf("EnqueueText: %v", err)
	}
	if chunksQueued != 2 {
		t.Fatalf("expected 2 chunks queued, got %d", chunksQueued)
	}

	waitUntil(t, 3*time.Second, "both chunks played and speaking stopped", func() bool {
		conn.mu.Lock()
		n := len(conn.speaking)
		var last voice.SpeakingFlags
		if n > 0 {
			last = conn.speaking[n-1]
		}
		conn.mu.Unlock()
		return n >= 2 && last == voice.SpeakingFlagNone
	})

	conn.mu.Lock()
	speaking := append([]voice.SpeakingFlags(nil), conn.speaking...)
	conn.mu.Unlock()

	if len(speaking) != 2 || speaking[0] != voice.SpeakingFlagMicrophone || speaking[1] != voice.SpeakingFlagNone {
		t.Fatalf("expected single seamless [Microphone, None] transition across chained chunks, got %v", speaking)
	}

	// Verify chunk1's last frame is immediately followed by chunk2's first frame with 0 silence frames in between.
	udp.mu.Lock()
	writes := append([][]byte(nil), udp.writes...)
	udp.mu.Unlock()

	firstSpeechIdx := -1
	for i, w := range writes {
		if !bytes.Equal(w, voice.SilenceAudioFrame) {
			firstSpeechIdx = i
			break
		}
	}
	if firstSpeechIdx < 0 || firstSpeechIdx+16 > len(writes) {
		t.Fatalf("unexpected speech writes layout: total=%d firstSpeechIdx=%d", len(writes), firstSpeechIdx)
	}
	for i := 0; i < 10; i++ {
		if got := writes[firstSpeechIdx+i]; !bytes.Equal(got, []byte{0x78, 0x11, byte(i)}) {
			t.Fatalf("chunk1 frame[%d] mismatch: got %x", i, got)
		}
	}
	for i := 0; i < 6; i++ {
		if got := writes[firstSpeechIdx+10+i]; !bytes.Equal(got, []byte{0x78, 0x22, byte(i)}) {
			t.Fatalf("chunk2 frame[%d] not seamlessly adjacent (inter-chunk silence inserted?): got %x", i, got)
		}
	}

	// Verify SkipCurrent clears and closes a queued next utterance cleanly.
	sp := newSessionOpusProvider()
	p1 := newUtteranceOpusProvider(makeTaggedOpusLE32(0x31, 4))
	p2 := newUtteranceOpusProvider(makeTaggedOpusLE32(0x32, 4))
	sp.SetUtterance(p1)
	if !sp.QueueNextUtterance(p2) {
		t.Fatal("expected QueueNextUtterance to accept p2 while p1 active")
	}
	sp.SkipCurrent()
	select {
	case <-p2.Done():
	case <-time.After(time.Second):
		t.Fatal("expected SkipCurrent to close queued next utterance immediately")
	}
	sp.Close()
}

type fakeStreamForHysteresis struct {
	mu     sync.Mutex
	frames [][]byte
	idx    int
	done   bool
	doneCh chan struct{}
}

func (s *fakeStreamForHysteresis) WaitPrebuffer(context.Context, int) error { return nil }
func (s *fakeStreamForHysteresis) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idx < len(s.frames) {
		f := s.frames[s.idx]
		s.idx++
		return f, true, nil
	}
	if s.done {
		return nil, false, io.EOF
	}
	return nil, false, nil
}
func (s *fakeStreamForHysteresis) UpstreamDone() <-chan struct{} { return s.doneCh }
func (s *fakeStreamForHysteresis) UpstreamErr() error            { return nil }
func (s *fakeStreamForHysteresis) TotalFrames() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames), s.done
}
func (s *fakeStreamForHysteresis) LastUpstreamProgressUnixNano() int64 { return time.Now().UnixNano() }
func (s *fakeStreamForHysteresis) Close()                              {}

func TestF4b_UnderrunRebufferHysteresis(t *testing.T) {
	t.Parallel()

	// 1. Mid-stream underrun must hold silence until rebufferResumeFrames (6) accumulate.
	fs := &fakeStreamForHysteresis{
		frames: [][]byte{{0x01}},
		doneCh: make(chan struct{}),
	}
	prov := newStreamingUtteranceOpusProvider(fs)

	if f, err := prov.ProvideOpusFrame(); err != nil || !bytes.Equal(f, []byte{0x01}) {
		t.Fatalf("expected frame 0, got %x err=%v", f, err)
	}
	// Underrun tick -> enters rebuffering mode.
	if f, err := prov.ProvideOpusFrame(); err != nil || !bytes.Equal(f, voice.SilenceAudioFrame) {
		t.Fatalf("expected silence on underrun, got %x err=%v", f, err)
	}

	// Drip 3 frames (< 6): must remain in silence hysteresis instead of stuttering 1 frame at a time.
	fs.mu.Lock()
	fs.frames = append(fs.frames, []byte{0x02}, []byte{0x03}, []byte{0x04})
	fs.mu.Unlock()
	if f, err := prov.ProvideOpusFrame(); err != nil || !bytes.Equal(f, voice.SilenceAudioFrame) {
		t.Fatalf("expected rebuffer hysteresis silence with only 3 frames buffered, got %x err=%v", f, err)
	}

	// Add 3 more frames (total 6 buffered == rebufferResumeFrames): must resume immediately!
	fs.mu.Lock()
	fs.frames = append(fs.frames, []byte{0x05}, []byte{0x06}, []byte{0x07})
	fs.mu.Unlock()
	if f, err := prov.ProvideOpusFrame(); err != nil || !bytes.Equal(f, []byte{0x02}) {
		t.Fatalf("expected resume at frame 0x02 once 6 frames buffered, got %x err=%v", f, err)
	}

	// 2. Upstream EOF with < 6 remaining frames must resume immediately without waiting.
	fs2 := &fakeStreamForHysteresis{doneCh: make(chan struct{})}
	prov2 := newStreamingUtteranceOpusProvider(fs2)
	if f, err := prov2.ProvideOpusFrame(); err != nil || !bytes.Equal(f, voice.SilenceAudioFrame) {
		t.Fatalf("expected initial underrun silence, got %x err=%v", f, err)
	}
	fs2.mu.Lock()
	fs2.frames = append(fs2.frames, []byte{0x10}, []byte{0x11})
	fs2.done = true
	close(fs2.doneCh)
	fs2.mu.Unlock()
	if f, err := prov2.ProvideOpusFrame(); err != nil || !bytes.Equal(f, []byte{0x10}) {
		t.Fatalf("expected immediate resume on upstream EOF with 2 frames, got %x err=%v", f, err)
	}
}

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

func TestF4_AdaptivePrebufferThresholdsMultiSentenceAndUnderrunCooldown(t *testing.T) {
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

func TestF5_ParseCgroupCPUMax(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw      string
		wantCPUs int
		wantOK   bool
	}{
		{"max 100000\n", 0, false},
		{"200000 100000\n", 2, true},
		{"50000 100000\n", 1, true},
		{"250000 100000", 3, true},
		{"400000 100000", 4, true},
		{"0 100000", 0, false},
		{"200000 0", 0, false},
		{"bad", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseCgroupCPUMax(tc.raw)
		if got != tc.wantCPUs || ok != tc.wantOK {
			t.Errorf("parseCgroupCPUMax(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.wantCPUs, tc.wantOK)
		}
	}

	// Verify explicit error returns cleanly from lowerChildProcessPriority(0).
	if err := lowerChildProcessPriority(0); err != nil {
		t.Fatalf("lowerChildProcessPriority(0) unexpected error: %v", err)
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
