package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

func TestMain(m *testing.M) {
	if os.Getenv("TEST_FAKE_OPENJTALK") == "1" {
		runFakeOpenJTalkHelper()
		return
	}
	if os.Getenv("TEST_VV_HELPER") == "1" {
		runVoicevoxHelperProcess()
		return
	}
	if os.Getenv("TEST_OJT_HELPER") == "1" {
		runOpenJTalkHelperProcess()
		return
	}
	if os.Getenv("TEST_CHIBI_HELPER") == "1" {
		runChibiHelperProcess()
		return
	}
	os.Exit(m.Run())
}

type testUDSHelperConfig struct {
	socketEnv      string
	pidLogEnv      string
	idleExitEnv    string
	watchStdinEnv  string
	ignoreStdinEnv string
	unloadLogEnv   string
	stopDelayEnv   string
	onTTS          func(w http.ResponseWriter, r *http.Request)
	onPrewarm      func(w http.ResponseWriter, r *http.Request)
	prewarmCounts  bool
}

func appendTestHelperLine(path, line string) {
	if path == "" {
		return
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
}

func runTestUDSHelper(cfg testUDSHelperConfig) {
	sockPath := os.Getenv(cfg.socketEnv)
	if sockPath == "" {
		_, _ = os.Stderr.WriteString("missing " + cfg.socketEnv + "\n")
		os.Exit(1)
	}
	_ = os.MkdirAll(filepath.Dir(sockPath), 0o700)
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		_, _ = os.Stderr.WriteString("listen unix: " + err.Error() + "\n")
		os.Exit(1)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	appendTestHelperLine(os.Getenv(cfg.pidLogEnv), strconv.Itoa(os.Getpid()))

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() { stopOnce.Do(func() { close(stopCh) }) }

	var draining atomic.Bool
	var sawActivity atomic.Bool
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	if idleStr := strings.TrimSpace(os.Getenv(cfg.idleExitEnv)); idleStr != "" {
		if idleMs, err := strconv.Atoi(idleStr); err == nil && idleMs > 0 {
			ttl := time.Duration(idleMs) * time.Millisecond
			go func() {
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopCh:
						return
					case <-ticker.C:
						if sawActivity.Load() && time.Since(time.Unix(0, lastActivity.Load())) >= ttl {
							draining.Store(true)
							triggerStop()
							return
						}
					}
				}
			}()
		}
	}
	if strings.EqualFold(os.Getenv(cfg.watchStdinEnv), "true") &&
		(cfg.ignoreStdinEnv == "" || os.Getenv(cfg.ignoreStdinEnv) != "1") {
		go func() {
			_, _ = io.ReadAll(os.Stdin)
			draining.Store(true)
			if delayStr := strings.TrimSpace(os.Getenv("TEST_VV_STDIN_DELAY_MS")); delayStr != "" {
				if ms, err := strconv.Atoi(delayStr); err == nil && ms > 0 {
					time.Sleep(time.Duration(ms) * time.Millisecond)
				}
			}
			triggerStop()
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if draining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"worker_draining"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	if cfg.onPrewarm != nil {
		mux.HandleFunc("POST /v1/prewarm", func(w http.ResponseWriter, r *http.Request) {
			lastActivity.Store(time.Now().UnixNano())
			if cfg.prewarmCounts {
				sawActivity.Store(true)
			}
			cfg.onPrewarm(w, r)
		})
	}
	mux.HandleFunc("POST /v1/tts", func(w http.ResponseWriter, r *http.Request) {
		lastActivity.Store(time.Now().UnixNano())
		sawActivity.Store(true)
		cfg.onTTS(w, r)
	})
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			All          bool `json:"all"`
			ExitWhenIdle bool `json:"exit_when_idle"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if cfg.unloadLogEnv != "" {
			appendTestHelperLine(os.Getenv(cfg.unloadLogEnv), strconv.FormatBool(req.All)+":"+strconv.FormatBool(req.ExitWhenIdle))
		}
		if req.ExitWhenIdle {
			draining.Store(true)
			if cfg.stopDelayEnv != "" {
				if delayFile := os.Getenv(cfg.stopDelayEnv); delayFile != "" {
					if raw, rErr := os.ReadFile(delayFile); rErr == nil {
						if ms, cErr := strconv.Atoi(strings.TrimSpace(string(raw))); cErr == nil && ms > 0 {
							time.Sleep(time.Duration(ms) * time.Millisecond)
						}
					}
				}
			}
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"exiting":true}`))
			go func() {
				time.Sleep(10 * time.Millisecond)
				triggerStop()
			}()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"exiting":false}`))
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()

	<-stopCh
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	os.Exit(0)
}

func runFakeOpenJTalkHelper() {
	if os.Getenv("TEST_FAKE_OPENJTALK_OVERFLOW") == "1" {
		buf := make([]byte, 64*1024)
		for i := 0; i < 512; i++ { // 32 MiB
			if _, err := os.Stdout.Write(buf); err != nil {
				return
			}
		}
		return
	}
	stdinBytes, _ := io.ReadAll(os.Stdin)
	if logPath := os.Getenv("TEST_FAKE_OPENJTALK_LOG"); logPath != "" {
		rec := struct {
			Args  []string `json:"args"`
			Stdin string   `json:"stdin"`
			Env   []string `json:"env"`
		}{
			Args:  os.Args[1:],
			Stdin: string(stdinBytes),
			Env:   os.Environ(),
		}
		data, _ := json.Marshal(rec)
		_ = os.WriteFile(logPath, data, 0o600)
	}
	wav := makeTestWAV48kMono(4)
	samplePos, sampleNeg := int16(10000), int16(-10000)
	binary.LittleEndian.PutUint16(wav[44:46], uint16(samplePos))
	binary.LittleEndian.PutUint16(wav[46:48], uint16(sampleNeg))
	_, _ = os.Stdout.Write(wav)
}

type fakeVoiceConn struct {
	voice.Conn
	openCh      chan snowflake.ID
	closeCh     chan struct{}
	openGate    chan struct{}
	openErr     error
	providerSeq atomic.Int32
	gateway     voice.Gateway
	udp         voice.UDPConn
	onClose     func(context.Context)
}

func (f *fakeVoiceConn) Open(ctx context.Context, channelID snowflake.ID, _, _ bool) error {
	f.openCh <- channelID
	if f.openGate != nil {
		select {
		case <-f.openGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.openErr
}

func (f *fakeVoiceConn) Close(ctx context.Context) {
	if f.onClose != nil {
		f.onClose(ctx)
	}
	f.closeCh <- struct{}{}
}

func (f *fakeVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {
	f.providerSeq.Add(1)
}

func (f *fakeVoiceConn) Gateway() voice.Gateway { return f.gateway }

func (f *fakeVoiceConn) UDP() voice.UDPConn { return f.udp }

type fakeVoiceMgr struct {
	mu      sync.Mutex
	conn    *fakeVoiceConn
	factory func(guildID snowflake.ID) voice.Conn
}

func (m *fakeVoiceMgr) CreateConn(guildID snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.factory != nil {
		return m.factory(guildID)
	}
	return m.conn
}

func (m *fakeVoiceMgr) GetConn(_ snowflake.ID) voice.Conn { return m.conn }

func (m *fakeVoiceMgr) RemoveConn(_ snowflake.ID) {}

func (m *fakeVoiceMgr) Close(_ context.Context) {}

type fakeOpusEncoder struct {
	lastMonoPCM []byte
}

func makeDummyOpusLE32(frames int) []byte {
	var buf bytes.Buffer
	for i := 0; i < frames; i++ {
		frame := []byte{0xF8, 0xFF, 0xFE}
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
		buf.Write(hdr[:])
		buf.Write(frame)
	}
	return buf.Bytes()
}

func makeDummyOpusBE16(frames int) []byte {
	var buf bytes.Buffer
	for i := 0; i < frames; i++ {
		frame := []byte{0xF8, 0xFF, 0xFE}
		var hdr [2]byte
		binary.BigEndian.PutUint16(hdr[:], uint16(len(frame)))
		buf.Write(hdr[:])
		buf.Write(frame)
	}
	return buf.Bytes()
}

func (e *fakeOpusEncoder) EncodePCM48kMono(pcm []byte) ([]byte, error) {
	e.lastMonoPCM = append([]byte(nil), pcm...)
	return makeDummyOpusLE32(2), nil
}

func makeTestWAV(samples int, channels uint16) []byte {
	dataLen := samples * int(channels) * 2
	buf := make([]byte, 44+dataLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataLen))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], channels)
	binary.LittleEndian.PutUint32(buf[24:28], 48000)
	binary.LittleEndian.PutUint32(buf[28:32], 48000*uint32(channels)*2)
	binary.LittleEndian.PutUint16(buf[32:34], channels*2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataLen))
	return buf
}

func makeTestWAV48kMono(samples int) []byte { return makeTestWAV(samples, 1) }

type stubProvider struct {
	name  string
	calls atomic.Int32
}

func (p *stubProvider) Name() string { return p.name }

func (p *stubProvider) SynthesizeRaw(_ context.Context, _ SynthesisRequest) ([]byte, error) {
	p.calls.Add(1)
	if p.name == ProviderOpenJTalk {
		return makeDummyOpusLE32(1), nil
	}
	return makeDummyOpusLE32(2), nil
}

type fakeInspector struct {
	stageChannels map[snowflake.ID]bool
	memberCounts  map[snowflake.ID]int
	members       map[snowflake.ID]map[snowflake.ID]bool
}

func (f *fakeInspector) IsStageChannel(channelID snowflake.ID) bool {
	return f.stageChannels[channelID]
}

func (f *fakeInspector) NonBotMemberCount(_ snowflake.ID, channelID snowflake.ID) (int, bool) {
	c, ok := f.memberCounts[channelID]
	return c, ok
}

func (f *fakeInspector) IsMemberInChannel(_ snowflake.ID, channelID, userID snowflake.ID) (bool, bool) {
	if f.members == nil {
		return false, false
	}
	return f.members[channelID][userID], true
}

type blockingSynth struct {
	started   chan struct{}
	cancelled chan struct{}
	blob      []byte
}

func (b *blockingSynth) Synthesize(ctx context.Context, _ SynthesisRequest) ([]byte, bool, error) {
	if b.started != nil {
		select {
		case b.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		close(b.cancelled)
		return nil, false, ctx.Err()
	}
	return b.blob, false, nil
}

func waitForAtomic(t *testing.T, v *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if v.Load() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for atomic count %d, got %d", want, v.Load())
}

type recordingProvider struct {
	name   string
	mu     sync.Mutex
	speeds []float64
	texts  []string
	done   chan struct{}
	target int
}

func (p *recordingProvider) Name() string { return p.name }

func (p *recordingProvider) SynthesizeRaw(_ context.Context, req SynthesisRequest) ([]byte, error) {
	p.mu.Lock()
	p.speeds = append(p.speeds, req.SpeedScale)
	p.texts = append(p.texts, req.Text)
	n := len(p.speeds)
	p.mu.Unlock()
	if p.target > 0 && n == p.target && p.done != nil {
		close(p.done)
	}
	return makeDummyOpusLE32(1), nil
}

type spyVoiceUDP struct {
	voice.UDPConn
	record func(string)
}

func (u *spyVoiceUDP) Close() error {
	u.record("udp.Close")
	return nil
}

type spyVoiceGateway struct {
	voice.Gateway
	record func(string)
}

func (g *spyVoiceGateway) Close() {
	g.record("gateway.Close")
}

type orderRecordingSynth struct {
	started chan struct{}
	record  func(string)
}

func (s *orderRecordingSynth) Synthesize(ctx context.Context, _ SynthesisRequest) ([]byte, bool, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	s.record("synthCanceled")
	return nil, false, ctx.Err()
}

type prefetchSpySynth struct {
	mu      sync.Mutex
	calls   []string
	started map[string]chan struct{}
	gate    map[string]chan struct{}
}

func (s *prefetchSpySynth) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	s.mu.Lock()
	s.calls = append(s.calls, req.Text)
	stCh := s.started[req.Text]
	gCh := s.gate[req.Text]
	s.mu.Unlock()
	if stCh != nil {
		select {
		case stCh <- struct{}{}:
		default:
		}
	}
	if gCh != nil {
		select {
		case <-gCh:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	return makeDummyOpusLE32(2), false, nil
}

type callbackInspector struct {
	p      *Pipeline
	called atomic.Bool
}

func (ci *callbackInspector) IsStageChannel(_ snowflake.ID) bool {
	_, _, _ = ci.p.MonitoredChannels(901)
	ci.called.Store(true)
	return false
}

func (ci *callbackInspector) NonBotMemberCount(_, _ snowflake.ID) (int, bool) {
	_, _, _ = ci.p.MonitoredChannels(901)
	return 2, true
}

type drainingFakeVoiceConn struct {
	fakeVoiceConn
	stopCh chan struct{}
}

func (d *drainingFakeVoiceConn) SetOpusFrameProvider(prov voice.OpusFrameProvider) {
	d.fakeVoiceConn.SetOpusFrameProvider(prov)
	go func() {
		for {
			select {
			case <-d.stopCh:
				return
			default:
				if _, err := prov.ProvideOpusFrame(); err != nil {
					time.Sleep(time.Millisecond)
				}
			}
		}
	}()
}

type sequenceBlockingSynth struct {
	onSynth func(ctx context.Context, req SynthesisRequest) ([]byte, bool, error)
}

func (s *sequenceBlockingSynth) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	return s.onSynth(ctx, req)
}

type immediateSynth struct {
	called chan string
	blob   []byte
}

func (s *immediateSynth) Synthesize(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
	if s.called != nil {
		select {
		case s.called <- req.Text:
		default:
		}
	}
	return s.blob, false, nil
}

type stubCloseGateway struct {
	voice.Gateway
	closeFn func()
}

func (g *stubCloseGateway) Close() {
	if g.closeFn != nil {
		g.closeFn()
	}
}

type truncatedBodyRoundTripper struct {
	calls atomic.Int32
}

func (rt *truncatedBodyRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/version" {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`"0.17.1"`)),
			Request:    r,
		}, nil
	}
	if rt.calls.Add(1) == 1 {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte{1, 2})
			_ = pw.CloseWithError(errors.New("simulated mid-body socket reset"))
		}()
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: 100,
			Header:        http.Header{"Content-Type": {"application/x-length-prefixed-opus"}},
			Body:          pr,
			Request:       r,
		}, nil
	}
	blob := makeDummyOpusLE32(1)
	return &http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: int64(len(blob)),
		Header:        http.Header{"Content-Type": {"application/x-length-prefixed-opus"}},
		Body:          io.NopCloser(bytes.NewReader(blob)),
		Request:       r,
	}, nil
}

type blockingRawProvider struct {
	name      string
	calls     atomic.Int32
	started   chan SynthesisRequest
	release   chan struct{}
	canceled  chan struct{}
	blob      []byte
	mu        sync.Mutex
	seenReqs  []SynthesisRequest
	closeOnce sync.Once
}

func (p *blockingRawProvider) Name() string { return p.name }

func (p *blockingRawProvider) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	p.calls.Add(1)
	p.mu.Lock()
	p.seenReqs = append(p.seenReqs, req)
	p.mu.Unlock()
	if p.started != nil {
		select {
		case p.started <- req:
		default:
		}
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			if p.canceled != nil {
				p.closeOnce.Do(func() { close(p.canceled) })
			}
			return nil, ctx.Err()
		}
	}
	if p.blob != nil {
		return p.blob, nil
	}
	return makeDummyOpusLE32(2), nil
}

type mockOpusRescaler struct {
	mu       sync.Mutex
	ratios   []float64
	calls48k atomic.Int32
	err      error
}

func (m *mockOpusRescaler) RescaleOpusMono(_ []byte, sampleRate int, gainRatio float64) ([]byte, error) {
	if sampleRate == ExpectedSampleRate {
		m.calls48k.Add(1)
	}
	m.mu.Lock()
	m.ratios = append(m.ratios, gainRatio)
	m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	// Encode gain marker cleanly inside a valid 1-frame LE32 Opus blob so callers can distinguish rescaled outputs.
	marker := byte(math.Round(gainRatio * 100))
	frame := []byte{0xF8, marker, 0xFE}
	var out bytes.Buffer
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
	out.Write(hdr[:])
	out.Write(frame)
	return out.Bytes(), nil
}

type stubDaveReady struct {
	godave.Session
}

func (stubDaveReady) Ready() bool { return true }

type recordingUDP struct {
	voice.UDPConn
	mu     sync.Mutex
	writes [][]byte
}

func (u *recordingUDP) Write(p []byte) (int, error) {
	u.mu.Lock()
	u.writes = append(u.writes, append([]byte(nil), p...))
	u.mu.Unlock()
	return len(p), nil
}

type stubSenderConn struct {
	voice.Conn
	gw          voice.Gateway
	dave        godave.Session
	udp         voice.UDPConn
	speakingFn  func(voice.SpeakingFlags) error
	mu          sync.Mutex
	speakingLog []voice.SpeakingFlags
}

func (c *stubSenderConn) DAVE() godave.Session { return c.dave }

func (c *stubSenderConn) UDP() voice.UDPConn { return c.udp }

func (c *stubSenderConn) Gateway() voice.Gateway { return c.gw }

func (c *stubSenderConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	if c.speakingFn != nil {
		if err := c.speakingFn(flags); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.speakingLog = append(c.speakingLog, flags)
	c.mu.Unlock()
	return nil
}

type callbackProvider struct {
	name string
	fn   func(ctx context.Context, req SynthesisRequest) ([]byte, error)
}

func (c *callbackProvider) Name() string { return c.name }

func (c *callbackProvider) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	return c.fn(ctx, req)
}

func makeDistinctLE32OpusFrames(count int) [][]byte {
	frames := make([][]byte, count)
	for i := range count {
		frames[i] = []byte{0x10, byte(i >> 8), byte(i & 0xff), 0xAA}
	}
	return frames
}

func encodeLE32Frames(frames [][]byte) []byte {
	var buf bytes.Buffer
	var hdr [4]byte
	for _, f := range frames {
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(f)))
		buf.Write(hdr[:])
		buf.Write(f)
	}
	return buf.Bytes()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
