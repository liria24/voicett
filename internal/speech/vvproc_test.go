package speech

import (
	"context"
	"errors"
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

// SUP-01: Canceling the caller's ctx while RecoverFromError is gracefully stopping a worker
// must NOT SIGKILL the worker or record a global crash backoff; stopOrWait must return ctx.Err() on timeout.
func TestSupervisorRecoverFromErrorCallerCancelDoesNotPoisonGlobalBackoff(t *testing.T) {
	t.Parallel()
	sup, _ := newTestHelperSupervisor(t, []string{
		"VV_WATCH_STDIN=true",
		"TEST_VV_STDIN_DELAY_MS=80",
	}, 2*time.Second)
	sup.spec.killGrace = 2 * time.Second
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	gen, err := sup.ensureRunningGen(context.Background())
	if err != nil {
		t.Fatalf("ensureRunningGen: %v", err)
	}

	// Cancel caller quickly (20ms) while helper gracefully drains on stdin EOF (80ms, well within 500ms grace).
	callCtx, callCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer callCancel()
	if err := sup.RecoverFromError(callCtx, gen); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from RecoverFromError, got %v", err)
	}

	// Wait for supervisor's own bounded stop to let the worker exit cleanly (exit 0, no SIGKILL).
	waitForSupervisorStopped(t, sup, 3*time.Second)
	sup.mu.Lock()
	crashCount := sup.crashCount
	backoff := sup.nextStartAllowed
	sup.mu.Unlock()
	if crashCount != 0 || !backoff.IsZero() {
		t.Fatalf("SUP-01 regression: caller cancel during RecoverFromError poisoned global crash backoff: crashCount=%d nextStartAllowed=%v", crashCount, backoff)
	}
}

func runVoicevoxHelperProcess() {
	for _, arg := range os.Args[1:] {
		if arg == "--dump-speakers" {
			_, _ = os.Stdout.WriteString(`[
				{"name":"ずんだもん","speaker_uuid":"uuid-z","styles":[{"id":3,"name":"ノーマル","type":"streaming_talk"}]},
				{"name":"冥鳴ひまり","speaker_uuid":"uuid-h","styles":[{"id":14,"name":"ノーマル","type":"talk"},{"id":999,"name":"歌","type":"frame_decode"}]}
			]`)
			os.Exit(0)
		}
	}
	if os.Getenv("TEST_VV_MODE") == "crash" {
		_, _ = os.Stderr.WriteString("helper-crash-sentinel: failed to boot\n")
		os.Exit(2)
	}

	runTestUDSHelper(testUDSHelperConfig{
		socketEnv:      "VV_UNIX_SOCKET",
		pidLogEnv:      "TEST_VV_PID_LOG",
		idleExitEnv:    "TEST_VV_IDLE_EXIT_MS",
		watchStdinEnv:  "VV_WATCH_STDIN",
		ignoreStdinEnv: "TEST_VV_IGNORE_STDIN",
		unloadLogEnv:   "TEST_VV_UNLOAD_LOG",
		stopDelayEnv:   "TEST_VV_STOP_DELAY_MS",
		onPrewarm: func(w http.ResponseWriter, r *http.Request) {
			logPath := os.Getenv("TEST_VV_PREWARM_LOG")
			if delayStr := strings.TrimSpace(os.Getenv("TEST_VV_PREWARM_DELAY_MS")); delayStr != "" {
				if ms, cErr := strconv.Atoi(delayStr); cErr == nil && ms > 0 {
					appendTestHelperLine(logPath, "started")
					t := time.NewTimer(time.Duration(ms) * time.Millisecond)
					select {
					case <-r.Context().Done():
						t.Stop()
						appendTestHelperLine(logPath, "canceled")
						return
					case <-t.C:
					}
				}
			}
			appendTestHelperLine(logPath, "completed")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		},
		onTTS: func(w http.ResponseWriter, _ *http.Request) {
			if behFile := os.Getenv("TEST_VV_TTS_BEHAVIOR"); behFile != "" {
				raw, _ := os.ReadFile(behFile)
				switch strings.TrimSpace(string(raw)) {
				case "crash_on_tts":
					os.Exit(2)
				case "503_once":
					_ = os.Remove(behFile)
					w.Header().Set("Connection", "close")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"worker_draining","detail":"draining"}`))
					return
				case "429":
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":"pool_exhausted","detail":"busy"}`))
					return
				}
			}
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(2))
		},
	})
}

func readLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func newTestHelperSupervisor(t *testing.T, extraEnv []string, stopGrace time.Duration) (*VoicevoxSupervisor, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "vvtest-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	env := append([]string{"TEST_VV_HELPER=1"}, platformBaseTestEnv()...)
	env = append(env, extraEnv...)

	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(dir, "vv.sock"),
		LazyCacheDir:        filepath.Join(dir, "cache"),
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
	return sup, dir
}

func TestVoicevoxSupervisorEnvAllowlistAndPrivilegeConfig(t *testing.T) {
	secrets := map[string]string{
		"DISCORD_TOKEN":                 "secret-discord",
		"STUDIO_DELEGATION_PUBLIC_KEYS": "secret-delegation",
		"OAUTH_STATE_SECRET":            "secret-oauth",
		"OIDC_SERVICES_JSON":            `{"svc":"secret"}`,
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}

	rootSup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath: "/usr/local/bin/voicevox-go",
		euidFn:     func() int { return 0 },
	}, nil)
	if got := rootSup.ResolvedSocketPath(); got != "/run/voicevox/voicevox.sock" {
		t.Fatalf("unexpected root socket path: %q", got)
	}
	if got := rootSup.ResolvedCacheDir(); got != "/var/cache/voicevox/models" {
		t.Fatalf("unexpected root cache dir: %q", got)
	}
	if got := rootSup.ResolvedSocketMode(); got != "0660" {
		t.Fatalf("unexpected root socket mode: %q", got)
	}

	workerEnv := rootSup.BuildChildEnv(false)
	workerJoined := strings.Join(workerEnv, "\n")
	for k, v := range secrets {
		if strings.Contains(workerJoined, k+"=") || strings.Contains(workerJoined, v) {
			t.Fatalf("secret %s leaked into worker cmd.Env", k)
		}
	}
	// Verify cross-process safety/resource invariants rather than mirroring every tuning constant.
	for _, want := range []string{
		"TMPDIR=/var/cache/voicevox/tmp",
		"LD_PRELOAD=libjemalloc.so.2",
		"VV_UNIX_SOCKET=/run/voicevox/voicevox.sock",
		"VV_UNIX_SOCKET_MODE=0660",
		"VV_WATCH_STDIN=true",
		"VV_CORE_PURGE_ALLOCATOR=false",
	} {
		if !strings.Contains(workerJoined, want) {
			t.Fatalf("worker env missing required invariant %q\nenv:\n%s", want, workerJoined)
		}
	}
	assertCommandCredential(t, rootSup.buildCommand(nil, nil, false), true)

	// Explicit low intra-op override (VOICEVOX_THREADS=2) in shared-weight mode disables global pool.
	supIntra2 := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath: "/usr/local/bin/voicevox-go",
		ThreadsSet: true,
		Threads:    2,
		euidFn:     func() int { return 0 },
	}, nil)
	envIntra2 := strings.Join(supIntra2.BuildChildEnv(false), "\n")
	if !strings.Contains(envIntra2, "VV_CPU_NUM_THREADS=2") || !strings.Contains(envIntra2, "VV_CORE_GLOBAL_THREADS=0") {
		t.Fatalf("expected explicit Threads=2 in shared-weight mode to emit VV_CPU_NUM_THREADS=2 and VV_CORE_GLOBAL_THREADS=0:\n%s", envIntra2)
	}

	// Legacy rollback mode (ConcurrentSessions=false) restores multi-worker c=1 defaults.
	legacyOff := false
	legacySup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:         "/usr/local/bin/voicevox-go",
		ConcurrentSessions: &legacyOff,
		ThreadsSet:         true,
		Threads:            6,
		euidFn:             func() int { return 0 },
	}, nil)
	legacyEnv := strings.Join(legacySup.BuildChildEnv(false), "\n")
	for _, want := range []string{
		"VV_CPU_NUM_THREADS=6",
		"VV_CORE_GLOBAL_THREADS=6",
		"VV_CORE_CONCURRENT_SESSIONS=false",
		"VV_CORE_ARENA_SHRINK=true",
		"VV_MAX_CONCURRENT_SYNTH=1",
		"VV_SYNTH_CONCURRENCY_PER_VVM=1",
		"GOMEMLIMIT=32MiB",
	} {
		if !strings.Contains(legacyEnv, want) {
			t.Fatalf("legacy rollback env missing %q\nenv:\n%s", want, legacyEnv)
		}
	}

	// Threads=1 disables shared global thread pool (VV_CORE_GLOBAL_THREADS=0) even when ConcurrentSessions=false.
	sup1 := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:         "/usr/local/bin/voicevox-go",
		ConcurrentSessions: &legacyOff,
		Threads:            1,
		euidFn:             func() int { return 0 },
	}, nil)
	env1 := strings.Join(sup1.BuildChildEnv(false), "\n")
	if !strings.Contains(env1, "VV_CPU_NUM_THREADS=1") || !strings.Contains(env1, "VV_CORE_GLOBAL_THREADS=0") {
		t.Fatalf("expected Threads=1 to emit VV_CPU_NUM_THREADS=1 and VV_CORE_GLOBAL_THREADS=0:\n%s", env1)
	}

	dumpEnv := rootSup.BuildChildEnv(true)
	dumpJoined := strings.Join(dumpEnv, "\n")
	if strings.Contains(dumpJoined, "LD_PRELOAD=") || strings.Contains(dumpJoined, "MALLOC_CONF=") {
		t.Fatalf("--dump-speakers env must omit jemalloc preload: %s", dumpJoined)
	}
	for k := range secrets {
		if strings.Contains(dumpJoined, k+"=") {
			t.Fatalf("secret %s leaked into --dump-speakers cmd.Env", k)
		}
	}

	nonRootSup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath: "/usr/local/bin/voicevox-go",
		euidFn:     func() int { return 1000 },
	}, nil)
	if !strings.Contains(nonRootSup.ResolvedSocketPath(), "bots-voicevox-1000") || nonRootSup.ResolvedSocketMode() != "0600" {
		t.Fatalf("unexpected non-root fallback: path=%q mode=%q", nonRootSup.ResolvedSocketPath(), nonRootSup.ResolvedSocketMode())
	}
	assertCommandCredential(t, nonRootSup.buildCommand(nil, nil, false), false)
}

