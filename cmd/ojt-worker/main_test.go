package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeEngine struct {
	unloads atomic.Int32
	closed  atomic.Bool
	lastReq struct {
		voicePath string
		text      string
		speed     float64
		pitch     float64
		alpha     *float64
		gain      float64
	}
}

func (f *fakeEngine) SynthesizeStream(
	voicePath string,
	text string,
	speed float64,
	pitch float64,
	alpha *float64,
	gain float64,
	startResponse func(),
	writeChunk func([]byte) error,
) error {
	f.lastReq.voicePath = voicePath
	f.lastReq.text = text
	f.lastReq.speed = speed
	f.lastReq.pitch = pitch
	f.lastReq.alpha = alpha
	f.lastReq.gain = gain
	if startResponse != nil {
		startResponse()
	}
	frame := []byte{0xF8, 0xFF, 0xFE}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
	if err := writeChunk(append(hdr[:], frame...)); err != nil {
		return err
	}
	return writeChunk(append(hdr[:], frame...))
}

func (f *fakeEngine) UnloadVoices() {
	f.unloads.Add(1)
}

func (f *fakeEngine) Close() error {
	f.closed.Store(true)
	return nil
}

func TestWorkerServerEndpointsValidationAndIdleExit(t *testing.T) {
	voiceDir := t.TempDir()
	meiDir := filepath.Join(voiceDir, "mei")
	if err := os.MkdirAll(meiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	voiceFile := filepath.Join(meiDir, "mei_normal.htsvoice")
	if err := os.WriteFile(voiceFile, []byte("stub-voice"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := &fakeEngine{}
	exitCh := make(chan struct{}, 1)
	now := time.Unix(1750000000, 0).UTC()
	ws, err := newWorkerServer(voiceDir, eng, 30*time.Second, nil, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ws.nowFn = func() time.Time { return now }
	ws.lastActivity = now

	handler := ws.handler()

	// 1. /health OK.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("GET /health unexpected: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. /v1/tts rejects traversal and invalid extension.
	for _, bad := range []string{"../evil.htsvoice", "/etc/passwd", "mei/readme.txt", "mei/missing.htsvoice"} {
		body, _ := json.Marshal(ttsRequest{Text: "テスト", VoiceRelPath: bad})
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for voice %q, got %d (%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// 3. /v1/tts rejects empty and overly long text.
	for _, badText := range []string{"   ", strings.Repeat("あ", maxTextRunes+1)} {
		body, _ := json.Marshal(ttsRequest{Text: badText, VoiceRelPath: "mei/mei_normal.htsvoice"})
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid text len=%d, got %d", len(badText), rec.Code)
		}
	}

	// 4. /v1/tts streams valid LE32 Opus frames and clamps parameters.
	alpha := 0.99
	body, _ := json.Marshal(ttsRequest{
		Text:         "おはよう\nテスト",
		VoiceRelPath: "mei/mei_normal.htsvoice",
		SpeedScale:   9.0,
		PitchScale:   -50.0,
		AlphaScale:   &alpha,
		VolumeGain:   0.40,
	})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/tts failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-length-prefixed-opus" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if rec.Body.Len() != 14 {
		t.Fatalf("expected 2x (4+3)=14 bytes streamed, got %d", rec.Body.Len())
	}
	if cl := rec.Header().Get("Content-Length"); cl != "14" {
		t.Fatalf("expected Content-Length=14 for buffered TTS response, got %q", cl)
	}
	if eng.lastReq.text != "おはよう テスト" || eng.lastReq.speed != maxSpeedScale || eng.lastReq.pitch != minPitchScale || eng.lastReq.alpha == nil || *eng.lastReq.alpha != maxAlphaScale {
		t.Fatalf("unexpected clamped req: %+v", eng.lastReq)
	}

	// 5. Idle exit check respects TTL.
	if ws.shouldIdleExit() {
		t.Fatal("shouldIdleExit must be false before TTL")
	}
	now = now.Add(31 * time.Second)
	if !ws.shouldIdleExit() {
		t.Fatal("shouldIdleExit must be true after TTL")
	}

	// 6. /v1/unload {all:true, exit_when_idle:true} unloads voices, marks draining, and triggers exit.
	unloadBody := []byte(`{"all":true,"exit_when_idle":true}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader(unloadBody)))
	if rec.Code != http.StatusOK || eng.unloads.Load() != 1 || !ws.draining.Load() {
		t.Fatalf("POST /v1/unload unexpected: code=%d unloads=%d draining=%v", rec.Code, eng.unloads.Load(), ws.draining.Load())
	}
	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("expected triggerExit called on exit_when_idle=true")
	}

	// 7. /health and /v1/tts return 503 worker_draining once draining.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "worker_draining") {
		t.Fatalf("expected 503 worker_draining on /health, got %d (%s)", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", bytes.NewReader(body)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /v1/tts while draining, got %d", rec.Code)
	}
}

func TestLoadWorkerConfigLRUVoices(t *testing.T) {
	t.Setenv("OJT_UNIX_SOCKET", "/tmp/ojt-test.sock")

	t.Setenv("OJT_LRU_VOICES", "")
	cfg, err := loadWorkerConfig()
	if err != nil || cfg.LRUVoices != 3 {
		t.Fatalf("default LRUVoices = %d (err=%v), want 3", cfg.LRUVoices, err)
	}

	t.Setenv("OJT_LRU_VOICES", "0")
	cfg, err = loadWorkerConfig()
	if err != nil || cfg.LRUVoices != 1 {
		t.Fatalf("clamped low LRUVoices = %d (err=%v), want 1", cfg.LRUVoices, err)
	}

	t.Setenv("OJT_LRU_VOICES", "2")
	cfg, err = loadWorkerConfig()
	if err != nil || cfg.LRUVoices != 2 {
		t.Fatalf("LRUVoices=2 got %d (err=%v), want 2", cfg.LRUVoices, err)
	}

	t.Setenv("OJT_LRU_VOICES", "5")
	cfg, err = loadWorkerConfig()
	if err != nil || cfg.LRUVoices != 3 {
		t.Fatalf("clamped high LRUVoices = %d (err=%v), want 3", cfg.LRUVoices, err)
	}
}

func TestOJTWorkerEventDrivenIdleTimer(t *testing.T) {
	voiceDir := t.TempDir()
	eng := &fakeEngine{}
	exitCh := make(chan struct{}, 1)
	ws, err := newWorkerServer(voiceDir, eng, 40*time.Millisecond, nil, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ws.startIdleTimer()
	defer ws.stopIdleTimer()

	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("expected event-driven idle timer to trigger exit")
	}
	if !ws.draining.Load() {
		t.Fatal("expected draining=true after idle timer exit")
	}
}

func TestOJTWorkerUnloadContractAndIdleTimerStop(t *testing.T) {
	voiceDir := t.TempDir()
	eng := &fakeEngine{}
	var exitCalls atomic.Int32
	ws, err := newWorkerServer(voiceDir, eng, time.Minute, nil, func() {
		exitCalls.Add(1)
	})
	if err != nil {
		t.Fatal(err)
	}
	ws.startIdleTimer()
	defer ws.stopIdleTimer()
	handler := ws.handler()

	// all:true with exit_when_idle:false unloads voices without draining or exiting.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader([]byte(`{"all":true,"exit_when_idle":false}`))))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":false`) {
		t.Fatalf("unexpected unload(exit_when_idle=false) response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if eng.unloads.Load() != 1 || ws.draining.Load() || exitCalls.Load() != 0 {
		t.Fatalf("unexpected state after unload(exit_when_idle=false): unloads=%d draining=%v exits=%d",
			eng.unloads.Load(), ws.draining.Load(), exitCalls.Load())
	}

	ws.inFlightMu.Lock()
	timerBefore := ws.idleTimer
	genBefore := ws.idleTimerGen
	ws.inFlightMu.Unlock()
	if timerBefore == nil {
		t.Fatal("expected idle timer still armed after exit_when_idle=false")
	}

	// exit_when_idle:true stops the idle timer, marks draining, and triggers exit.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader([]byte(`{"all":true,"exit_when_idle":true}`))))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":true`) {
		t.Fatalf("unexpected unload(exit_when_idle=true) response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	ws.inFlightMu.Lock()
	timerAfter := ws.idleTimer
	genAfter := ws.idleTimerGen
	ws.inFlightMu.Unlock()
	if timerAfter != nil || genAfter <= genBefore {
		t.Fatalf("expected stopIdleTimerLocked called on exit_when_idle=true: timer=%v gen=%d->%d", timerAfter, genBefore, genAfter)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && exitCalls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if exitCalls.Load() != 1 {
		t.Fatalf("expected triggerExit called once, got %d", exitCalls.Load())
	}
}

func TestEvictOJTPageCacheExcludesSharedDictFiles(t *testing.T) {
	orig := evictFilePageCacheFn
	defer func() { evictFilePageCacheFn = orig }()

	var evicted []string
	evictFilePageCacheFn = func(path string) {
		evicted = append(evicted, path)
	}

	evictOJTPageCache([]string{"/usr/share/hts-voice/mei/mei_normal.htsvoice", ""})
	if len(evicted) != 1 || evicted[0] != "/usr/share/hts-voice/mei/mei_normal.htsvoice" {
		t.Fatalf("expected only private .htsvoice path evicted, got %v", evicted)
	}
	for _, p := range evicted {
		for _, dictFile := range []string{"sys.dic", "matrix.bin", "char.bin", "unk.dic"} {
			if strings.Contains(p, dictFile) {
				t.Fatalf("ojt-worker must not evict shared naist-jdic file %q (got %v)", dictFile, evicted)
			}
		}
	}
}

func TestOJTWorkerHTTPServerTimeouts(t *testing.T) {
	srv := newWorkerHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("expected all worker HTTP timeouts configured, got %+v", srv)
	}
}
