package speech

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func runOpenJTalkHelperProcess() {
	runTestUDSHelper(testUDSHelperConfig{
		socketEnv:     "OJT_UNIX_SOCKET",
		pidLogEnv:     "TEST_OJT_PID_LOG",
		idleExitEnv:   "TEST_OJT_IDLE_EXIT_MS",
		watchStdinEnv: "OJT_WATCH_STDIN",
		onTTS: func(w http.ResponseWriter, _ *http.Request) {
			if behFile := os.Getenv("TEST_OJT_TTS_BEHAVIOR"); behFile != "" {
				raw, _ := os.ReadFile(behFile)
				if strings.TrimSpace(string(raw)) == "503_once" {
					_ = os.Remove(behFile)
					w.Header().Set("Connection", "close")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"worker_draining"}`))
					return
				}
			}
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(2))
		},
	})
}

func newTestOJTSupervisor(t *testing.T, extraEnv []string, stopGrace time.Duration) *OpenJTalkSupervisor {
	t.Helper()
	dir, err := os.MkdirTemp("", "ojttest-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	env := append([]string{"TEST_OJT_HELPER=1"}, platformBaseTestEnv()...)
	env = append(env, extraEnv...)

	return NewOpenJTalkSupervisor(OpenJTalkSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(dir, "ojt.sock"),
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

func TestOpenJTalkSupervisorEnvAllowlistAndPrivilegeConfig(t *testing.T) {
	secrets := map[string]string{
		"LIRIA_DISCORD_TOKEN":    "secret-liria",
		"TTS_DISCORD_TOKEN":      "secret-tts",
		"VRCITEMS_CLIENT_SECRET": "secret-client",
		"OAUTH_STATE_SECRET":     "secret-oauth",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}

	rootSup := NewOpenJTalkSupervisor(OpenJTalkSupervisorConfig{
		BinaryPath: DefaultOpenJTalkWorkerBin,
		euidFn:     func() int { return 0 },
	}, nil)
	if got := rootSup.ResolvedSocketPath(); got != "/run/openjtalk/openjtalk.sock" {
		t.Fatalf("unexpected root socket path: %q", got)
	}
	if got := rootSup.ResolvedSocketMode(); got != "0660" {
		t.Fatalf("unexpected root socket mode: %q", got)
	}
	envList := rootSup.BuildChildEnv()
	envJoined := strings.Join(envList, "\n")
	for k, v := range secrets {
		if strings.Contains(envJoined, k+"=") || strings.Contains(envJoined, v) {
			t.Fatalf("secret %s leaked into ojt-worker env", k)
		}
	}
	envMap := make(map[string]string, len(envList))
	for _, kv := range envList {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	for k, want := range map[string]string{
		"LD_PRELOAD":           "libjemalloc.so.2",
		"OJT_UNIX_SOCKET":      "/run/openjtalk/openjtalk.sock",
		"OJT_UNIX_SOCKET_MODE": "0660",
		"OJT_WATCH_STDIN":      "true",
	} {
		if got, ok := envMap[k]; !ok || got != want {
			t.Fatalf("ojt-worker env %s = %q (present=%v), want %q\nenv:\n%s", k, got, ok, want, envJoined)
		}
	}
	for _, k := range []string{
		"MALLOC_CONF",
		"OJT_IDLE_EXIT_TTL",
		"OJT_LRU_VOICES",
		"OJT_MAX_SLOTS",
		"GOMEMLIMIT",
		"GOGC",
	} {
		if strings.TrimSpace(envMap[k]) == "" {
			t.Fatalf("ojt-worker env missing non-empty %s\nenv:\n%s", k, envJoined)
		}
	}
	assertCommandCredential(t, rootSup.buildCommand(nil, nil), true)

	nonRootSup := NewOpenJTalkSupervisor(OpenJTalkSupervisorConfig{
		BinaryPath: DefaultOpenJTalkWorkerBin,
		euidFn:     func() int { return 1000 },
	}, nil)
	if !strings.Contains(nonRootSup.ResolvedSocketPath(), "bots-openjtalk-1000") || nonRootSup.ResolvedSocketMode() != "0600" {
		t.Fatalf("unexpected non-root fallback: path=%q mode=%q", nonRootSup.ResolvedSocketPath(), nonRootSup.ResolvedSocketMode())
	}
	assertCommandCredential(t, nonRootSup.buildCommand(nil, nil), false)
}

func TestOpenJTalkProviderWorkerLifecycleRetryAndIdleExit(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "ojtlog-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")
	behFile := filepath.Join(pidDir, "tts-beh.txt")

	sup := newTestOJTSupervisor(t, []string{
		"TEST_OJT_PID_LOG=" + pidLog,
		"TEST_OJT_TTS_BEHAVIOR=" + behFile,
		"TEST_OJT_IDLE_EXIT_MS=600",
	}, 90*time.Millisecond)
	p := NewOpenJTalkProvider(OpenJTalkConfig{
		supervisor: sup,
	}, nil)
	defer func() { _ = p.Shutdown(context.Background()) }()

	if !p.UsingWorker() || p.Supervisor() != sup {
		t.Fatal("expected OpenJTalkProvider using injected worker supervisor")
	}

	// 1. Concurrent SynthesizeRaw coalesces onto 1 spawned PID.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			blob, sErr := p.SynthesizeRaw(context.Background(), SynthesisRequest{
				Provider: ProviderOpenJTalk,
				VoiceID:  "mei_normal",
				Text:     "テストです",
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
			t.Fatalf("concurrent worker SynthesizeRaw failed: %v", e)
		}
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 spawned ojt-worker PID, got %v", pids)
	}

	// 2. 503 worker_draining retries ONCE and spawns a fresh worker.
	if err := os.WriteFile(behFile, []byte("503_once"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk,
		VoiceID:  "mei_happy",
		Text:     "リカバリテスト",
	})
	if err != nil || len(blob) == 0 {
		t.Fatalf("expected 503 retry recovery, got len=%d err=%v", len(blob), err)
	}
	if got := readLines(pidLog); len(got) != 2 {
		t.Fatalf("expected 2 PIDs after 503 restart, got %v", got)
	}

	// 3. CancelScheduledStop keeps worker alive past StopGrace (90ms) without respawning.
	p.ScheduleStop()
	time.Sleep(25 * time.Millisecond)
	p.CancelScheduledStop()
	time.Sleep(110 * time.Millisecond)
	if sup.State() != StateRunning || !sup.IsRunning() {
		t.Fatalf("CancelScheduledStop failed to keep worker alive past StopGrace: state=%s", sup.State())
	}
	if blob, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk,
		VoiceID:  "mei_normal",
		Text:     "継続確認",
	}); err != nil || len(blob) == 0 {
		t.Fatalf("expected live synthesis after CancelScheduledStop, got len=%d err=%v", len(blob), err)
	}
	if got := readLines(pidLog); len(got) != 2 {
		t.Fatalf("expected CancelScheduledStop to reuse PID #2 without respawn, got %v", got)
	}

	// 4. After activity ceases, worker idle auto-exit returns supervisor to StateStopped.
	waitForSupervisorStopped(t, sup, 2*time.Second)
	if runtime.GOOS != "windows" {
		if lastPID, err := strconv.Atoi(readLines(pidLog)[1]); err == nil && isProcessAlive(lastPID) {
			t.Fatalf("expected idle-exited PID %d reaped", lastPID)
		}
	}
}

func TestOpenJTalkProviderTryEvictIfIdleFor(t *testing.T) {
	sup := newTestOJTSupervisor(t, nil, 2*time.Second)
	p := NewOpenJTalkProvider(OpenJTalkConfig{
		supervisor: sup,
	}, nil)
	defer func() { _ = p.Shutdown(context.Background()) }()

	// Stopped worker must not wake or report eviction.
	if p.TryEvictIfIdleFor(context.Background(), 10*time.Millisecond) {
		t.Fatal("expected TryEvictIfIdleFor=false when ojt-worker is not running")
	}

	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		VoiceID: "mei_normal",
		Text:    "退避テスト",
	}); err != nil {
		t.Fatalf("SynthesizeRaw: %v", err)
	}
	if !sup.IsRunning() {
		t.Fatal("expected ojt-worker running after synthesis")
	}

	// Within cooldown -> must NOT evict.
	if p.TryEvictIfIdleFor(context.Background(), 5*time.Second) {
		t.Fatal("expected TryEvictIfIdleFor=false while within minIdle")
	}
	if !sup.IsRunning() {
		t.Fatal("expected ojt-worker still running during cooldown")
	}

	// Past minIdle -> evicts cleanly and returns true.
	time.Sleep(30 * time.Millisecond)
	if !p.TryEvictIfIdleFor(context.Background(), 15*time.Millisecond) {
		t.Fatal("expected TryEvictIfIdleFor=true after minIdle elapsed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sup.IsRunning() {
		time.Sleep(15 * time.Millisecond)
	}
	if sup.IsRunning() {
		t.Fatal("expected ojt-worker stopped after TryEvictIfIdleFor")
	}
}