func TestVoicevoxSupervisorLifecycleCoalescingStoppingAndRetries(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })

	pidLog := filepath.Join(pidDir, "pids.log")
	unloadLog := filepath.Join(pidDir, "unload.log")
	delayFile := filepath.Join(pidDir, "delay.txt")
	behFile := filepath.Join(pidDir, "tts-beh.txt")

	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_UNLOAD_LOG=" + unloadLog,
		"TEST_VV_STOP_DELAY_MS=" + delayFile,
		"TEST_VV_TTS_BEHAVIOR=" + behFile,
	}, 150*time.Millisecond)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	// 1. DumpSpeakers works without starting the server.
	styles, err := sup.DumpSpeakers(context.Background())
	if err != nil || len(styles) != 2 || styles[0].ID != 3 || styles[1].ID != 14 {
		t.Fatalf("DumpSpeakers unexpected: styles=%+v err=%v", styles, err)
	}
	if sup.IsRunning() {
		t.Fatal("DumpSpeakers must not leave supervisor running")
	}

	// 2. Concurrent EnsureRunning calls coalesce onto a single spawned PID.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			errs <- sup.EnsureRunning(context.Background())
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent EnsureRunning failed: %v", e)
		}
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected exactly 1 spawned child PID, got %v", pids)
	}
	firstPID, _ := strconv.Atoi(pids[0])

	// 3. CancelScheduledStop aborts a pending debounce stop.
	sup.ScheduleStop()
	time.Sleep(40 * time.Millisecond)
	sup.CancelScheduledStop()
	time.Sleep(220 * time.Millisecond)
	if !sup.IsRunning() {
		t.Fatal("expected CancelScheduledStop to keep child running")
	}

	// 4. Stopping -> EnsureRunning serializes strictly after old child exits.
	_ = os.WriteFile(delayFile, []byte("250"), 0o600)
	sup.ScheduleStop()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sup.State() != StateStopping {
		time.Sleep(10 * time.Millisecond)
	}
	if sup.State() != StateStopping {
		t.Fatalf("expected supervisor in StateStopping, got %s", sup.State())
	}
	// While StateStopping is active, EnsureRunning must wait for exit and spawn a fresh PID.
	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("EnsureRunning during Stopping failed: %v", err)
	}
	pids = readLines(pidLog)
	if len(pids) != 2 || pids[1] == pids[0] {
		t.Fatalf("expected new PID spawned after Stopping completed, got %v", pids)
	}
	if runtime.GOOS != "windows" && isProcessAlive(firstPID) {
		t.Fatalf("expected first child PID %d fully reaped", firstPID)
	}
	if unloads := readLines(unloadLog); len(unloads) == 0 || unloads[0] != "true:true" {
		t.Fatalf("expected /v1/unload {all:true,exit_when_idle:true}, got %v", unloads)
	}

	// 5. VoicevoxClient embedded mode: 503 worker_draining retries ONCE and recovers; 429 does NOT restart.
	vv := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))
	_ = os.WriteFile(behFile, []byte("503_once"), 0o600)
	if blob, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "リカバリ", StyleID: 3}); err != nil || len(blob) == 0 {
		t.Fatalf("expected 503 worker_draining recovery, got len=%d err=%v", len(blob), err)
	}
	pidsAfter503 := readLines(pidLog)
	if len(pidsAfter503) != 3 {
		t.Fatalf("expected child restart on 503 worker_draining (3 PIDs), got %v", pidsAfter503)
	}

	_ = os.WriteFile(behFile, []byte("429"), 0o600)
	if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "混雑", StyleID: 3}); err == nil {
		t.Fatal("expected 429 pool_exhausted error returned")
	}
	if got := readLines(pidLog); len(got) != 3 {
		t.Fatalf("429 pool_exhausted must NOT restart child, got PIDs %v", got)
	}
	_ = os.Remove(behFile)
	_ = os.Remove(delayFile)

	// 6. Shutdown stops child cleanly and leaves no zombie process.
	lastPID, _ := strconv.Atoi(pidsAfter503[len(pidsAfter503)-1])
	sCtx, sCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sCancel()
	if err := sup.Shutdown(sCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if sup.IsRunning() || sup.State() != StateStopped {
		t.Fatalf("expected stopped after Shutdown, got state=%s", sup.State())
	}
	if runtime.GOOS != "windows" && isProcessAlive(lastPID) {
		t.Fatalf("expected child PID %d reaped after Shutdown", lastPID)
	}
}

