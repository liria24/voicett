package speech

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runChibiHelperProcess() {
	sockPath := os.Getenv("CHIBI_UNIX_SOCKET")
	if sockPath == "" {
		_, _ = os.Stderr.WriteString("missing CHIBI_UNIX_SOCKET\n")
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

	if pidLog := os.Getenv("TEST_CHIBI_PID_LOG"); pidLog != "" {
		if f, fErr := os.OpenFile(pidLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); fErr == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
			_ = f.Close()
		}
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() { close(stopCh) })
	}

	var draining atomic.Bool
	var sawActivity atomic.Bool
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	if idleStr := strings.TrimSpace(os.Getenv("TEST_CHIBI_IDLE_EXIT_MS")); idleStr != "" {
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
	if strings.EqualFold(os.Getenv("CHIBI_WATCH_STDIN"), "true") {
		go func() {
			_, _ = io.ReadAll(os.Stdin)
			draining.Store(true)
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
	mux.HandleFunc("POST /v1/prewarm", func(w http.ResponseWriter, _ *http.Request) {
		lastActivity.Store(time.Now().UnixNano())
		sawActivity.Store(true)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("POST /v1/tts", func(w http.ResponseWriter, r *http.Request) {
		lastActivity.Store(time.Now().UnixNano())
		sawActivity.Store(true)
		if behFile := os.Getenv("TEST_CHIBI_TTS_BEHAVIOR"); behFile != "" {
			raw, _ := os.ReadFile(behFile)
			if strings.TrimSpace(string(raw)) == "503_once" {
				_ = os.Remove(behFile)
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"worker_draining"}`))
				return
			}
		}
		var req chibiWorkerTTSRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if textLog := os.Getenv("TEST_CHIBI_TEXT_LOG"); textLog != "" {
			if f, fErr := os.OpenFile(textLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); fErr == nil {
				_, _ = f.WriteString(req.VoiceID + ":" + req.Text + "\n")
				_ = f.Close()
			}
		}
		w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
		_, _ = w.Write(makeDummyOpusLE32(2))
	})
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExitWhenIdle bool `json:"exit_when_idle"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ExitWhenIdle {
			draining.Store(true)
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

func newTestChibiSupervisor(t *testing.T, extraEnv []string, stopGrace time.Duration) *ChibiSupervisor {
	t.Helper()
	dir, err := os.MkdirTemp("", "chibitest-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	env := append([]string{"TEST_CHIBI_HELPER=1"}, platformBaseTestEnv()...)
	env = append(env, extraEnv...)

	return NewChibiSupervisor(ChibiSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(dir, "chibi.sock"),
		StopGrace:           stopGrace,
		StartupTimeout:      3 * time.Second,
		HealthPollInterval:  15 * time.Millisecond,
		InitialCrashBackoff: 80 * time.Millisecond,
		MaxCrashBackoff:     320 * time.Millisecond,
		KillGrace:           1 * time.Second,
		euidFn:              func() int { return 1000 },
		skipJemallocPreload: true,
		testEnv:             env,
	}, nil)
}

func TestChibiSupervisorEnvAllowlistAndPrivilegeConfig(t *testing.T) {
	secrets := map[string]string{
		"DISCORD_TOKEN":          "secret-discord",
		"TELEMETRY_BEARER_TOKEN": "secret-tel",
		"VOICEVOX_API_KEY":       "secret-vv",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}

	rootSup := NewChibiSupervisor(ChibiSupervisorConfig{
		BinaryPath: DefaultChibiWorkerBin,
		euidFn:     func() int { return 0 },
	}, nil)
	if got := rootSup.ResolvedSocketPath(); got != "/run/chibi/chibi.sock" {
		t.Fatalf("unexpected root socket path: %q", got)
	}
	if got := rootSup.ResolvedSocketMode(); got != "0660" {
		t.Fatalf("unexpected root socket mode: %q", got)
	}
	envJoined := strings.Join(rootSup.BuildChildEnv(), "\n")
	for k, v := range secrets {
		if strings.Contains(envJoined, k+"=") || strings.Contains(envJoined, v) {
			t.Fatalf("secret %s leaked into chibi-worker env", k)
		}
	}
	for _, want := range []string{
		"LD_PRELOAD=libjemalloc.so.2",
		"MALLOC_CONF=background_thread:true,dirty_decay_ms:500,muzzy_decay_ms:0,narenas:1",
		"CHIBI_UNIX_SOCKET=/run/chibi/chibi.sock",
		"CHIBI_UNIX_SOCKET_MODE=0660",
		"CHIBI_WATCH_STDIN=true",
		"CHIBI_IDLE_EXIT_TTL=20s",
		"CHIBI_MODELS_DIR=/var/lib/chibi",
		"GOMEMLIMIT=16MiB",
		"GOGC=50",
	} {
		if !strings.Contains(envJoined, want) {
			t.Fatalf("chibi-worker env missing %q\nenv:\n%s", want, envJoined)
		}
	}
	assertCommandCredential(t, rootSup.buildCommand(nil, nil), true)

	nonRootSup := NewChibiSupervisor(ChibiSupervisorConfig{
		BinaryPath: DefaultChibiWorkerBin,
		euidFn:     func() int { return 1000 },
	}, nil)
	if !strings.Contains(nonRootSup.ResolvedSocketPath(), "bots-chibi-1000") || nonRootSup.ResolvedSocketMode() != "0600" {
		t.Fatalf("unexpected non-root fallback: path=%q mode=%q", nonRootSup.ResolvedSocketPath(), nonRootSup.ResolvedSocketMode())
	}
	assertCommandCredential(t, nonRootSup.buildCommand(nil, nil), false)
}

func TestChibiProviderWorkerLifecycleRetryPrewarmAndUnload(t *testing.T) {
	pidDir, err := os.MkdirTemp("", "chibilog-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")
	behFile := filepath.Join(pidDir, "tts-beh.txt")
	textLog := filepath.Join(pidDir, "texts.log")

	var beforeLoadCalls atomic.Int32
	sup := newTestChibiSupervisor(t, []string{
		"TEST_CHIBI_PID_LOG=" + pidLog,
		"TEST_CHIBI_TTS_BEHAVIOR=" + behFile,
		"TEST_CHIBI_TEXT_LOG=" + textLog,
		"TEST_CHIBI_IDLE_EXIT_MS=180",
	}, 200*time.Millisecond)
	p := NewChibiProvider(ChibiConfig{
		supervisor: sup,
		BeforeLoad: func(_ context.Context) { beforeLoadCalls.Add(1) },
	}, nil)
	defer func() { _ = p.Close() }()

	if !p.UsingWorker() || p.Supervisor() != sup || p.IsLoaded() {
		t.Fatalf("unexpected initial chibi worker state: using=%v loaded=%v", p.UsingWorker(), p.IsLoaded())
	}

	// 1. Prewarm spawns worker once and invokes BeforeLoad.
	if err := p.Prewarm(context.Background()); err != nil {
		t.Fatalf("Prewarm: %v", err)
	}
	if !p.IsLoaded() || beforeLoadCalls.Load() != 1 {
		t.Fatalf("expected loaded with 1 BeforeLoad call, loaded=%v calls=%d", p.IsLoaded(), beforeLoadCalls.Load())
	}

	// 2. Concurrent SynthesizeRaw reuses the spawned PID and expands fractions.
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Go(func() {
			blob, sErr := p.SynthesizeRaw(context.Background(), SynthesisRequest{
				Provider: ProviderChibi,
				VoiceID:  "mio",
				Text:     "確率1/4です",
			})
			if sErr == nil && len(blob) == 0 {
				errs <- os.ErrInvalid
				return
			}
			errs <- sErr
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent chibi worker SynthesizeRaw failed: %v", e)
		}
	}
	if pids := readLines(pidLog); len(pids) != 1 {
		t.Fatalf("expected 1 spawned chibi-worker PID, got %v", pids)
	}
	if texts := readLines(textLog); len(texts) == 0 || texts[0] != "mio:確率4分の1です" {
		t.Fatalf("expected preprocessed fraction sent to chibi-worker, got %v", texts)
	}

	// 3. 503 worker_draining retries ONCE and spawns a fresh worker.
	if err := os.WriteFile(behFile, []byte("503_once"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderChibi,
		VoiceID:  "yamato",
		Text:     "リカバリ",
	})
	if err != nil || len(blob) == 0 {
		t.Fatalf("expected 503 retry recovery, got len=%d err=%v", len(blob), err)
	}
	if pids := readLines(pidLog); len(pids) != 2 {
		t.Fatalf("expected 2 PIDs after 503 restart, got %v", pids)
	}

	// 4. TryUnloadIfIdleFor respects cooldown, then stops worker once elapsed.
	if p.TryUnloadIfIdleFor(5 * time.Second) {
		t.Fatal("expected TryUnloadIfIdleFor=false within cooldown")
	}
	time.Sleep(30 * time.Millisecond)
	if !p.TryUnloadIfIdleFor(15 * time.Millisecond) {
		t.Fatal("expected TryUnloadIfIdleFor=true after cooldown")
	}
	if p.IsLoaded() || sup.State() != StateStopped {
		t.Fatalf("expected chibi-worker stopped after TryUnloadIfIdleFor, state=%s", sup.State())
	}

	// 5. Cold start + idle auto-exit returns to StateStopped without leaving zombie.
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderChibi,
		VoiceID:  "mio",
		Text:     "自動終了テスト",
	}); err != nil {
		t.Fatalf("SynthesizeRaw for idle exit: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sup.State() != StateStopped {
		time.Sleep(15 * time.Millisecond)
	}
	if sup.State() != StateStopped {
		t.Fatalf("expected idle auto-exit to stop chibi-worker, state=%s", sup.State())
	}
	if runtime.GOOS != "windows" {
		pids := readLines(pidLog)
		if lastPID, err := strconv.Atoi(pids[len(pids)-1]); err == nil && isProcessAlive(lastPID) {
			t.Fatalf("expected idle-exited PID %d reaped", lastPID)
		}
	}
}

func TestChibiWorkerBeforeLoadCoalescedOnConcurrentColdStart(t *testing.T) {
	sup := newTestChibiSupervisor(t, nil, 2*time.Second)
	var beforeLoadCalls atomic.Int32
	p := NewChibiProvider(ChibiConfig{
		MaxConcurrency: 4,
		supervisor:     sup,
		BeforeLoad: func(_ context.Context) {
			beforeLoadCalls.Add(1)
			time.Sleep(30 * time.Millisecond)
		},
	}, nil)
	defer func() { _ = p.Close() }()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			_, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
				Provider: ProviderChibi,
				VoiceID:  "mio",
				Text:     "同時コールド",
			})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent cold chibi SynthesizeRaw failed: %v", err)
		}
	}
	if got := beforeLoadCalls.Load(); got != 1 {
		t.Fatalf("expected BeforeLoad called strictly once on concurrent cold start, got %d", got)
	}

	// Warm synthesis and warm prewarm must NOT re-invoke BeforeLoad.
	if err := p.Prewarm(context.Background()); err != nil {
		t.Fatalf("warm Prewarm failed: %v", err)
	}
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderChibi,
		VoiceID:  "mio",
		Text:     "ウォーム",
	}); err != nil {
		t.Fatalf("warm SynthesizeRaw failed: %v", err)
	}
	if got := beforeLoadCalls.Load(); got != 1 {
		t.Fatalf("expected BeforeLoad skipped while chibi-worker is running, got %d", got)
	}
}
