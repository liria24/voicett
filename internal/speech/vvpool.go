package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	DefaultVoicevoxBurstWorkerIdleTTL = 30 * time.Second
	DefaultVoicevoxBurstMinVCs        = 3
	DefaultVoicevoxBurstMinWaiter     = 2
	DefaultVoicevoxBurstWaitGrace     = 400 * time.Millisecond
	minMemoryPerBurstWorkerMB         = 300
)

// VoicevoxPoolConfig configures an on-demand pool of embedded voicevox-go workers.
// In shared-weight mode (default, ConcurrentSessions=true), a single primary worker handles up to
// ConcurrentPerWorker (default 4) concurrent syntheses sharing VVM weights in memory. In legacy
// multi-worker mode (ConcurrentSessions=false), each worker enforces strict c=1 and burst workers
// spawn lazily only under multi-VC or sustained burst pressure.
type VoicevoxPoolConfig struct {
	BaseConfig          VoicevoxSupervisorConfig
	MaxWorkers          int
	ConcurrentPerWorker int
	BurstIdleTTL        time.Duration
	BurstMinVCs         int
	BurstWaitGrace      time.Duration
	ActiveVCsFn         func() int
	ChildBudgetMB       int
	NowFn               func() time.Time
}

type vvPoolSlot struct {
	index       int
	sup         *VoicevoxSupervisor
	inFlight    int
	warming     bool
	hasStyle    bool
	lastStyleID int
}

// VoicevoxPoolLease holds one synthesis permit against a voicevox-go worker process.
type VoicevoxPoolLease struct {
	pool     *VoicevoxPool
	slot     *vvPoolSlot
	released bool
}

// Supervisor returns the leased worker's VoicevoxSupervisor.
func (l *VoicevoxPoolLease) Supervisor() *VoicevoxSupervisor {
	if l == nil || l.slot == nil {
		return nil
	}
	return l.slot.sup
}

// HTTPClient returns the leased worker's UDS HTTP client.
func (l *VoicevoxPoolLease) HTTPClient() *http.Client {
	if l == nil || l.slot == nil || l.slot.sup == nil {
		return nil
	}
	return l.slot.sup.HTTPClient()
}

// WorkerIndex returns the 0-based worker slot index (0 = primary, >=1 = burst).
func (l *VoicevoxPoolLease) WorkerIndex() int {
	if l == nil || l.slot == nil {
		return -1
	}
	return l.slot.index
}

// Release returns the worker slot permit to the pool and records the last synthesized style for affinity routing.
func (l *VoicevoxPoolLease) Release(styleID int, succeeded bool) {
	if l == nil || l.pool == nil || l.slot == nil {
		return
	}
	l.pool.release(l, styleID, succeeded)
}

// VoicevoxPool manages 1 primary + up to MaxWorkers-1 lazily spawned burst voicevox-go supervisors.
type VoicevoxPool struct {
	workers                []*vvPoolSlot
	maxConcurrentPerWorker int
	burstMinVCs            int
	burstWaitGrace         time.Duration
	activeVCsFn            func() int
	childBudgetMB          int
	nowFn                  func() time.Time
	logger                 *slog.Logger

	poolCtx    context.Context
	poolCancel context.CancelFunc
	warmWG     sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	waiters  int
	notifyCh chan struct{}
}

// computePoolWorkerThreads partitions the container's CPU quota across pooled voicevox-go
// workers so concurrent ONNX Runtime intra-op thread pools never oversubscribe vCPUs
// (eliminating spin-wait futex thrashing measured when sum(threads) > GOMAXPROCS).
func computePoolWorkerThreads(baseThreads, maxWorkers, availCPUs int) (primaryThreads, burstThreads int) {
	if baseThreads <= 0 {
		baseThreads = DefaultVoicevoxThreads
	}
	if maxWorkers <= 1 || availCPUs <= 0 {
		return baseThreads, baseThreads
	}
	fair := max(2, availCPUs/maxWorkers)
	burstThreads = min(baseThreads, fair)
	remForPrimary := availCPUs - burstThreads*(maxWorkers-1)
	primaryThreads = min(baseThreads, max(burstThreads, remForPrimary))
	return primaryThreads, burstThreads
}

