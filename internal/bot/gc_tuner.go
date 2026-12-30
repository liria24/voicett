package bot

import (
	"math"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultBaseGCPercent       = 100
	boostGCPercentWithMemLimit = 400
	boostGCPercentNoMemLimit   = 300
	gcBoostMinActiveVCs        = 2
	gcBoostRateHighEPS         = 100.0
	gcBoostRateLowEPS          = 25.0
	gcRateSampleMask           = 0xFF // inspect rate every 256 Gateway events
	gcRateMinWindow            = 50 * time.Millisecond
)

// gcTuner dynamically relaxes GOGC during multi-VC or high Gateway-event bursts and restores
// default GOGC=100 when idle so small-scale and idle memory stays strictly minimal while high
// event-rate GC CPU overhead drops by ~3-4x under GOMEMLIMIT.
//
// Sleep-Safe: uses zero background goroutines and zero timers; transitions are strictly event-driven.
// If the operator explicitly configured the GOGC environment variable, gcTuner is a complete no-op.
type gcTuner struct {
	enabled      bool
	basePercent  int
	boostPercent int
	setGCPercent func(int) int
	nowFn        func() time.Time

	evCount atomic.Uint64

	mu          sync.Mutex
	activeVCs   int
	boosted     bool
	windowStart time.Time
	windowCount uint64
}

func newGCTuner() *gcTuner {
	_, explicitGOGC := os.LookupEnv("GOGC")
	boost := boostGCPercentNoMemLimit
	if lim := debug.SetMemoryLimit(-1); lim > 0 && lim < math.MaxInt64 {
		boost = boostGCPercentWithMemLimit
	}
	return newGCTunerWithHooks(!explicitGOGC, defaultBaseGCPercent, boost, debug.SetGCPercent, time.Now)
}

func newGCTunerWithHooks(
	enabled bool,
	basePercent int,
	boostPercent int,
	setGCPercent func(int) int,
	nowFn func() time.Time,
) *gcTuner {
	if setGCPercent == nil {
		setGCPercent = debug.SetGCPercent
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &gcTuner{
		enabled:      enabled,
		basePercent:  basePercent,
		boostPercent: boostPercent,
		setGCPercent: setGCPercent,
		nowFn:        nowFn,
	}
}

// OnSessionsChanged adjusts GOGC based on active VC count.
// Small-scale 0-1 VC sessions keep default GOGC=100 unless sustained Gateway traffic triggers boost.
func (t *gcTuner) OnSessionsChanged(activeVCs int) {
	if t == nil || !t.enabled {
		return
	}
	t.mu.Lock()
	t.activeVCs = max(0, activeVCs)
	if t.activeVCs >= gcBoostMinActiveVCs {
		t.setBoostedLocked(true)
	} else {
		t.setBoostedLocked(false)
	}
	t.mu.Unlock()
}

// ObserveEvent samples Gateway dispatch throughput every 256 events without allocating
// or locking on the hot path, boosting GOGC during event storms and relaxing afterward.
func (t *gcTuner) ObserveEvent() {
	if t == nil || !t.enabled {
		return
	}
	n := t.evCount.Add(1)
	if n&gcRateSampleMask != 0 {
		return
	}
	now := t.nowFn()
	t.mu.Lock()
	// Avoid latching GOGC=400% during idle startup guild bursts when no voice/stream session is active.
	if t.activeVCs == 0 {
		t.windowStart = time.Time{}
		t.windowCount = n
		t.setBoostedLocked(false)
		t.mu.Unlock()
		return
	}
	if t.windowStart.IsZero() {
		t.windowStart = now
		t.windowCount = n
		t.mu.Unlock()
		return
	}
	dt := now.Sub(t.windowStart)
	if dt < gcRateMinWindow {
		t.mu.Unlock()
		return
	}
	rate := float64(n-t.windowCount) / dt.Seconds()
	t.windowStart = now
	t.windowCount = n
	if rate >= gcBoostRateHighEPS {
		t.setBoostedLocked(true)
	} else if rate < gcBoostRateLowEPS && t.activeVCs < gcBoostMinActiveVCs {
		t.setBoostedLocked(false)
	}
	t.mu.Unlock()
}

// OnIdle restores default GOGC=100 when the bot settles into idle maintenance.
func (t *gcTuner) OnIdle() {
	if t == nil || !t.enabled {
		return
	}
	t.mu.Lock()
	t.activeVCs = 0
	t.windowStart = time.Time{}
	t.setBoostedLocked(false)
	t.mu.Unlock()
}

func (t *gcTuner) setBoostedLocked(want bool) {
	if t.boosted == want {
		return
	}
	t.boosted = want
	if want {
		t.setGCPercent(t.boostPercent)
	} else {
		t.setGCPercent(t.basePercent)
	}
}
