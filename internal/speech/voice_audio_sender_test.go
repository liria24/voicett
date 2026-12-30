package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
)

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

type stubAudioProvider struct {
	mu     sync.Mutex
	frames [][]byte
	closed atomic.Int32
}

func (p *stubAudioProvider) ProvideOpusFrame() ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.frames) == 0 {
		return nil, io.EOF
	}
	f := p.frames[0]
	p.frames = p.frames[1:]
	return f, nil
}

func (p *stubAudioProvider) Close() { p.closed.Add(1) }

func TestVoiceAudioSenderImmediateCloseNoPanicAndIdempotent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		prov := &stubAudioProvider{}
		sender := NewVoiceAudioSender(nil, prov, &stubSenderConn{dave: stubDaveReady{}, udp: &recordingUDP{}})
		sender.Open()
		sender.Close()
		sender.Close()
		synctest.Wait()
		if prov.closed.Load() != 1 {
			t.Fatalf("expected provider closed once, got %d", prov.closed.Load())
		}

		nilSender := NewVoiceAudioSender(nil, nil, nil)
		nilSender.Open()
		nilSender.Close()
		synctest.Wait()
	})
}

func TestVoiceAudioSenderSurvivesTransientReconnectAndRetriesSpeaking(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		prov := &stubAudioProvider{
			frames: [][]byte{{0x01, 0x02}, {0x03, 0x04}},
		}
		udp := &recordingUDP{}
		var speakingAttempts atomic.Int32
		conn := &stubSenderConn{
			dave: stubDaveReady{},
			udp:  udp,
			speakingFn: func(flags voice.SpeakingFlags) error {
				if flags == voice.SpeakingFlagMicrophone && speakingAttempts.Add(1) <= 2 {
					return discord.ErrShardNotReady
				}
				return nil
			},
		}

		sender := NewVoiceAudioSender(nil, prov, conn)
		sender.Open()
		defer sender.Close()

		// Advance enough 20ms ticks for 2 SetSpeaking retries + 2 speech frames + 5 silence frames + stop.
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()

		conn.mu.Lock()
		nSpeak := len(conn.speakingLog)
		var last voice.SpeakingFlags
		if nSpeak > 0 {
			last = conn.speakingLog[nSpeak-1]
		}
		conn.mu.Unlock()
		if nSpeak < 2 || last != voice.SpeakingFlagNone {
			t.Fatalf("expected speaking start + stop, got log len=%d last=%v", nSpeak, last)
		}
		if prov.closed.Load() != 0 {
			t.Fatalf("expected transient ErrShardNotReady NOT to close opusProvider, got %d closes", prov.closed.Load())
		}
		if speakingAttempts.Load() < 3 {
			t.Fatalf("expected SetSpeaking(Microphone) retried until success (>=3), got %d", speakingAttempts.Load())
		}

		udp.mu.Lock()
		defer udp.mu.Unlock()
		if len(udp.writes) != 7 { // 2 speech frames + 5 silence frames
			t.Fatalf("expected 7 UDP writes (2 speech + 5 silence), got %d", len(udp.writes))
		}
		if !bytes.Equal(udp.writes[0], []byte{0x01, 0x02}) || !bytes.Equal(udp.writes[1], []byte{0x03, 0x04}) {
			t.Fatalf("unexpected speech frames written: %x, %x", udp.writes[0], udp.writes[1])
		}
		for i := 2; i < 7; i++ {
			if !bytes.Equal(udp.writes[i], voice.SilenceAudioFrame) {
				t.Fatalf("expected silence frame at index %d, got %x", i, udp.writes[i])
			}
		}
	})
}

type countingDave struct {
	godave.Session
	ready atomic.Bool
	calls atomic.Int32
}

func (d *countingDave) Ready() bool {
	d.calls.Add(1)
	return d.ready.Load()
}