// NewVoicevoxPool constructs an on-demand embedded voicevox-go worker pool.
// No child processes are started until Acquire() or Primary() is called (Sleep-Safe).
func NewVoicevoxPool(cfg VoicevoxPoolConfig, logger *slog.Logger) *VoicevoxPool {
	if logger == nil {
		logger = slog.Default()
	}
	maxWorkers := cfg.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = DefaultVoicevoxMaxWorkers
	}
	if maxWorkers > MaxVoicevoxWorkers {
		maxWorkers = MaxVoicevoxWorkers
	}
	maxConcurrentPerWorker := cfg.BaseConfig.resolvedConcurrentPerWorker()
	if cfg.ConcurrentPerWorker > 0 {
		if cfg.BaseConfig.concurrentSessionsEnabled() {
			maxConcurrentPerWorker = min(cfg.ConcurrentPerWorker, MaxVoicevoxConcurrentPerWorker)
		} else {
			maxConcurrentPerWorker = 1
		}
	}
	burstIdleTTL := cfg.BurstIdleTTL
	if burstIdleTTL <= 0 {
		burstIdleTTL = DefaultVoicevoxBurstWorkerIdleTTL
	}
	burstMinVCs := cfg.BurstMinVCs
	if burstMinVCs <= 0 {
		burstMinVCs = DefaultVoicevoxBurstMinVCs
	}
	burstWaitGrace := cfg.BurstWaitGrace
	if burstWaitGrace < 0 {
		burstWaitGrace = 0
	} else if burstWaitGrace == 0 {
		burstWaitGrace = DefaultVoicevoxBurstWaitGrace
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	poolCtx, poolCancel := context.WithCancel(context.Background())
	p := &VoicevoxPool{
		workers:                make([]*vvPoolSlot, maxWorkers),
		maxConcurrentPerWorker: maxConcurrentPerWorker,
		burstMinVCs:            burstMinVCs,
		burstWaitGrace:         burstWaitGrace,
		activeVCsFn:            cfg.ActiveVCsFn,
		childBudgetMB:          cfg.ChildBudgetMB,
		nowFn:                  nowFn,
		logger:                 logger.With(slog.String("component", "voicevox-pool")),
		poolCtx:                poolCtx,
		poolCancel:             poolCancel,
		notifyCh:               make(chan struct{}),
	}

	availCPUs := runtime.GOMAXPROCS(0)
	if limit, ok := detectCgroupCPULimit(); ok && limit < availCPUs {
		availCPUs = limit
	}
	baseThreads := cfg.BaseConfig.Threads
	if baseThreads <= 0 {
		baseThreads = cfg.BaseConfig.defaultThreads()
	}
	primaryThreads, burstThreads := computePoolWorkerThreads(baseThreads, maxWorkers, availCPUs)

	// Build primary worker (index 0) with exact BaseConfig socket, tmp dir, IdleTTL, and callbacks.
	primaryCfg := cfg.BaseConfig
	primaryCfg.Threads = primaryThreads
	primaryCfg.ConcurrentPerWorker = maxConcurrentPerWorker
	primaryCfg.SharedPageCacheGuard = func() bool {
		return p.anyOtherActive(0)
	}
	primarySup := NewVoicevoxSupervisor(primaryCfg, logger)
	p.workers[0] = &vvPoolSlot{index: 0, sup: primarySup}

	baseSock := primarySup.ResolvedSocketPath()
	baseTmp := primarySup.ResolvedTmpDir()

	for i := 1; i < maxWorkers; i++ {
		idx := i
		wCfg := cfg.BaseConfig
		wCfg.Threads = burstThreads
		wCfg.ConcurrentPerWorker = maxConcurrentPerWorker
		wCfg.SocketPath = deriveWorkerSocketPath(baseSock, idx)
		wCfg.TmpDir = fmt.Sprintf("%s-%d", baseTmp, idx)
		wCfg.IdleTTL = burstIdleTTL
		// Burst workers exit frequently after bursts without invalidating global prewarm tracking,
		// but re-apply residency policy to remaining running workers so worker[0] reclaims full budget.
		if cfg.BaseConfig.OnReady != nil {
			onReady := cfg.BaseConfig.OnReady
			wCfg.OnExit = func() {
				if !p.IsAnyRunning() {
					return
				}
				go func() {
					pCtx, cancel := context.WithTimeout(p.poolCtx, policyApplyTimeout)
					defer cancel()
					onReady(pCtx)
				}()
			}
		} else {
			wCfg.OnExit = nil
		}
		wCfg.SharedPageCacheGuard = func() bool {
			return p.anyOtherActive(idx)
		}
		p.workers[idx] = &vvPoolSlot{
			index: idx,
			sup:   NewVoicevoxSupervisor(wCfg, logger),
		}
	}

	return p
}

