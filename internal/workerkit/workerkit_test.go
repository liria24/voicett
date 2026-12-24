package workerkit

import (
	"bytes"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoadBaseConfig(t *testing.T) {
	t.Setenv("TESTW_UNIX_SOCKET", "")
	if _, err := LoadBaseConfig("TESTW", 20*time.Second); err == nil {
		t.Fatal("expected error when socket path is empty")
	}

	t.Setenv("TESTW_UNIX_SOCKET", "/tmp/testw.sock")
	t.Setenv("TESTW_UNIX_SOCKET_MODE", "0640")
	t.Setenv("TESTW_IDLE_EXIT_TTL", "15")
	t.Setenv("TESTW_WATCH_STDIN", "true")
	t.Setenv("TESTW_LOG_LEVEL", "debug")

	cfg, err := LoadBaseConfig("TESTW", 20*time.Second)
	if err != nil {
		t.Fatalf("LoadBaseConfig: %v", err)
	}
	if cfg.SocketPath != "/tmp/testw.sock" || cfg.SocketMode != 0o640 || cfg.IdleTTL != 15*time.Second || !cfg.WatchStdin || cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	t.Setenv("TESTW_IDLE_EXIT_TTL", "0s")
	if _, err := LoadBaseConfig("TESTW", 20*time.Second); err == nil {
		t.Fatal("expected error for non-positive TTL")
	}
}

func TestLifecycleAcquireReleaseAndIdleTimer(t *testing.T) {
	exitCh := make(chan struct{}, 1)
	lc := NewLifecycle(40*time.Millisecond, func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	})
	lc.StartIdleTimer()
	defer lc.StopIdleTimer()

	if !lc.TryAcquire() {
		t.Fatal("expected TryAcquire to succeed")
	}
	if armed, _ := lc.IdleTimerState(); armed {
		t.Fatal("expected idle timer disarmed while request is in flight")
	}
	lc.Release()
	if armed, _ := lc.IdleTimerState(); !armed {
		t.Fatal("expected idle timer re-armed after release")
	}

	select {
	case <-exitCh:
	case <-time.After(time.Second):
		t.Fatal("expected idle timer to trigger exit")
	}
	if !lc.IsDraining() {
		t.Fatal("expected draining=true after idle exit")
	}
	if lc.TryAcquire() {
		t.Fatal("expected TryAcquire to fail while draining")
	}
}

func TestHandleUnloadAndHealthAndPrewarm(t *testing.T) {
	var unloads atomic.Int32
	var exits atomic.Int32
	lc := NewLifecycle(time.Minute, func() { exits.Add(1) })
	lc.StartIdleTimer()
	defer lc.StopIdleTimer()

	rec := httptest.NewRecorder()
	HandleHealth(lc, rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 /health, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	HandlePrewarm(lc, rec, httptest.NewRequest(http.MethodPost, "/v1/prewarm", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 /v1/prewarm, got %d", rec.Code)
	}

	// all:true without exit_when_idle must call onUnloadAll without draining or exiting.
	rec = httptest.NewRecorder()
	HandleUnload(lc, func() { unloads.Add(1) }, rec, httptest.NewRequest(http.MethodPost, "/v1/unload", strings.NewReader(`{"all":true,"exit_when_idle":false}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":false`) {
		t.Fatalf("unexpected unload response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if unloads.Load() != 1 || lc.IsDraining() || exits.Load() != 0 {
		t.Fatalf("unexpected state: unloads=%d draining=%v exits=%d", unloads.Load(), lc.IsDraining(), exits.Load())
	}

	// exit_when_idle:true stops idle timer, marks draining, and triggers exit.
	rec = httptest.NewRecorder()
	HandleUnload(lc, nil, rec, httptest.NewRequest(http.MethodPost, "/v1/unload", strings.NewReader(`{"exit_when_idle":true}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exiting":true`) {
		t.Fatalf("unexpected unload exit response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if armed, _ := lc.IdleTimerState(); armed || !lc.IsDraining() {
		t.Fatalf("expected timer stopped and draining=true, armed=%v draining=%v", armed, lc.IsDraining())
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && exits.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if exits.Load() != 1 {
		t.Fatalf("expected 1 exit call, got %d", exits.Load())
	}

	rec = httptest.NewRecorder()
	HandleHealth(lc, rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 /health while draining, got %d", rec.Code)
	}
}

func TestOpusResponseWriterBufferedAndStreaming(t *testing.T) {
	// Small payload is buffered and emits explicit Content-Length.
	rec := httptest.NewRecorder()
	ow := NewOpusResponseWriter(rec)
	if err := ow.WriteChunk([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := ow.WriteChunk([]byte("world")); err != nil {
		t.Fatal(err)
	}
	if ow.Streamed() {
		t.Fatal("expected small payload to stay buffered until Finish")
	}
	ow.Finish()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != "10" || rec.Body.String() != "helloworld" {
		t.Fatalf("unexpected buffered response: code=%d cl=%q body=%q", rec.Code, rec.Header().Get("Content-Length"), rec.Body.String())
	}

	// Payload exceeding MaxBufferedOpusBytes switches to streaming without Content-Length.
	rec2 := httptest.NewRecorder()
	ow2 := NewOpusResponseWriter(rec2)
	big := bytes.Repeat([]byte{0xAB}, MaxBufferedOpusBytes+16)
	if err := ow2.WriteChunk(big); err != nil {
		t.Fatal(err)
	}
	if !ow2.Streamed() {
		t.Fatal("expected large payload to switch to streaming")
	}
	ow2.Finish()
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Length") != "" || rec2.Body.Len() != len(big) {
		t.Fatalf("unexpected streamed response: code=%d cl=%q len=%d", rec2.Code, rec2.Header().Get("Content-Length"), rec2.Body.Len())
	}
}

func TestClampFloatAndHTTPServerTimeouts(t *testing.T) {
	if got := ClampFloat(math.NaN(), 0, 2, 1); got != 1 {
		t.Fatalf("ClampFloat(NaN) = %v, want 1", got)
	}
	if got := ClampFloat(math.Inf(1), 0, 2, 1); got != 1 {
		t.Fatalf("ClampFloat(+Inf) = %v, want 1", got)
	}
	if got := ClampFloat(-5, 0, 2, 1); got != 0 {
		t.Fatalf("ClampFloat(-5) = %v, want 0", got)
	}
	if got := ClampFloat(5, 0, 2, 1); got != 2 {
		t.Fatalf("ClampFloat(5) = %v, want 2", got)
	}

	srv := NewHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("expected all timeouts configured, got %+v", srv)
	}
}