func TestVoiceAudioSenderZeroHzIdleParkAndInstantWake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := newSessionOpusProvider()
		dave := &countingDave{}
		dave.ready.Store(true)
		udp := &recordingUDP{}
		conn := &stubSenderConn{dave: dave, udp: udp}

		sender := NewVoiceAudioSender(nil, stream, conn)
		sender.Open()
		defer sender.Close()

		// Advance past 5 startup silence frames so the sender goroutine enters 0 Hz parked select.
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()

		udp.mu.Lock()
		initialWrites := len(udp.writes)
		udp.mu.Unlock()
		if initialWrites != 5 {
			t.Fatalf("expected 5 initial silence frames flushed, got %d", initialWrites)
		}

		// Parked at 0 Hz: even advancing virtual time by 5 minutes must produce ZERO dave.Ready() calls.
		callsBeforePark := dave.calls.Load()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := dave.calls.Load(); got != callsBeforePark {
			t.Fatalf("expected 0 dave.Ready() CGO calls while parked, got %d -> %d", callsBeforePark, got)
		}

		// Inject an utterance -> sender wakes immediately and transmits 2 speech + 5 silence frames.
		stream.SetUtterance(newUtteranceOpusProvider(makeDummyOpusLE32(2)))
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()

		conn.mu.Lock()
		nSpeak := len(conn.speakingLog)
		var last voice.SpeakingFlags
		if nSpeak > 0 {
			last = conn.speakingLog[nSpeak-1]
		}
		conn.mu.Unlock()
		if nSpeak < 2 || last != voice.SpeakingFlagNone {
			t.Fatalf("expected utterance playback and speaking stop, got n=%d last=%v", nSpeak, last)
		}

		udp.mu.Lock()
		totalWrites := len(udp.writes)
		udp.mu.Unlock()
		if totalWrites != 12 { // 5 initial silence + 2 speech + 5 trailing silence
			t.Fatalf("expected 12 UDP writes total, got %d", totalWrites)
		}

		// Must re-park cleanly at 0 Hz after speaking stops.
		callsAfterSpeech := dave.calls.Load()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := dave.calls.Load(); got != callsAfterSpeech {
			t.Fatalf("expected 0 dave.Ready() calls after returning to idle park, got %d -> %d", callsAfterSpeech, got)
		}
	})
}

func TestVoiceAudioSenderStaysActiveWhileDaveNotReadyOrSpeakingStopRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := newSessionOpusProvider()
		dave := &countingDave{}
		dave.ready.Store(false)
		udp := &recordingUDP{}
		var stopFails atomic.Int32
		conn := &stubSenderConn{
			dave: dave,
			udp:  udp,
			speakingFn: func(flags voice.SpeakingFlags) error {
				if flags == voice.SpeakingFlagNone && stopFails.Add(1) == 1 {
					return discord.ErrShardNotReady
				}
				return nil
			},
		}

		sender := NewVoiceAudioSender(nil, stream, conn)
		sender.Open()
		defer sender.Close()

		// While DAVE is not ready, initial silence frames must wait (not drop or park prematurely).
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		udp.mu.Lock()
		if len(udp.writes) != 0 {
			udp.mu.Unlock()
			t.Fatalf("expected 0 writes before dave.Ready(), got %d", len(udp.writes))
		}
		udp.mu.Unlock()

		dave.ready.Store(true)
		stream.SetUtterance(newUtteranceOpusProvider(makeDummyOpusLE32(1)))

		time.Sleep(400 * time.Millisecond)
		synctest.Wait()

		conn.mu.Lock()
		n := len(conn.speakingLog)
		var last voice.SpeakingFlags
		if n > 0 {
			last = conn.speakingLog[n-1]
		}
		conn.mu.Unlock()
		if n < 2 || last != voice.SpeakingFlagNone {
			t.Fatalf("expected speaking stop retried and succeeded, got n=%d last=%v", n, last)
		}
		if stopFails.Load() < 2 {
			t.Fatalf("expected SetSpeaking(None) retried after ErrShardNotReady, attempts=%d", stopFails.Load())
		}
	})
}

func TestVoiceAudioSenderCloseWhileParkedRaceFree(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := newSessionOpusProvider()
		dave := &countingDave{}
		dave.ready.Store(true)
		udp := &recordingUDP{}
		sender := NewVoiceAudioSender(nil, stream, &stubSenderConn{dave: dave, udp: udp})
		sender.Open()
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		udp.mu.Lock()
		n := len(udp.writes)
		udp.mu.Unlock()
		if n != 5 {
			t.Fatalf("expected 5 initial silence frames before park, got %d", n)
		}
		sender.Close()
		sender.Close()
		synctest.Wait()
	})
}

type failOnceUDP struct {
	voice.UDPConn
	mu       sync.Mutex
	failNext atomic.Bool
	writes   [][]byte
}

func (u *failOnceUDP) Write(p []byte) (int, error) {
	if !bytes.Equal(p, voice.SilenceAudioFrame) && u.failNext.CompareAndSwap(true, false) {
		return 0, net.ErrClosed
	}
	u.mu.Lock()
	u.writes = append(u.writes, append([]byte(nil), p...))
	u.mu.Unlock()
	return len(p), nil
}