func deriveWorkerSocketPath(baseSock string, idx int) string {
	ext := filepath.Ext(baseSock)
	if ext != "" {
		stem := strings.TrimSuffix(baseSock, ext)
		return fmt.Sprintf("%s-%d%s", stem, idx, ext)
	}
	return fmt.Sprintf("%s-%d.sock", baseSock, idx)
}

// Primary returns worker[0], used for catalog sync, DumpSpeakers, and join prewarm.
func (p *VoicevoxPool) Primary() *VoicevoxSupervisor {
	if p == nil || len(p.workers) == 0 {
		return nil
	}
	return p.workers[0].sup
}

// MaxWorkers returns the configured maximum number of voicevox-go worker processes.
func (p *VoicevoxPool) MaxWorkers() int {
	if p == nil {
		return 0
	}
	return len(p.workers)
}

// MaxConcurrentPerWorker returns the maximum in-flight syntheses permitted per worker process.
func (p *VoicevoxPool) MaxConcurrentPerWorker() int {
	if p == nil {
		return 0
	}
	return p.maxConcurrentPerWorker
}

// RunningWorkers returns the current number of running voicevox-go worker processes.
func (p *VoicevoxPool) RunningWorkers() int {
	if p == nil {
		return 0
	}
	n := 0
	for _, w := range p.workers {
		if w.sup.IsRunning() {
			n++
		}
	}
	return n
}

// RunningSupervisors returns currently running supervisors without waking stopped ones.
func (p *VoicevoxPool) RunningSupervisors() []*VoicevoxSupervisor {
	if p == nil {
		return nil
	}
	var out []*VoicevoxSupervisor
	for _, w := range p.workers {
		if w.sup.IsRunning() {
			out = append(out, w.sup)
		}
	}
	return out
}

// IsAnyRunning reports whether at least one voicevox-go process in the pool is currently running.
func (p *VoicevoxPool) IsAnyRunning() bool {
	return p.RunningWorkers() > 0
}

// IsRunning implements ProcessMetricsSource without waking stopped workers.
func (p *VoicevoxPool) IsRunning() bool {
	return p.IsAnyRunning()
}

// State returns the aggregate supervisor state across the pool (Running > Starting > Stopping > Stopped).
func (p *VoicevoxPool) State() SupervisorState {
	if p == nil {
		return StateStopped
	}
	best := StateStopped
	for _, w := range p.workers {
		st := w.sup.State()
		switch st {
		case StateRunning:
			return StateRunning
		case StateStarting:
			best = StateStarting
		case StateStopping:
			if best == StateStopped {
				best = StateStopping
			}
		}
	}
	return best
}

// SetPeerStateFunc wires the Open JTalk supervisor state callback to every worker in the pool
// so shared naist-jdic dictionary pages are evicted only when all VOICEVOX and OJT workers stop.
func (p *VoicevoxPool) SetPeerStateFunc(fn func() SupervisorState) {
	if p == nil {
		return
	}
	for _, w := range p.workers {
		w.sup.SetPeerStateFunc(fn)
	}
}

func (p *VoicevoxPool) anyOtherActive(excludeIdx int) bool {
	for _, w := range p.workers {
		if w.index == excludeIdx {
			continue
		}
		st := w.sup.State()
		if st == StateRunning || st == StateStarting {
			return true
		}
	}
	return false
}

func (p *VoicevoxPool) broadcastLocked() {
	close(p.notifyCh)
	p.notifyCh = make(chan struct{})
}

func (p *VoicevoxPool) activeVCs() int {
	if p.activeVCsFn == nil {
		return 0
	}
	return p.activeVCsFn()
}

