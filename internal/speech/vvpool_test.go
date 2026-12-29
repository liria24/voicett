package speech

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestVoicevoxPool(t *testing.T, maxWorkers int, concurrentSessions bool, concurrentPerWorker int, burstMinVCs int, burstWaitGrace time.Duration, activeVCs *atomic.Int32, extraEnv []string) *VoicevoxPool {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "vvpool-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	env := append([]string{"TEST_VV_HELPER=1"}, platformBaseTestEnv()...)
	env = append(env, extraEnv...)
	cs := concurrentSessions

	return NewVoicevoxPool(VoicevoxPoolConfig{
		BaseConfig: VoicevoxSupervisorConfig{
			BinaryPath:          os.Args[0],
			SocketPath:          filepath.Join(tmpDir, "vv.sock"),
			ModelsDir:           tmpDir,
			LazyCacheDir:        filepath.Join(tmpDir, "cache"),
			TmpDir:              filepath.Join(tmpDir, "tmp"),
			ConcurrentSessions:  &cs,
			ConcurrentPerWorker: concurrentPerWorker,
			IdleTTL:             15 * time.Second,
			StopGrace:           2 * time.Second,
			StartupTimeout:      5 * time.Second,
			HealthPollInterval:  15 * time.Millisecond,
			euidFn:              func() int { return 1000 },
			testEnv:             env,
			skipJemallocPreload: true,
		},
		MaxWorkers:          maxWorkers,
		ConcurrentPerWorker: concurrentPerWorker,
		BurstIdleTTL:        30 * time.Second,
		BurstMinVCs:         burstMinVCs,
		BurstWaitGrace:      burstWaitGrace,
		ActiveVCsFn: func() int {
			if activeVCs == nil {
				return 0
			}
			return int(activeVCs.Load())
		},
	}, nil)
}

func TestVoicevoxPoolSmallScaleDoesNotSpawnBurstWorker(t *testing.T) {
	var activeVCs atomic.Int32
	activeVCs.Store(1) // small-scale: 1 VC

	pool := newTestVoicevoxPool(t, 2, false, 1, 3, 250*time.Millisecond, &activeVCs, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pool.Shutdown(ctx)
	}()

	ctx := context.Background()
	// First request runs on worker[0] and brings it up.
	l1, err := pool.Acquire(ctx, 2)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	if l1.WorkerIndex() != 0 {
		t.Fatalf("expected primary worker 0, got %d", l1.WorkerIndex())
	}
	if _, err := l1.Supervisor().ensureRunningGen(ctx); err != nil {
		t.Fatalf("ensureRunningGen worker 0: %v", err)
	}

	// Second concurrent request arrives while activeVCs=1; worker[0] releases after 40ms (< 250ms grace).
	// Burst worker[1] must NOT spawn at all.
	done2 := make(chan int, 1)
	go func() {
		l2, err := pool.Acquire(ctx, 3)
		if err == nil {
			done2 <- l2.WorkerIndex()
			l2.Release(3, true)
		}
	}()

	time.Sleep(40 * time.Millisecond)
	l1.Release(2, true)

	select {
	case idx := <-done2:
		if idx != 0 {
			t.Fatalf("small-scale short overlap should reuse primary worker 0, got %d", idx)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second acquire timed out")
	}

	if got := pool.RunningWorkers(); got != 1 {
		t.Fatalf("expected strictly 1 running worker in small-scale mode, got %d", got)
	}
}

func TestVoicevoxPoolScalesOutUnderMultiVCAndPreservesAffinityAndPerWorkerC1(t *testing.T) {
	var activeVCs atomic.Int32
	activeVCs.Store(5) // multi-VC: >= BurstMinVCs(3)

	pool := newTestVoicevoxPool(t, 2, false, 1, 3, 250*time.Millisecond, &activeVCs, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pool.Shutdown(ctx)
	}()

	ctx := context.Background()
	// Hold primary worker[0] busy so a 2nd concurrent request triggers burst worker[1].
	l1, err := pool.Acquire(ctx, 2)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	if _, err := l1.Supervisor().ensureRunningGen(ctx); err != nil {
		t.Fatalf("ensureRunningGen 0: %v", err)
	}

	l2Ch := make(chan *VoicevoxPoolLease, 1)
	go func() {
		l2, err := pool.Acquire(ctx, 8)
		if err != nil {
			t.Errorf("acquire 2: %v", err)
			return
		}
		l2Ch <- l2
	}()

	var l2 *VoicevoxPoolLease
	select {
	case l2 = <-l2Ch:
	case <-time.After(5 * time.Second):
		t.Fatal("expected burst worker 1 to scale out and satisfy acquire 2")
	}
	if l2.WorkerIndex() != 1 {
		t.Fatalf("expected burst worker 1 while worker 0 is busy, got %d", l2.WorkerIndex())
	}

	// Verify strict c=1 per worker: a 3rd concurrent request blocks while both workers are leased.
	l3Done := make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		l3, err := pool.Acquire(ctx, 8)
		if err == nil {
			l3Done <- struct{}{}
			l3.Release(8, true)
		}
	}()
	select {
	case <-l3Done:
		t.Fatal("3rd acquire succeeded while maxWorkers=2 were both busy (violates c=1 per worker)")
	case <-time.After(40 * time.Millisecond):
	}

	// Release both with distinct styles, then verify affinity routing picks matching worker.
	l1.Release(2, true)
	l2.Release(8, true)
	wg.Wait()

	lAff, err := pool.Acquire(ctx, 8)
	if err != nil {
		t.Fatalf("affinity acquire: %v", err)
	}
	if lAff.WorkerIndex() != 1 {
		t.Fatalf("expected affinity routing to worker 1 (lastStyle=8), got worker %d", lAff.WorkerIndex())
	}
	lAff.Release(8, true)

	// Shared page cache guard: stopping worker 1 while worker 0 is still running sees sibling active.
	if !pool.anyOtherActive(1) {
		t.Fatal("expected anyOtherActive(1) == true while worker 0 is running")
	}
	if got := pool.State(); got != StateRunning {
		t.Fatalf("expected pool StateRunning, got %v", got)
	}
}

