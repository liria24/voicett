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
	ws.lifecycle.SetClock(func() time.Time { return now }, now)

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

	// 5. Idle exit check respects TTL.
	if ws.lifecycle.ShouldIdleExit() {
		t.Fatal("ShouldIdleExit must be false before TTL")
	}
	now = now.Add(21 * time.Second)
	if !ws.lifecycle.ShouldIdleExit() {
		t.Fatal("ShouldIdleExit must be true after TTL")
	}

	// 6. /v1/unload {all:true, exit_when_idle:true} marks draining and triggers exit.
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
	ws.lifecycle.StartIdleTimer()
	defer ws.lifecycle.StopIdleTimer()

	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("expected event-driven idle timer to trigger exit")
	}
	if !ws.lifecycle.IsDraining() {
		t.Fatal("expected draining=true after idle timer exit")
	}
}

func TestChibiWorkerUnloadExitsOnlyOnExitWhenIdle(t *testing.T) {
	eng := &fakeChibiEngine{}
	var exitCalls atomic.Int32
	ws := newWorkerServer(eng, time.Minute, nil, func() {
		exitCalls.Add(1)
	})
	ws.lifecycle.StartIdleTimer()
	defer ws.lifecycle.StopIdleTimer()
	handler := ws.handler()

	// all:true with exit_when_idle:false must NOT drain or exit chibi-worker.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader([]byte(`{"all":true,"exit_when_idle":false}`))))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":false`) {
		t.Fatalf("expected exiting=false for all=true,exit_when_idle=false, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ws.lifecycle.IsDraining() || exitCalls.Load() != 0 {
		t.Fatalf("expected worker still healthy and non-exiting: draining=%v exits=%d", ws.lifecycle.IsDraining(), exitCalls.Load())
	}
	recHealth := httptest.NewRecorder()
	handler.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/health", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected /health 200 after all=true,exit_when_idle=false, got %d", recHealth.Code)
	}

	// exit_when_idle:true stops idle timer, marks draining, and triggers exit.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/unload", bytes.NewReader([]byte(`{"all":false,"exit_when_idle":true}`))))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":true`) {
		t.Fatalf("expected exiting=true for exit_when_idle=true, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	armedAfter, _ := ws.lifecycle.IdleTimerState()
	if armedAfter || !ws.lifecycle.IsDraining() {
		t.Fatalf("expected idle timer stopped and draining=true, armed=%v draining=%v", armedAfter, ws.lifecycle.IsDraining())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && exitCalls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if exitCalls.Load() != 1 {
		t.Fatalf("expected triggerExit called once, got %d", exitCalls.Load())
	}
}

func TestChibiWorkerHTTPServerTimeouts(t *testing.T) {
	srv := newWorkerHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("expected all worker HTTP timeouts configured, got %+v", srv)
	}
}