func (p *VoicevoxPool) canAffordBurstWorkerLocked() bool {
	if p.childBudgetMB <= 0 {
		return true
	}
	activeCount := 0
	for _, w := range p.workers {
		st := w.sup.State()
		if w.inFlight > 0 || w.warming || st == StateRunning || st == StateStarting {
			activeCount++
		}
	}
	return (activeCount+1)*minMemoryPerBurstWorkerMB <= p.childBudgetMB
}

// Acquire leases one synthesis permit against a worker in the pool (up to maxConcurrentPerWorker).
// Small-scale protection: when all running workers are saturated, burst workers only warm when
// activeVCs >= BurstMinVCs, queued waiters >= 2, or wait time exceeds BurstWaitGrace —
// and callers always race for the first available worker so burst cold-start never delays
// a request if an already-warm worker finishes sooner.
func (p *VoicevoxPool) Acquire(ctx context.Context, styleID int) (*VoicevoxPoolLease, error) {
	if p == nil || len(p.workers) == 0 {
		return nil, errors.New("speech: voicevox pool is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	waitStart := p.nowFn()
	waiterCounted := false
	defer func() {
		if waiterCounted {
			p.mu.Lock()
			if p.waiters > 0 {
				p.waiters--
			}
			p.mu.Unlock()
		}
	}()

	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrSupervisorClosed
		}

		// 1. Fast path: pick a RUNNING worker with spare concurrency capacity, preferring VVM/style
		// affinity first (lowest inFlight), then lowest inFlight / lowest index so low-concurrency
		// traffic naturally stays on primary worker[0] allowing burst workers to idle-exit.
		var chosen *vvPoolSlot
		var chosenAffinity bool
		for _, w := range p.workers {
			if w.inFlight >= p.maxConcurrentPerWorker || !w.sup.IsRunning() {
				continue
			}
			aff := w.hasStyle && w.lastStyleID == styleID
			if chosen == nil {
				chosen = w
				chosenAffinity = aff
				continue
			}
			if aff && !chosenAffinity {
				chosen = w
				chosenAffinity = true
				continue
			}
			if aff == chosenAffinity && w.inFlight < chosen.inFlight {
				chosen = w
			}
		}
		if chosen != nil {
			chosen.inFlight++
			p.mu.Unlock()
			return &VoicevoxPoolLease{pool: p, slot: chosen}, nil
		}

		// 2. If primary worker[0] has capacity (stopped/cold), lease it immediately;
		// concurrent callers coalesce inside ensureRunningGen to boot worker[0] cleanly.
		if p.workers[0].inFlight < p.maxConcurrentPerWorker && !p.workers[0].warming {
			p.workers[0].inFlight++
			p.mu.Unlock()
			return &VoicevoxPoolLease{pool: p, slot: p.workers[0]}, nil
		}

		// 3. All active workers (including primary) are saturated.
		if !waiterCounted {
			p.waiters++
			waiterCounted = true
		}

		elapsed := p.nowFn().Sub(waitStart)
		needGraceTimer := false
		if len(p.workers) > 1 {
			allowBurst := p.activeVCs() >= p.burstMinVCs ||
				p.waiters >= DefaultVoicevoxBurstMinWaiter ||
				elapsed >= p.burstWaitGrace
			if allowBurst {
				p.maybeStartBurstWorkerLocked()
			} else {
				needGraceTimer = true
			}
		}

		ch := p.notifyCh
		p.mu.Unlock()

		if needGraceTimer {
			rem := p.burstWaitGrace - elapsed
			if rem < time.Millisecond {
				rem = time.Millisecond
			}
			timer := time.NewTimer(rem)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-ch:
				timer.Stop()
			case <-timer.C:
			}
		} else {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ch:
			}
		}
	}
}

func (p *VoicevoxPool) maybeStartBurstWorkerLocked() {
	if p.closed || !p.canAffordBurstWorkerLocked() {
		return
	}
	for i := 1; i < len(p.workers); i++ {
		w := p.workers[i]
		if w.inFlight > 0 || w.warming || w.sup.IsRunning() {
			continue
		}
		w.warming = true
		p.warmWG.Add(1)
		go p.warmBurstSlot(w)
		return
	}
}