func TestVoicevoxSupervisorCrashBackoffAndStderrTail(t *testing.T) {
	t.Parallel()
	sup, _ := newTestHelperSupervisor(t, []string{"TEST_VV_MODE=crash"}, time.Second)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	err1 := sup.EnsureRunning(context.Background())
	if err1 == nil || !strings.Contains(err1.Error(), "helper-crash-sentinel") {
		t.Fatalf("expected startup error with stderr tail, got %v", err1)
	}

	start := time.Now()
	err2 := sup.EnsureRunning(context.Background())
	elapsed := time.Since(start)
	if err2 == nil {
		t.Fatal("expected second crash failure")
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("expected crash backoff delay >= 50ms, got %s", elapsed)
	}
}

type supervisorStateReader interface {
	State() SupervisorState
	IsRunning() bool
}

func waitForSupervisorStopped(t *testing.T, sup supervisorStateReader, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if sup.State() == StateStopped && !sup.IsRunning() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for supervisor to stop; state=%s running=%v", sup.State(), sup.IsRunning())
}

func TestVoicevoxSupervisorScheduledStopSurvivesEnsureRunningWhileRunning(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")

	sup, _ := newTestHelperSupervisor(t, []string{"TEST_VV_PID_LOG=" + pidLog}, 180*time.Millisecond)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("initial EnsureRunning: %v", err)
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 PID, got %v", pids)
	}
	pid, _ := strconv.Atoi(pids[0])

	// Schedule stop while running, then call EnsureRunning before StopGrace expires (no CancelScheduledStop).
	sup.ScheduleStop()
	time.Sleep(20 * time.Millisecond)
	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("EnsureRunning during armed stop timer: %v", err)
	}

	waitForSupervisorStopped(t, sup, 2*time.Second)
	if got := readLines(pidLog); len(got) != 1 {
		t.Fatalf("expected still 1 PID spawned, got %v", got)
	}
	if runtime.GOOS != "windows" && isProcessAlive(pid) {
		t.Fatalf("expected child PID %d reaped after StopGrace", pid)
	}
}

func TestVoicevoxSupervisorScheduledStopFromStoppedStopsDelayedStart(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")

	sup, _ := newTestHelperSupervisor(t, []string{"TEST_VV_PID_LOG=" + pidLog}, 180*time.Millisecond)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	if sup.State() != StateStopped {
		t.Fatalf("expected initial StateStopped, got %s", sup.State())
	}

	// Simulate /join followed immediately by /leave while still StateStopped, then delayed Prewarm.
	sup.ScheduleStop()
	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("delayed EnsureRunning: %v", err)
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 PID spawned, got %v", pids)
	}
	pid, _ := strconv.Atoi(pids[0])

	// Without CancelScheduledStop, StopGrace must still stop the delayed child.
	waitForSupervisorStopped(t, sup, 3*time.Second)
	if runtime.GOOS != "windows" && isProcessAlive(pid) {
		t.Fatalf("expected delayed child PID %d reaped after StopGrace", pid)
	}
}

