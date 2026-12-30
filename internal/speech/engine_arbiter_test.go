package speech

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type spyEvictableEngine struct {
	name      string
	calls     atomic.Int32
	lastIdle  atomic.Int64
	evictResp bool
}

func (e *spyEvictableEngine) Name() string { return e.name }

func (e *spyEvictableEngine) TryEvictIfIdleFor(_ context.Context, minIdle time.Duration) bool {
	e.calls.Add(1)
	e.lastIdle.Store(int64(minIdle))
	return e.evictResp
}

func TestEngineArbiterSingleEngineExclusionMultiVCBypassAndConcurrency(t *testing.T) {
	t.Parallel()

	// 1. Nil arbiter is completely safe.
	var nilArb *EngineArbiter
	nilArb.Register(&spyEvictableEngine{name: "x"})
	nilArb.BeforeLoad(context.Background(), "x")

	// 2. Zero/negative cooldown defaults to DefaultSingleEngineCooldown; skips requester and nil entries.
	rc := NewResidencyController(ResidencyControllerConfig{CgroupLimitBytes: 4 << 30})
	defer rc.Close()
	rc.OnSessionsChanged(1) // 1 VC -> single-engine mode active

	vv := &spyEvictableEngine{name: ProviderVoicevox, evictResp: true}
	chibi := &spyEvictableEngine{name: ProviderChibi, evictResp: true}
	ojt := &spyEvictableEngine{name: ProviderOpenJTalk, evictResp: true}

	arb := NewEngineArbiter(rc, 0, vv, nil)
	arb.Register(chibi, ojt)

	arb.BeforeLoad(nil, ProviderVoicevox)
	if vv.calls.Load() != 0 {
		t.Fatalf("requester engine must not be evicted, got %d calls", vv.calls.Load())
	}
	if chibi.calls.Load() != 1 || ojt.calls.Load() != 1 {
		t.Fatalf("expected non-requester engines evicted once, got chibi=%d ojt=%d", chibi.calls.Load(), ojt.calls.Load())
	}
	if got := time.Duration(chibi.lastIdle.Load()); got != DefaultSingleEngineCooldown {
		t.Fatalf("expected DefaultSingleEngineCooldown (%s), got %s", DefaultSingleEngineCooldown, got)
	}

	// 3. Multi-VC (2+ active VCs) disables single-engine exclusion -> zero eviction calls.
	rc.OnSessionsChanged(2)
	arb.BeforeLoad(context.Background(), ProviderChibi)
	if vv.calls.Load() != 0 || ojt.calls.Load() != 1 {
		t.Fatalf("expected multi-VC bypass to skip evictions, got vv=%d ojt=%d", vv.calls.Load(), ojt.calls.Load())
	}

	// 4. Concurrent Register + BeforeLoad is race-free.
	rc.OnSessionsChanged(1)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			arb.Register(&spyEvictableEngine{name: "dyn"})
		}(i)
		go func() {
			defer wg.Done()
			arb.BeforeLoad(context.Background(), ProviderVoicevox)
		}()
	}
	wg.Wait()
}