func (p *VoicevoxPool) warmBurstSlot(w *vvPoolSlot) {
	defer p.warmWG.Done()
	warmCtx, cancel := context.WithTimeout(p.poolCtx, 30*time.Second)
	_, err := w.sup.ensureRunningGen(warmCtx)
	cancel()

	p.mu.Lock()
	w.warming = false
	p.broadcastLocked()
	p.mu.Unlock()

	if err != nil && p.poolCtx.Err() == nil {
		p.logger.Debug("burst voicevox-go warmup failed", slog.Int("worker", w.index), slog.Any("err", err))
	}
}

func (p *VoicevoxPool) release(l *VoicevoxPoolLease, styleID int, succeeded bool) {
	p.mu.Lock()
	if l.released {
		p.mu.Unlock()
		return
	}
	l.released = true
	if succeeded && styleID >= 0 {
		l.slot.lastStyleID = styleID
		l.slot.hasStyle = true
	}
	if l.slot.inFlight > 0 {
		l.slot.inFlight--
	}
	p.broadcastLocked()
	p.mu.Unlock()
}

// ScheduleStop schedules delayed shutdown on every worker in the pool (called on zero active VCs).
func (p *VoicevoxPool) ScheduleStop() {
	if p == nil {
		return
	}
	for _, w := range p.workers {
		w.sup.ScheduleStop()
	}
}

// CancelScheduledStop cancels pending delayed stops on every worker in the pool.
func (p *VoicevoxPool) CancelScheduledStop() {
	if p == nil {
		return
	}
	for _, w := range p.workers {
		w.sup.CancelScheduledStop()
	}
}

// TryStopAllIfRunning stops any currently running workers without waking stopped ones.
func (p *VoicevoxPool) TryStopAllIfRunning(ctx context.Context) bool {
	if p == nil {
		return false
	}
	stoppedAny := false
	for i := len(p.workers) - 1; i >= 0; i-- {
		if p.workers[i].sup.TryStopIfRunning(ctx) {
			stoppedAny = true
		}
	}
	return stoppedAny
}

// PolicyForWorker adjusts policy.MaxRSSMB when multiple pool workers are active so combined RSS
// stays within the container cgroup child budget.
func (p *VoicevoxPool) PolicyForWorker(policy VoicevoxPoolPolicy) VoicevoxPoolPolicy {
	if p == nil || p.childBudgetMB <= 0 {
		return policy
	}
	running := max(p.RunningWorkers(), 1)
	if running <= 1 {
		return policy
	}
	perWorkerBudget := max(minChildBudgetMB, p.childBudgetMB/running)
	if policy.MaxRSSMB > perWorkerBudget {
		policy.MaxRSSMB = perWorkerBudget
	}
	return policy
}

// RuntimeMetrics aggregates live RSS/slot/eviction metrics across all running workers (Sleep-Safe).
func (p *VoicevoxPool) RuntimeMetrics(ctx context.Context, readRSS func(pid int) (float64, error)) ProcessRuntimeMetrics {
	if p == nil {
		return ProcessRuntimeMetrics{}
	}
	var agg ProcessRuntimeMetrics
	for _, w := range p.workers {
		if !w.sup.IsRunning() {
			continue
		}
		m := w.sup.RuntimeMetrics(ctx, readRSS)
		if !m.Running {
			continue
		}
		agg.Running = true
		if agg.PID == 0 {
			agg.PID = m.PID
		}
		agg.RSSMB += m.RSSMB
		agg.LoadedSlots += m.LoadedSlots
		if m.HasEvictions {
			agg.HasEvictions = true
			agg.Evictions += m.Evictions
		}
	}
	return agg
}

// Shutdown cancels any in-flight burst warmups and stops all workers in parallel.
func (p *VoicevoxPool) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		p.broadcastLocked()
	}
	p.mu.Unlock()

	p.poolCancel()
	p.warmWG.Wait()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for _, w := range p.workers {
		wg.Add(1)
		go func(sup *VoicevoxSupervisor) {
			defer wg.Done()
			if err := sup.Shutdown(ctx); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}(w.sup)
	}
	wg.Wait()
	return firstErr
}

var _ ProcessMetricsSource = (*VoicevoxPool)(nil)
