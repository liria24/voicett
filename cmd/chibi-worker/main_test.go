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
	startResponse func(),
	writeChunk func([]byte) error,
) error {
	f.lastReq.voiceID = voiceID
	f.lastReq.text = text
	f.lastReq.speed = speed
	f.lastReq.pitch = pitchSemitones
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

func (f *fakeChibiEngine) Close() error {
	f.closed.Store(true)
	return nil
}

func TestChibiWorkerServerEndpointsValidationAndIdleExit(t *testing.T) {
	eng := &fakeChibiEngine{}
	exitCh := make(chan struct{}, 1)
	now := time.Unix(1750000000, 0).UTC()
	ws := newWorkerServer(eng, 20*time.Second, nil, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})
	ws.nowFn = func() time.Time { return now }
	ws.lastActivity = now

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
	if eng.lastReq.voiceID != "mio" || eng.lastReq.speed != maxSpeedScale || eng.lastReq.pitch != minPitchScale {
		t.Fatalf("unexpected clamped req: %+v", eng.lastReq)
	}

	// 5. Idle exit check respects TTL.
	if ws.shouldIdleExit() {
		t.Fatal("shouldIdleExit must be false before TTL")
	}
	now = now.Add(21 * time.Second)
	if !ws.shouldIdleExit() {
		t.Fatal("shouldIdleExit must be true after TTL")
	}

	// 6. /v1/unload {all:true, exit_when_idle:true} marks draining and triggers exit.
	unloadBody := []byte(`{"all":true,"exit_when_idle":true}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader(unloadBody)))
	if rec.Code != http.StatusOK || !ws.draining.Load() {
		t.Fatalf("POST /v1/unload unexpected: code=%d draining=%v", rec.Code, ws.draining.Load())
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

func TestChibiWorkerEventDrivenIdleTimer(t *testing.T) {
	eng := &fakeChibiEngine{}
	exitCh := make(chan struct{}, 1)
	ws := newWorkerServer(eng, 40*time.Millisecond, nil, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})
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