func TestVoicevoxSupervisorScheduledStopDuringStoppingReevaluatesRespawn(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")
	delayFile := filepath.Join(pidDir, "delay.txt")

	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_STOP_DELAY_MS=" + delayFile,
	}, 150*time.Millisecond)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("initial EnsureRunning: %v", err)
	}
	if err := os.WriteFile(delayFile, []byte("200"), 0o600); err != nil {
		t.Fatalf("write delayFile: %v", err)
	}
	sup.ScheduleStop()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && sup.State() != StateStopping {
		time.Sleep(10 * time.Millisecond)
	}
	if sup.State() != StateStopping {
		t.Fatalf("expected StateStopping, got %s", sup.State())
	}

	// Re-arm stop while StateStopping, then let EnsureRunning respawn Child #2.
	sup.ScheduleStop()
	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("EnsureRunning during StateStopping: %v", err)
	}
	pids := readLines(pidLog)
	if len(pids) != 2 || pids[0] == pids[1] {
		t.Fatalf("expected 2 distinct PIDs, got %v", pids)
	}
	secondPID, _ := strconv.Atoi(pids[1])
	_ = os.Remove(delayFile)

	// Without CancelScheduledStop, Child #2 must be stopped when the re-evaluated timer fires.
	waitForSupervisorStopped(t, sup, 3*time.Second)
	if runtime.GOOS != "windows" && isProcessAlive(secondPID) {
		t.Fatalf("expected second child PID %d reaped after StopGrace", secondPID)
	}
}

func TestVoicevoxSupervisorIdleAutoExitAndColdStartRecovery(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")

	var exitCalls atomic.Int32
	exitCh := make(chan struct{}, 2)
	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_IDLE_EXIT_MS=120",
	}, 2*time.Second)
	sup.cfg.OnExit = func() {
		exitCalls.Add(1)
		select {
		case exitCh <- struct{}{}:
		default:
		}
	}
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	vv := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))

	// 1. Initial synthesis spawns PID #1.
	blob1, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "初回テスト", StyleID: 3})
	if err != nil || len(blob1) == 0 {
		t.Fatalf("initial SynthesizeRaw failed: len=%d err=%v", len(blob1), err)
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 PID after initial synth, got %v", pids)
	}
	firstPID, _ := strconv.Atoi(pids[0])

	// 2. Wait for helper idle auto-exit (exit 0) and confirm OnExit completes and supervisor returns to StateStopped without crash backoff.
	waitForSupervisorStopped(t, sup, 2*time.Second)
	select {
	case <-exitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnExit callback after idle auto-exit")
	}
	if exitCalls.Load() != 1 {
		t.Fatalf("expected OnExit called once after idle auto-exit, got %d", exitCalls.Load())
	}
	if runtime.GOOS != "windows" && isProcessAlive(firstPID) {
		t.Fatalf("expected idle-exited PID %d reaped", firstPID)
	}
	sup.mu.Lock()
	crashCount := sup.crashCount
	backoff := sup.nextStartAllowed
	sup.mu.Unlock()
	if crashCount != 0 || !backoff.IsZero() {
		t.Fatalf("clean idle auto-exit must not trigger crash backoff: crashCount=%d backoff=%v", crashCount, backoff)
	}

	// 3. Subsequent synthesis cold-starts PID #2 seamlessly without backoff delay.
	start := time.Now()
	blob2, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "復帰テスト", StyleID: 3})
	if err != nil || len(blob2) == 0 {
		t.Fatalf("cold-start recovery SynthesizeRaw failed: len=%d err=%v", len(blob2), err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cold-start recovery took unexpectedly long: %s", elapsed)
	}
	pids = readLines(pidLog)
	if len(pids) != 2 || pids[0] == pids[1] {
		t.Fatalf("expected distinct PID #2 after cold-start recovery, got %v", pids)
	}
}

func TestVoicevoxSupervisorDelayedPrewarmCanceledOnZeroVCStopsAfterGrace(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvlog-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")
	prewarmLog := filepath.Join(pidDir, "prewarm.log")

	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_PREWARM_DELAY_MS=2000",
		"TEST_VV_PREWARM_LOG=" + prewarmLog,
	}, 150*time.Millisecond)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	vv := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))
	if err := sup.EnsureRunning(context.Background()); err != nil {
		t.Fatalf("EnsureRunning: %v", err)
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 PID, got %v", pids)
	}
	pid, _ := strconv.Atoi(pids[0])

	pCtx, pCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- vv.Prewarm(pCtx, []int{3}, true)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if lines := readLines(prewarmLog); len(lines) > 0 && lines[0] == "started" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lines := readLines(prewarmLog); len(lines) == 0 || lines[0] != "started" {
		t.Fatalf("expected prewarm request started, got log %v", lines)
	}

	// Simulate 0-VC transition: cancel in-flight prewarm and arm ScheduleStop.
	pCancel()
	sup.ScheduleStop()

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
			t.Fatalf("expected prewarm canceled error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("expected canceled prewarm to return promptly")
	}

	waitForSupervisorStopped(t, sup, 2*time.Second)
	if runtime.GOOS != "windows" && isProcessAlive(pid) {
		t.Fatalf("expected child PID %d reaped after StopGrace", pid)
	}
}

