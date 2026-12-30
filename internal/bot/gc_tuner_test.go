package bot

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGCTunerSmallScaleIdleAndBurstTransitions(t *testing.T) {
	t.Parallel()
	now := time.Unix(1750000000, 0).UTC()
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var callsMu sync.Mutex
	var calls []int
	tuner := newGCTunerWithHooks(true, 100, 400, func(pct int) int {
		callsMu.Lock()
		calls = append(calls, pct)
		callsMu.Unlock()
		return pct
	}, clock)

	// Small-scale 1 VC -> stays at default 100 (0 transitions).
	tuner.OnSessionsChanged(1)
	if len(calls) != 0 {
		t.Fatalf("expected 0 GOGC changes for 1 VC small-scale, got %v", calls)
	}

	// 2+ VCs -> boosts to 400.
	tuner.OnSessionsChanged(2)
	if len(calls) != 1 || calls[0] != 400 {
		t.Fatalf("expected boost to 400 at 2 VCs, got %v", calls)
	}

	// Dropping 2 -> 1 VC restores GOGC to 100 so small-scale memory doesn't stay stuck at 400%.
	tuner.OnSessionsChanged(1)
	if len(calls) != 2 || calls[1] != 100 {
		t.Fatalf("expected restore to 100 when dropping 2 -> 1 VC, got %v", calls)
	}

	// Re-boost via 2 VCs then OnIdle -> restores to 100.
	tuner.OnSessionsChanged(2)
	tuner.OnIdle()
	if len(calls) != 4 || calls[2] != 400 || calls[3] != 100 {
		t.Fatalf("expected boost(400) + OnIdle restore(100), got %v", calls)
	}

	// High Gateway event rate at 0 VCs (e.g. startup GUILD_CREATE storm) must NOT boost GOGC (Sleep-Safe).
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	advance(100 * time.Millisecond) // 256 events / 0.1s = 2560 eps
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 4 {
		t.Fatalf("expected 0-VC event burst NOT to boost GOGC, got %v", calls)
	}

	// High Gateway event rate while at least 1 VC is active boosts to 400, then quiet restores to 100.
	tuner.OnSessionsChanged(1)
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	advance(100 * time.Millisecond)
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 5 || calls[4] != 400 {
		t.Fatalf("expected 1-VC burst event rate to boost GOGC to 400, got %v", calls)
	}
	advance(20 * time.Second) // 256 events / 20s = 12.8 eps
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 6 || calls[5] != 100 {
		t.Fatalf("expected low event rate at 1 VC to restore GOGC to 100, got %v", calls)
	}

	// Disabled tuner (explicit GOGC env) never invokes SetGCPercent.
	var disabledCalls atomic.Int32
	disabled := newGCTunerWithHooks(false, 100, 400, func(int) int {
		disabledCalls.Add(1)
		return 100
	}, clock)
	disabled.OnSessionsChanged(10)
	disabled.OnIdle()
	if disabledCalls.Load() != 0 {
		t.Fatalf("expected disabled gcTuner to make 0 calls, got %d", disabledCalls.Load())
	}
}
