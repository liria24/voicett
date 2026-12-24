package speech

import (
	"context"
	"sync"
	"time"
)

// IdleManagedProvider participates in zero-VC idle teardown and wake cancellation.
type IdleManagedProvider interface {
	ScheduleIdleStop(ctx context.Context)
	CancelIdleStop()
}

// EvictableEngine releases resident memory only when already active and idle (never waking a sleeping engine).
type EvictableEngine interface {
	Name() string
	TryEvictIfIdleFor(ctx context.Context, minIdle time.Duration) bool
}

// EngineArbiter coordinates single-engine mutual exclusion across registered EvictableEngines.
type EngineArbiter struct {
	residency *ResidencyController
	cooldown  time.Duration

	mu      sync.RWMutex
	engines []EvictableEngine
}

// NewEngineArbiter constructs an EngineArbiter guarded by residency and cooldown.
func NewEngineArbiter(residency *ResidencyController, cooldown time.Duration, engines ...EvictableEngine) *EngineArbiter {
	if cooldown <= 0 {
		cooldown = DefaultSingleEngineCooldown
	}
	return &EngineArbiter{
		residency: residency,
		cooldown:  cooldown,
		engines:   append([]EvictableEngine(nil), engines...),
	}
}

// Register appends engines to be considered for idle eviction.
func (a *EngineArbiter) Register(engines ...EvictableEngine) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.engines = append(a.engines, engines...)
	a.mu.Unlock()
}

// BeforeLoad evicts every other registered idle engine when single-engine mode is active.
func (a *EngineArbiter) BeforeLoad(ctx context.Context, requester string) {
	if a == nil || (a.residency != nil && !a.residency.ShouldEnforceSingleEngine()) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.RLock()
	engines := append([]EvictableEngine(nil), a.engines...)
	a.mu.RUnlock()
	for _, eng := range engines {
		if eng == nil || eng.Name() == requester {
			continue
		}
		uCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		eng.TryEvictIfIdleFor(uCtx, a.cooldown)
		cancel()
	}
}