func TestSupervisorWaiterRefcountCancelsStartupWithoutBackoff(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("helper UNIX socket startup test runs on Linux/Unix")
	}
	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(t.TempDir(), "vv.sock"),
		LazyCacheDir:        filepath.Join(t.TempDir(), "cache"),
		StartupTimeout:      5 * time.Second,
		HealthPollInterval:  10 * time.Millisecond,
		InitialCrashBackoff: 10 * time.Second,
		MaxCrashBackoff:     30 * time.Second,
		KillGrace:           500 * time.Millisecond,
		euidFn:              func() int { return 1000 },
		skipJemallocPreload: true,
		testEnv:             append(platformBaseTestEnv(), "TEST_VV_HELPER=1"),
	}, nil)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	// Synchronize deterministically on StateStarting so cancel() always exercises
	// the waiter-refcount cancellation path rather than racing before startup begins.
	starting := make(chan struct{})
	attemptCanceled := make(chan struct{})
	sup.SetBeforeStart(func(attemptCtx context.Context) {
		close(starting)
		<-attemptCtx.Done()
		close(attemptCanceled)
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- sup.EnsureRunning(ctx)
	}()

	select {
	case <-starting:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for supervisor to enter StateStarting")
	}
	if got := sup.State(); got != StateStarting {
		cancel()
		t.Fatalf("expected StateStarting at barrier, got %s", got)
	}
	cancel()

	select {
	case <-attemptCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected waiter refcount drop to cancel startup attemptCtx")
	}
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from EnsureRunning, got %v", err)
	}
	waitForSupervisorStopped(t, sup, 3*time.Second)

	sup.mu.Lock()
	crashCount := sup.crashCount
	backoff := sup.nextStartAllowed
	sup.mu.Unlock()
	if crashCount != 0 || !backoff.IsZero() {
		t.Fatalf("waiter-only cancel must not record crash backoff: crashCount=%d nextStartAllowed=%v", crashCount, backoff)
	}
}

func TestSupervisorShutdownExpiredContextKillsProcess(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("helper UNIX socket shutdown test runs on Linux/Unix")
	}
	pidLog := filepath.Join(t.TempDir(), "pids.log")
	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(t.TempDir(), "vv.sock"),
		LazyCacheDir:        filepath.Join(t.TempDir(), "cache"),
		StartupTimeout:      5 * time.Second,
		HealthPollInterval:  10 * time.Millisecond,
		KillGrace:           5 * time.Second,
		euidFn:              func() int { return 1000 },
		skipJemallocPreload: true,
		testEnv:             append(platformBaseTestEnv(), "TEST_VV_HELPER=1", "TEST_VV_PID_LOG="+pidLog),
	}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sup.EnsureRunning(ctx); err != nil {
		t.Fatalf("EnsureRunning: %v", err)
	}
	pids := readLines(pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 pid, got %v", pids)
	}
	pid, _ := strconv.Atoi(pids[0])

	// Already-expired Shutdown ctx must still best-effort kill the child process.
	expiredCtx, expiredCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expiredCancel()
	_ = sup.Shutdown(expiredCtx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && isProcessAlive(pid) {
		time.Sleep(15 * time.Millisecond)
	}
	if isProcessAlive(pid) {
		t.Fatalf("expected child PID %d killed even when Shutdown ctx is expired", pid)
	}
}

func TestVoicevoxSupervisorFastExitReturnsToStoppedWithoutLivelock(t *testing.T) {
	t.Parallel()
	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(t.TempDir(), "vv-crash.sock"),
		LazyCacheDir:        filepath.Join(t.TempDir(), "cache"),
		StartupTimeout:      2 * time.Second,
		HealthPollInterval:  10 * time.Millisecond,
		InitialCrashBackoff: 5 * time.Millisecond,
		MaxCrashBackoff:     10 * time.Millisecond,
		euidFn:              func() int { return 1000 },
		skipJemallocPreload: true,
		testEnv:             append(platformBaseTestEnv(), "TEST_VV_HELPER=1", "TEST_VV_MODE=crash"),
	}, nil)
	defer func() { _ = sup.Shutdown(context.Background()) }()

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := sup.EnsureRunning(ctx)
		cancel()
		if err == nil {
			t.Fatalf("attempt %d: expected startup failure for crashing child", i+1)
		}
		if st := sup.State(); st != StateStopped {
			t.Fatalf("attempt %d: expected StateStopped after fast child exit, got %s", i+1, st)
		}
	}
}