func TestVoicevoxPoolSharedWeightConcurrentPerWorker(t *testing.T) {
	var activeVCs atomic.Int32
	activeVCs.Store(5)

	pool := newTestVoicevoxPool(t, 1, true, 4, 3, 250*time.Millisecond, &activeVCs, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pool.Shutdown(ctx)
	}()

	if got := pool.MaxWorkers(); got != 1 {
		t.Fatalf("MaxWorkers() = %d, want 1", got)
	}
	if got := pool.MaxConcurrentPerWorker(); got != 4 {
		t.Fatalf("MaxConcurrentPerWorker() = %d, want 4", got)
	}

	ctx := context.Background()
	// Acquire 4 simultaneous permits on primary worker[0] in shared-weight mode (C1).
	leases := make([]*VoicevoxPoolLease, 4)
	for i := range leases {
		l, err := pool.Acquire(ctx, 3)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		if l.WorkerIndex() != 0 {
			t.Fatalf("lease %d worker index = %d, want 0", i, l.WorkerIndex())
		}
		leases[i] = l
	}
	if _, err := leases[0].Supervisor().ensureRunningGen(ctx); err != nil {
		t.Fatalf("ensureRunningGen worker 0: %v", err)
	}
	if got := pool.RunningWorkers(); got != 1 {
		t.Fatalf("expected strictly 1 running worker in shared-weight mode, got %d", got)
	}

	// 5th concurrent request must block until one of the 4 permits releases.
	fifthDone := make(chan int, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		l5, err := pool.Acquire(ctx, 3)
		if err == nil {
			fifthDone <- l5.WorkerIndex()
			l5.Release(3, true)
		}
	}()
	select {
	case <-fifthDone:
		t.Fatal("5th acquire succeeded while maxConcurrentPerWorker=4 was saturated")
	case <-time.After(40 * time.Millisecond):
	}

	leases[0].Release(3, true)
	select {
	case idx := <-fifthDone:
		if idx != 0 {
			t.Fatalf("expected 5th lease on worker 0, got %d", idx)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("5th acquire timed out after permit release")
	}

	for i := 1; i < len(leases); i++ {
		leases[i].Release(3, true)
	}
	wg.Wait()
}

func TestComputePoolWorkerThreads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		base        int
		maxWorkers  int
		availCPUs   int
		wantPrimary int
		wantBurst   int
	}{
		{"single-worker-8cpu", 6, 1, 8, 6, 6},
		{"shared-weight-single-worker-2t", 2, 1, 8, 2, 2},
		{"two-workers-8cpu", 6, 2, 8, 4, 4},
		{"three-workers-8cpu", 6, 3, 8, 4, 2},
		{"four-workers-8cpu", 6, 4, 8, 2, 2},
		{"explicit-low-base", 2, 2, 8, 2, 2},
		{"small-host-2cpu", 6, 2, 2, 2, 2},
	}
	for _, tc := range cases {
		p, b := computePoolWorkerThreads(tc.base, tc.maxWorkers, tc.availCPUs)
		if p != tc.wantPrimary || b != tc.wantBurst {
			t.Errorf("%s: computePoolWorkerThreads(%d,%d,%d) = (%d,%d), want (%d,%d)",
				tc.name, tc.base, tc.maxWorkers, tc.availCPUs, p, b, tc.wantPrimary, tc.wantBurst)
		}
	}
}