func TestVoiceAudioSenderStashesFrameOnTransientUDPWriteError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// Transient net.ErrClosed on udp.Write must stash the 20ms frame and retry on the next tick.
		prov := &stubAudioProvider{
			frames: [][]byte{{0xAA, 0xBB}, {0xCC, 0xDD}},
		}
		udp := &failOnceUDP{}
		udp.failNext.Store(true)
		conn := &stubSenderConn{dave: stubDaveReady{}, udp: udp}

		sender := NewVoiceAudioSender(nil, prov, conn)
		sender.Open()
		defer sender.Close()

		time.Sleep(300 * time.Millisecond)
		synctest.Wait()

		udp.mu.Lock()
		defer udp.mu.Unlock()
		if len(udp.writes) < 7 {
			t.Fatalf("expected >=7 UDP writes (2 speech + 5 silence), got %d", len(udp.writes))
		}
		if !bytes.Equal(udp.writes[0], []byte{0xAA, 0xBB}) || !bytes.Equal(udp.writes[1], []byte{0xCC, 0xDD}) {
			t.Fatalf("expected transient UDP failure frame stashed and delivered in order, got %x, %x", udp.writes[0], udp.writes[1])
		}
	})
}

type controllableGateway struct {
	voice.Gateway
	status    atomic.Int32
	daveProto atomic.Int32
}

func (g *controllableGateway) Status() voice.Status { return voice.Status(g.status.Load()) }

func (g *controllableGateway) DaveProtocolVersion() int { return int(g.daveProto.Load()) }

func (g *controllableGateway) Close() {}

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

func (h *capturingLogHandler) WithGroup(_ string) slog.Handler { return h }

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

func TestAudioSenderNoBurstAfterSlowSetSpeaking(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := newSessionOpusProvider()
		gw := &controllableGateway{}
		gw.status.Store(int32(voice.StatusReady))
		gw.daveProto.Store(0)
		udp := &timestampedUDP{}
		logH := &capturingLogHandler{}

		conn := &stubSenderConn{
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

		// Advance virtual time for initial 5 silence frames and idle park.
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		udp.mu.Lock()
		initWrites := len(udp.writes)
		udp.mu.Unlock()
		if initWrites != 5 {
			t.Fatalf("expected 5 initial silence frames, got %d", initWrites)
		}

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

		// Advance virtual time through 25ms SetSpeaking + 3 speech frames + 5 trailing silence frames.
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()

		udp.mu.Lock()
		totalWrites := len(udp.writes)
		var gap01, gap12 time.Duration
		if totalWrites >= 8 {
			gap01 = udp.timestamps[6].Sub(udp.timestamps[5])
			gap12 = udp.timestamps[7].Sub(udp.timestamps[6])
		}
		udp.mu.Unlock()
		if totalWrites < 13 {
			t.Fatalf("expected >= 13 writes (5 init + 3 speech + 5 trailing silence), got %d", totalWrites)
		}

		if gap01 != 20*time.Millisecond {
			t.Fatalf("expected frame 0->1 gap == 20ms after 25ms slow SetSpeaking (no burst), got %s", gap01)
		}
		if gap12 != 20*time.Millisecond {
			t.Fatalf("expected steady frame 1->2 gap == 20ms, got %s", gap12)
		}
		if warns := logH.warnCount("voice audio sender jitter/retry detected"); warns != 0 {
			t.Fatalf("expected 0 jitter/retry warnings on clean utterance, got %d", warns)
		}

		// Verify fast SetSpeaking (<5ms) does NOT trigger spurious resetPacer on steady-state send().
		fastConn := &stubSenderConn{gw: gw, udp: &timestampedUDP{}, dave: stubDaveReady{}}
		fastProv := &stubAudioProvider{frames: [][]byte{{0x01, 0x02}}}
		fastSender := NewVoiceAudioSender(slog.New(logH), fastProv, fastConn).(*resilientAudioSender)
		_, reset := fastSender.send(nil)
		if reset {
			t.Fatal("expected fast SetSpeaking (<5ms) not to trigger ticker.Reset")
		}
	})
}

func TestAudioSenderGatewayNotReadyPausesAndMultiTickUDPRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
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
		conn := &stubSenderConn{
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
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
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

		time.Sleep(1 * time.Second)
		synctest.Wait()

		conn.mu.Lock()
		nSpeak := len(conn.speakingLog)
		var lastSpeak voice.SpeakingFlags
		if nSpeak > 0 {
			lastSpeak = conn.speakingLog[nSpeak-1]
		}
		conn.mu.Unlock()
		if nSpeak < 2 || lastSpeak != voice.SpeakingFlagNone {
			t.Fatalf("expected speaking on/off after retries, got %v", conn.speakingLog)
		}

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
		if warns := logH.warnCount("voice audio sender jitter/retry detected"); warns != 1 {
			t.Fatalf("expected exactly 1 F7 jitter/retry warning after 5 UDP retries, got %d", warns)
		}
	})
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

func (s *fakeStreamForHysteresis) UpstreamErr() error { return nil }

func (s *fakeStreamForHysteresis) TotalFrames() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames), s.done
}

func (s *fakeStreamForHysteresis) LastUpstreamProgressUnixNano() int64 { return time.Now().UnixNano() }

func (s *fakeStreamForHysteresis) Close() {}

func TestAudioSenderUnderrunRebufferHysteresis(t *testing.T) {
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