func TestVoicevoxSupervisorWaiterOnCanceledAttemptRetriesCleanly(t *testing.T) {
	t.Parallel()
	sockDir, err := os.MkdirTemp("", "vvtest-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{
		BinaryPath:          os.Args[0],
		SocketPath:          filepath.Join(sockDir, "vv.sock"),
		LazyCacheDir:        filepath.Join(t.TempDir(), "cache"),
		StartupTimeout:      3 * time.Second,
		HealthPollInterval:  10 * time.Millisecond,
		InitialCrashBackoff: 5 * time.Millisecond,
		MaxCrashBackoff:     10 * time.Millisecond,
		euidFn:              func() int { return 1000 },
		skipJemallocPreload: true,
		testEnv:             append(platformBaseTestEnv(), "TEST_VV_HELPER=1"),
	}, nil)
	defer func() { _ = sup.Shutdown(context.Background()) }()

	// Simulate an in-flight attempt that gets canceled after EnsureRunning attaches as a waiter.
	_, attemptCancel := context.WithCancel(context.Background())
	defer attemptCancel()
	attempt := &startAttempt{
		done:   make(chan struct{}),
		cancel: attemptCancel,
	}
	sup.mu.Lock()
	sup.state = StateStarting
	sup.starting = attempt
	sup.mu.Unlock()

	// Complete the canceled attempt only after EnsureRunning has actually attached as a waiter.
	var completeWG sync.WaitGroup
	completeWG.Go(func() {
		waitUntil(t, 2*time.Second, "EnsureRunning attached to in-flight attempt", func() bool {
			sup.mu.Lock()
			defer sup.mu.Unlock()
			return attempt.waiters > 0
		})
		sup.mu.Lock()
		attempt.canceled = true
		attempt.err = context.Canceled
		sup.starting = nil
		sup.state = StateStopped
		sup.mu.Unlock()
		close(attempt.done)
	})
	defer completeWG.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sup.EnsureRunning(ctx); err != nil {
		t.Fatalf("expected waiter to retry after canceled attempt, got %v", err)
	}
	if sup.State() != StateRunning {
		t.Fatalf("expected StateRunning after retry, got %s", sup.State())
	}
}

func TestSupervisorBeforeStoppedSerializesBeforeRespawn(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvbefore-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")

	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_IDLE_EXIT_MS=100",
	}, 2*time.Second)
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	enteredBeforeStopped := make(chan struct{}, 1)
	releaseBeforeStopped := make(chan struct{})
	var beforeStoppedFinished atomic.Bool
	var stateDuringHook atomic.Int32
	var hookOnce sync.Once

	sup.spec.beforeStopped = func() {
		hookOnce.Do(func() {
			stateDuringHook.Store(int32(sup.State()))
			enteredBeforeStopped <- struct{}{}
			<-releaseBeforeStopped
			beforeStoppedFinished.Store(true)
		})
	}

	vv := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))
	if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "フックテスト", StyleID: 3}); err != nil {
		t.Fatalf("initial SynthesizeRaw: %v", err)
	}

	// Wait for idle auto-exit to enter beforeStopped.
	select {
	case <-enteredBeforeStopped:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for beforeStopped hook")
	}
	if got := SupervisorState(stateDuringHook.Load()); got != StateStopping {
		t.Fatalf("expected StateStopping during beforeStopped hook, got %s", got)
	}

	// Start concurrent EnsureRunning while beforeStopped is still running; it MUST block until hook finishes!
	respawnDone := make(chan error, 1)
	go func() {
		respawnDone <- sup.EnsureRunning(context.Background())
	}()

	select {
	case err := <-respawnDone:
		t.Fatalf("EnsureRunning returned early before beforeStopped finished (err=%v, finished=%v)", err, beforeStoppedFinished.Load())
	case <-time.After(80 * time.Millisecond):
	}

	close(releaseBeforeStopped)
	select {
	case err := <-respawnDone:
		if err != nil {
			t.Fatalf("EnsureRunning after beforeStopped failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for EnsureRunning after beforeStopped released")
	}
	if !beforeStoppedFinished.Load() {
		t.Fatal("expected beforeStopped to finish before EnsureRunning succeeded")
	}
	if pids := readLines(pidLog); len(pids) != 2 {
		t.Fatalf("expected 2 PIDs after serialized respawn, got %v", pids)
	}
}

