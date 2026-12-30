package workerkit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		exitCh := make(chan struct{}, 1)
		lc := NewLifecycle(20*time.Second, func() {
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
		// Even advancing past IdleTTL while acquired must not trigger exit.
		time.Sleep(30 * time.Second)
		synctest.Wait()
		select {
		case <-exitCh:
			t.Fatal("idle timer must not fire while request is in flight")
		default:
		}

		lc.Release()
		if armed, _ := lc.IdleTimerState(); !armed {
			t.Fatal("expected idle timer re-armed after release")
		}

		time.Sleep(21 * time.Second)
		synctest.Wait()
		select {
		case <-exitCh:
		default:
			t.Fatal("expected idle timer to trigger exit after IdleTTL")
		}
		if !lc.IsDraining() {
			t.Fatal("expected draining=true after idle exit")
		}
		if lc.TryAcquire() {
			t.Fatal("expected TryAcquire to fail while draining")
		}
	})
}

func TestHandleUnloadAndHealthAndPrewarm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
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

		time.Sleep(time.Second)
		synctest.Wait()
		if exits.Load() != 1 {
			t.Fatalf("expected 1 exit call, got %d", exits.Load())
		}

		rec = httptest.NewRecorder()
		HandleHealth(lc, rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 /health while draining, got %d", rec.Code)
		}
	})
}

func TestOpusResponseWriterBufferedAndStreaming(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestRunUnixServerPermissionsValidateTextReadJSON413AndFinishOpus(t *testing.T) {
	t.Parallel()

	// 1. ValidateTTSText empty, over MaxTextRunes, over MaxTextBytes, valid.
	rec := httptest.NewRecorder()
	if ValidateTTSText(rec, "") || rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text expected 400, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	if ValidateTTSText(rec, strings.Repeat("あ", MaxTextRunes+1)) || rec.Code != http.StatusBadRequest {
		t.Fatalf("too many runes expected 400, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	if !ValidateTTSText(rec, "こんにちは") {
		t.Fatal("valid text expected true")
	}

	// 2. ReadJSONBody enforces 413 Payload Too Large above MaxRequestBodyBytes.
	var dst map[string]any
	bigReq := httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader(`{"text":"`+strings.Repeat("a", MaxRequestBodyBytes+32)+`"}`))
	rec = httptest.NewRecorder()
	if ReadJSONBody(rec, bigReq, &dst, false) || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize JSON body expected 413, got %d", rec.Code)
	}

	// 3. FinishOpusResponse writes 500 when not streamed yet, and preserves already-streamed 200 on mid-stream error.
	rec = httptest.NewRecorder()
	ow := NewOpusResponseWriter(rec)
	FinishOpusResponse(rec, ow, slog.Default(), "test-worker", errors.New("synth fail"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("pre-stream FinishOpusResponse error expected 500, got %d", rec.Code)
	}
	rec2 := httptest.NewRecorder()
	ow2 := NewOpusResponseWriter(rec2)
	_ = ow2.WriteChunk(bytes.Repeat([]byte{0x01}, MaxBufferedOpusBytes+8))
	FinishOpusResponse(rec2, ow2, slog.Default(), "test-worker", errors.New("mid-stream fail"))
	if rec2.Code != http.StatusOK {
		t.Fatalf("post-stream FinishOpusResponse must keep 200, got %d", rec2.Code)
	}

	// 4. RunUnixServer removes stale socket, enforces 0600 permissions, serves /health, and cleans up socket on exit.
	sockDir, err := os.MkdirTemp("", "wk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "worker.sock")
	if err := os.WriteFile(sockPath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	listening := make(chan struct{})
	errCh := make(chan error, 1)
	var stopFn func()
	go func() {
		errCh <- RunUnixServer(BaseConfig{
			SocketPath: sockPath,
			SocketMode: DefaultSocketMode,
			IdleTTL:    time.Minute,
		}, slog.Default(), func(triggerStop func()) (http.Handler, *Lifecycle, error) {
			stopFn = triggerStop
			lc := NewLifecycle(time.Minute, triggerStop)
			mux := http.NewServeMux()
			RegisterCommonRoutes(mux, lc, CommonRoutesOptions{EnablePrewarm: true})
			return mux, lc, nil
		}, func() {
			close(listening)
		})
	}()

	select {
	case <-listening:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RunUnixServer listening")
	}

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat unix socket: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("unix socket mode = %04o, want 0600", perm)
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	resp, err := client.Get("http://unix/health")
	if err != nil {
		t.Fatalf("GET /health over UDS: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", resp.StatusCode)
	}

	stopFn()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("RunUnixServer returned error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RunUnixServer shutdown")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected unix socket removed on shutdown, stat err=%v", err)
	}
}

func TestWorkerkitDrainingStateAndErrorResponse(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	lc := NewLifecycle(time.Minute, func() {})
	lc.SetClock(func() time.Time { return now }, now)
	if lc.IsDraining() {
		t.Fatal("fresh Lifecycle must not be draining")
	}
	lc.MarkDraining()
	if !lc.IsDraining() || lc.TryAcquire() {
		t.Fatal("draining Lifecycle must report IsDraining()==true and reject TryAcquire()")
	}

	rec := httptest.NewRecorder()
	WriteDrainingError(rec)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Connection") != "close" || !strings.Contains(rec.Body.String(), "worker_draining") {
		t.Fatalf("unexpected WriteDrainingError response: code=%d conn=%q body=%q", rec.Code, rec.Header().Get("Connection"), rec.Body.String())
	}
}
