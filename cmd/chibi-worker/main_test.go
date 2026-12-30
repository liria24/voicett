package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChibiEngine struct {
	closed  atomic.Bool
	lastReq struct {
		voiceID string
		text    string
		speed   float64
		pitch   float64
		gain    float64
	}
}

func (f *fakeChibiEngine) SynthesizeStream(
	voiceID string,
	text string,
	speed float64,
	pitchSemitones float64,
	gain float64,
	writeChunk func([]byte) error,
) error {
	f.lastReq.voiceID = voiceID
	f.lastReq.text = text
	f.lastReq.speed = speed
	f.lastReq.pitch = pitchSemitones
	f.lastReq.gain = gain
	frame := []byte{0xF8, 0xFF, 0xFE}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
	if err := writeChunk(append(hdr[:], frame...)); err != nil {
		return err
	}
	return writeChunk(append(hdr[:], frame...))
}

func (f *fakeChibiEngine) Close() error {
	f.closed.Store(true)
	return nil
}

func TestChibiWorkerServerEndpointsAndValidation(t *testing.T) {
	t.Parallel()
	eng := &fakeChibiEngine{}
	exitCh := make(chan struct{}, 1)
	ws := newWorkerServer(eng, 20*time.Second, nil, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})

	handler := ws.handler()

	// 1. /health OK.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("GET /health unexpected: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. /v1/prewarm OK.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/prewarm", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/prewarm unexpected: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. /v1/tts rejects empty and overly long text.
	for _, badText := range []string{"   ", strings.Repeat("あ", maxTextRunes+1)} {
		body, _ := json.Marshal(ttsRequest{Text: badText, VoiceID: "mio"})
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid text len=%d, got %d", len(badText), rec.Code)
		}
	}

	// 4. /v1/tts streams valid LE32 Opus frames and clamps parameters.
	body, _ := json.Marshal(ttsRequest{
		Text:       "こんにちは",
		VoiceID:    "MIO",
		SpeedScale: 9.0,
		PitchScale: -99.0,
		VolumeGain: 0.40,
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
	if eng.lastReq.voiceID != "mio" || eng.lastReq.speed != maxSpeedScale || eng.lastReq.pitch != minPitchScale {
		t.Fatalf("unexpected clamped req: %+v", eng.lastReq)
	}

	// 5. /v1/unload {all:true, exit_when_idle:true} marks draining and triggers exit.
	unloadBody := []byte(`{"all":true,"exit_when_idle":true}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader(unloadBody)))
	if rec.Code != http.StatusOK || !ws.lifecycle.IsDraining() {
		t.Fatalf("POST /v1/unload unexpected: code=%d draining=%v", rec.Code, ws.lifecycle.IsDraining())
	}
	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("expected triggerExit called on exit_when_idle=true")
	}

	// 6. /health and /v1/tts return 503 worker_draining once draining.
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

func TestLoadWorkerConfig(t *testing.T) {
	t.Setenv("CHIBI_UNIX_SOCKET", "")
	if _, err := loadWorkerConfig(); err == nil {
		t.Fatal("expected error when CHIBI_UNIX_SOCKET is unset")
	}

	t.Setenv("CHIBI_UNIX_SOCKET", "/tmp/chibi-test.sock")
	t.Setenv("CHIBI_MODELS_DIR", "/opt/models")
	t.Setenv("CHIBI_TTS_MODEL_FILE", "tts.gguf")
	t.Setenv("CHIBI_YOMI_MODEL_FILE", "yomi.gguf")
	t.Setenv("CHIBI_WORDS_FILE", "custom.tsv")
	cfg, err := loadWorkerConfig()
	if err != nil {
		t.Fatalf("loadWorkerConfig: %v", err)
	}
	if cfg.TTSPath != "/opt/models/tts.gguf" || cfg.YomiPath != "/opt/models/yomi.gguf" || cfg.WordsPath != "/opt/models/custom.tsv" {
		t.Fatalf("unexpected paths: %+v", cfg)
	}

	t.Setenv("CHIBI_WORDS_FILE", "NONE")
	cfg, err = loadWorkerConfig()
	if err != nil {
		t.Fatalf("loadWorkerConfig words=NONE: %v", err)
	}
	if cfg.WordsPath != "" {
		t.Fatalf("expected empty WordsPath when CHIBI_WORDS_FILE=NONE, got %q", cfg.WordsPath)
	}
}