func TestVoicevoxSupervisorHealthReadyDoesNotResetCrashCountAndTTSCrashAppliesBackoff(t *testing.T) {
	t.Parallel()
	pidDir, err := os.MkdirTemp("", "vvwss02-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pidDir) })
	pidLog := filepath.Join(pidDir, "pids.log")
	behFile := filepath.Join(pidDir, "beh.txt")

	if err := os.WriteFile(behFile, []byte("crash_on_tts"), 0o600); err != nil {
		t.Fatal(err)
	}

	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_PID_LOG=" + pidLog,
		"TEST_VV_TTS_BEHAVIOR=" + behFile,
	}, 2*time.Second)
	sup.spec.initialCrashBackoff = 120 * time.Millisecond
	sup.spec.maxCrashBackoff = 480 * time.Millisecond
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	vv := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))

	// Call #1: child #1 passes /health then crashes (exit 2) on /v1/tts -> RecoverFromError records failure,
	// waits initial backoff (~120ms), spawns child #2 (which passes /health WITHOUT resetting crashCount!),
	// and child #2 also crashes (exit 2) on /v1/tts -> crashCount escalates to 2 (next backoff ~240ms).
	start1 := time.Now()
	_, err1 := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "クラッシュ", StyleID: 3})
	elapsed1 := time.Since(start1)
	if err1 == nil {
		t.Fatal("expected SynthesizeRaw to fail when child crashes on /v1/tts")
	}
	if elapsed1 < 80*time.Millisecond {
		t.Fatalf("expected crash backoff during recovery after non-zero /v1/tts exit, elapsed=%s", elapsed1)
	}

	waitForSupervisorStopped(t, sup, 2*time.Second)
	sup.mu.Lock()
	ccAfterCrashes := sup.crashCount
	sup.mu.Unlock()
	if ccAfterCrashes < 2 {
		t.Fatalf("expected crashCount >= 2 (not reset on /health), got %d", ccAfterCrashes)
	}

	// Remove crash trigger -> next SynthesizeRaw must wait exponential backoff (~240ms), then succeed
	// and call MarkWorkSucceeded() to reset crashCount back to 0.
	_ = os.Remove(behFile)
	start2 := time.Now()
	blob, err2 := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "復旧", StyleID: 3})
	elapsed2 := time.Since(start2)
	if err2 != nil || len(blob) == 0 {
		t.Fatalf("expected SynthesizeRaw recovery after crash fixed, len=%d err=%v", len(blob), err2)
	}
	if elapsed2 < 150*time.Millisecond {
		t.Fatalf("expected exponential backoff >= 150ms before respawn after 2 crashes, got %s", elapsed2)
	}

	sup.mu.Lock()
	ccAfterSuccess := sup.crashCount
	nextAllowed := sup.nextStartAllowed
	sup.mu.Unlock()
	if ccAfterSuccess != 0 || !nextAllowed.IsZero() {
		t.Fatalf("expected MarkWorkSucceeded to reset crashCount=0 and backoff, got count=%d next=%v", ccAfterSuccess, nextAllowed)
	}

	// Clean 503 worker_draining exit (exit 0) must NOT increment crashCount.
	if err := os.WriteFile(behFile, []byte("503_once"), 0o600); err != nil {
		t.Fatal(err)
	}
	if blob3, err3 := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "正常ドレイン", StyleID: 3}); err3 != nil || len(blob3) == 0 {
		t.Fatalf("expected clean 503 recovery, len=%d err=%v", len(blob3), err3)
	}
	sup.mu.Lock()
	ccAfterClean := sup.crashCount
	sup.mu.Unlock()
	if ccAfterClean != 0 {
		t.Fatalf("clean 503 draining exit must not increment crashCount, got %d", ccAfterClean)
	}
}

func TestVoicevoxSupervisorRecoverFromErrorRespectsCallerContext(t *testing.T) {
	t.Parallel()
	sup, _ := newTestHelperSupervisor(t, []string{
		"TEST_VV_IGNORE_STDIN=1",
	}, 2*time.Second)
	sup.spec.killGrace = 3 * time.Second
	defer func() {
		sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sup.Shutdown(sCtx)
	}()

	gen, err := sup.ensureRunningGen(context.Background())
	if err != nil {
		t.Fatalf("ensureRunningGen: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	recErr := sup.RecoverFromError(ctx, gen)
	elapsed := time.Since(start)
	if !errors.Is(recErr, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from RecoverFromError, got %v", recErr)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("RecoverFromError ignored caller ctx deadline (elapsed=%s, killGrace=3s)", elapsed)
	}
}
