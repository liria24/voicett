package speech

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestResidencyControllerTiersHysteresisAndRecentModels(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var appliedMu sync.Mutex
		var applied []VoicevoxPoolPolicy
		appliedCh := make(chan VoicevoxPoolPolicy, 16)

		rc := NewResidencyController(ResidencyControllerConfig{
			BaseMaxRSSMB:     DefaultVoicevoxMaxRSSMB,
			CgroupLimitBytes: 4 << 30, // 4 GiB -> plenty of room
			ParentReserveMB:  512,
			RecentWindow:     2 * time.Minute,
			DemoteDelay:      5 * time.Second,
			ApplyPolicy: func(_ context.Context, p VoicevoxPoolPolicy) error {
				appliedMu.Lock()
				applied = append(applied, p)
				appliedMu.Unlock()
				select {
				case appliedCh <- p:
				default:
				}
				return nil
			},
		})
		defer rc.Close()

		waitPolicy := func(t *testing.T, label string) VoicevoxPoolPolicy {
			t.Helper()
			synctest.Wait()
			select {
			case p := <-appliedCh:
				return p
			default:
				t.Fatalf("%s: expected policy apply", label)
				return VoicevoxPoolPolicy{}
			}
		}

		// Starts in TierSleep with single-engine enabled; recent-model window must exceed idle+exit horizon.
		if minWindow := DefaultVoicevoxBaseIdleTTL + DefaultVoicevoxIdleTTL; DefaultRecentVVMWindow <= minWindow {
			t.Fatalf("DefaultRecentVVMWindow (%s) must exceed BaseIdleTTL+IdleExitTTL (%s)", DefaultRecentVVMWindow, minWindow)
		}
		if s := rc.Snapshot(); s.Tier != "sleep" || !s.SingleEngineActive {
			t.Fatalf("initial snapshot unexpected: %+v", s)
		}

		// 1 VC -> immediate promotion to TierEco with single-engine enabled.
		rc.OnSessionsChanged(1)
		eco := waitPolicy(t, "eco")
		if eco.BaseSlots < 1 || eco.MaxSlots < eco.BaseSlots || eco.BaseIdleTTLSeconds <= 0 ||
			eco.BurstIdleTTLSeconds <= 0 || eco.MinDwellTTLSeconds <= 0 || !eco.PurgeOnEvict || !eco.FreeOSMemOnIdle || eco.MaxRSSMB <= 0 {
			t.Fatalf("invalid eco policy: %+v", eco)
		}
		if !rc.ShouldEnforceSingleEngine() {
			t.Fatal("expected single-engine enforced at 1 VC")
		}

		// Recording 3 recent VVMs in 1-VC Eco preserves MaxSlots >= 3 without exceeding eco ceiling.
		rc.RecordVoicevoxModel("m1")
		rc.RecordVoicevoxModel("m2")
		rc.RecordVoicevoxModel("m3")
		if got := rc.CurrentPolicy().MaxSlots; got < 3 || got > eco.MaxSlots {
			t.Fatalf("unexpected MaxSlots=%d in 1-VC eco (eco.MaxSlots=%d)", got, eco.MaxSlots)
		}

		// 2 VCs -> stays Eco but disables single-engine mutual exclusion.
		rc.OnSessionsChanged(2)
		if rc.ShouldEnforceSingleEngine() {
			t.Fatal("expected single-engine disabled at 2 VCs")
		}

		// 3 VCs -> immediate promotion to TierWarm (monotonic vs Eco).
		rc.OnSessionsChanged(3)
		warm := waitPolicy(t, "warm")
		if warm.BaseSlots < eco.BaseSlots || warm.MaxSlots < eco.MaxSlots || warm.MaxRSSMB < eco.MaxRSSMB || !warm.PurgeOnEvict {
			t.Fatalf("warm policy must be monotonic over eco: eco=%+v warm=%+v", eco, warm)
		}

		// 8 VCs -> immediate promotion to TierScale (monotonic vs Warm, keeps OS memory warm).
		rc.OnSessionsChanged(8)
		scale := waitPolicy(t, "scale")
		if scale.BaseSlots < warm.BaseSlots || scale.MaxSlots < warm.MaxSlots || scale.MaxRSSMB < warm.MaxRSSMB || !scale.PurgeOnEvict || scale.FreeOSMemOnIdle {
			t.Fatalf("scale policy must be monotonic over warm and disable FreeOSMemOnIdle: warm=%+v scale=%+v", warm, scale)
		}
		// Expanding recent VVMs to 12 expands TierScale MaxSlots to at least 12.
		for _, m := range []string{"m4", "m5", "m6", "m7", "m8", "m9", "m10", "m11", "m12"} {
			rc.RecordVoicevoxModel(m)
		}
		for {
			p := waitPolicy(t, "scale-12-vvms")
			if p.MaxSlots >= 12 {
				break
			}
		}

		// Demote 8 -> 2 is debounced; re-promoting to 8 cancels the pending demotion.
		rc.OnSessionsChanged(2)
		if rc.Snapshot().Tier != "scale" {
			t.Fatalf("expected immediate tier to stay scale during demote debounce, got %+v", rc.Snapshot())
		}
		rc.OnSessionsChanged(8)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if rc.Snapshot().Tier != "scale" {
			t.Fatalf("expected re-promotion to cancel pending demote, got %+v", rc.Snapshot())
		}

		// Advance past recent window so old models expire (which also fires the prune timer),
		// then drain any prune-triggered policy update before demoting 8 -> 1.
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		for {
			select {
			case <-appliedCh:
			default:
				goto drained
			}
		}
	drained:
		rc.OnSessionsChanged(1)
		time.Sleep(5 * time.Second)
		demoted := waitPolicy(t, "debounced-eco")
		if demoted != eco {
			t.Fatalf("expected demoted eco policy to match initial eco=%+v, got %+v", eco, demoted)
		}
		if s := rc.Snapshot(); s.Tier != "eco" || s.RecentVVMs != 0 || !s.SingleEngineActive {
			t.Fatalf("unexpected snapshot after demote: %+v", s)
		}

		// Verify TierEco respects a lower configured BaseMaxRSSMB without clamping up.
		rcLow := NewResidencyController(ResidencyControllerConfig{
			BaseMaxRSSMB:     256,
			CgroupLimitBytes: 4 << 30,
			ParentReserveMB:  512,
		})
		defer rcLow.Close()
		rcLow.OnSessionsChanged(1)
		if got := rcLow.CurrentPolicy().MaxRSSMB; got != 256 {
			t.Fatalf("expected TierEco to honor BaseMaxRSSMB=256, got %d", got)
		}

		// Drop to 0 VCs -> TierSleep without calling applyPolicy.
		appliedMu.Lock()
		beforeSleep := len(applied)
		appliedMu.Unlock()
		rc.OnSessionsChanged(0)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		appliedMu.Lock()
		afterSleep := len(applied)
		appliedMu.Unlock()
		if afterSleep != beforeSleep {
			t.Fatalf("expected zero applyPolicy calls on transition to sleep, got %d -> %d", beforeSleep, afterSleep)
		}
		if rc.Snapshot().Tier != "sleep" {
			t.Fatalf("expected TierSleep, got %+v", rc.Snapshot())
		}
	})
}

func TestParseCgroupMemoryMaxAndBudgetClamp(t *testing.T) {
	t.Parallel()
	if _, ok := parseCgroupMemoryMax("max\n"); ok {
		t.Fatal("expected 'max' treated as unlimited")
	}
	if _, ok := parseCgroupMemoryMax("9223372036854771712\n"); ok {
		t.Fatal("expected huge cgroup v1 sentinel treated as unlimited")
	}
	got, ok := parseCgroupMemoryMax("1073741824\n")
	if !ok || got != 1<<30 {
		t.Fatalf("parseCgroupMemoryMax(1GiB) = (%d, %v), want (%d, true)", got, ok, int64(1<<30))
	}

	rc := NewResidencyController(ResidencyControllerConfig{
		BaseMaxRSSMB:     384,
		CgroupLimitBytes: 1024 << 20, // 1024 MiB
		ParentReserveMB:  512,        // avail=512 MiB -> 80% budget = 409 MiB
	})
	defer rc.Close()

	rc.OnSessionsChanged(10) // requests TierScale (1600 MiB, 8..12 slots)
	s := rc.Snapshot()
	if s.ChildBudgetMB != 409 {
		t.Fatalf("ChildBudgetMB = %d, want 409", s.ChildBudgetMB)
	}
	if s.Policy.MaxRSSMB > 409 {
		t.Fatalf("MaxRSSMB = %d exceeds budget 409", s.Policy.MaxRSSMB)
	}
	// (409 - 100) / 90 = 3 slots max.
	if s.Policy.MaxSlots > 3 || s.Policy.BaseSlots > s.Policy.MaxSlots {
		t.Fatalf("slots not clamped to cgroup budget: %+v", s.Policy)
	}
}

func TestUpdatePoolPolicyNoWakeAndHandles404(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/v1/pool/policy" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/version" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wakeup := NewWakeupGate(srv.URL, nil)
	vv := NewVoicevoxClient(srv.URL, wakeup, nil)

	// Sleeping remote server -> ZERO HTTP requests.
	if err := vv.UpdatePoolPolicy(context.Background(), VoicevoxPoolPolicy{BaseSlots: 1, MaxSlots: 2}); err != nil {
		t.Fatalf("expected nil when sleeping, got %v", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("expected 0 HTTP requests while sleeping, got %d", got)
	}

	// Awake server returning 404 -> ErrPolicyUnsupported.
	wakeup.MarkAwake()
	err := vv.UpdatePoolPolicy(context.Background(), VoicevoxPoolPolicy{BaseSlots: 1, MaxSlots: 2})
	if !errors.Is(err, ErrPolicyUnsupported) {
		t.Fatalf("expected ErrPolicyUnsupported on 404, got %v", err)
	}

	// Embedded stopped supervisor -> ZERO HTTP requests.
	sup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{BinaryPath: "/nonexistent/voicevox-go"}, nil)
	vvEmb := NewVoicevoxClient("", nil, nil, WithVoicevoxSupervisor(sup))
	if err := vvEmb.UpdatePoolPolicy(context.Background(), VoicevoxPoolPolicy{BaseSlots: 1, MaxSlots: 2}); err != nil {
		t.Fatalf("expected nil when embedded supervisor stopped, got %v", err)
	}
}

func TestResidencyControllerCoalescesPolicyUpdatesSerially(t *testing.T) {
	t.Parallel()
	var (
		inFlight atomic.Int32
		maxInFlt atomic.Int32
		mu       sync.Mutex
		applied  []VoicevoxPoolPolicy
	)
	startedFirst := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once

	rc := NewResidencyController(ResidencyControllerConfig{
		BaseMaxRSSMB: 256,
		ApplyPolicy: func(_ context.Context, p VoicevoxPoolPolicy) error {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlt.Load()
				if cur <= prev || maxInFlt.CompareAndSwap(prev, cur) {
					break
				}
			}
			firstOnce.Do(func() {
				startedFirst <- struct{}{}
				<-releaseFirst
			})
			mu.Lock()
			applied = append(applied, p)
			mu.Unlock()
			return nil
		},
	})
	defer rc.Close()

	rc.OnSessionsChanged(1)
	<-startedFirst
	// Rapidly escalate while the first policy PUT is still in flight.
	rc.OnSessionsChanged(2)
	rc.OnSessionsChanged(4)
	close(releaseFirst)

	want := rc.CurrentPolicy()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(applied) > 0 && applied[len(applied)-1] == want
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	rc.Close()
	if maxInFlt.Load() != 1 {
		t.Fatalf("expected strictly serialized policy applies (maxInFlight=1), got %d", maxInFlt.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(applied) == 0 {
		t.Fatal("expected at least one policy applied")
	}
	if got := applied[len(applied)-1]; got != want {
		t.Fatalf("expected final applied policy %+v to match CurrentPolicy %+v (all=%+v)", got, want, applied)
	}
}

func TestResidencyControllerPrunesRecentModelsWithoutVCChurn(t *testing.T) {
	t.Parallel()
	appliedCh := make(chan VoicevoxPoolPolicy, 16)
	rc := NewResidencyController(ResidencyControllerConfig{
		BaseMaxRSSMB:     DefaultVoicevoxMaxRSSMB,
		CgroupLimitBytes: 4 << 30,
		ParentReserveMB:  512,
		RecentWindow:     50 * time.Millisecond,
		DemoteDelay:      35 * time.Millisecond,
		ApplyPolicy: func(_ context.Context, p VoicevoxPoolPolicy) error {
			select {
			case appliedCh <- p:
			default:
			}
			return nil
		},
	})
	defer rc.Close()

	// 1 VC starts in TierEco with MaxSlots=5, while still pruning expired recent models cleanly.
	rc.OnSessionsChanged(1)
	rc.RecordVoicevoxModel("0.vvm")
	rc.RecordVoicevoxModel("1.vvm")
	if got := rc.CurrentPolicy().MaxSlots; got != 5 {
		t.Fatalf("expected TierEco MaxSlots=5, got %d", got)
	}
	waitUntil(t, 2*time.Second, "TierEco recent models pruned to 0", func() bool {
		snap := rc.Snapshot()
		return snap.RecentVVMs == 0 && snap.Policy.MaxSlots == 5
	})

	// 3 VCs (TierWarm) + 6 models -> MaxSlots=6, then without any further VC churn or RecordVoicevoxModel calls,
	// pruneTimer -> demoteTimer shrinks MaxSlots back to 5 and pushes the shrunk policy to ApplyPolicy.
	rc.OnSessionsChanged(3)
	for _, m := range []string{"0.vvm", "1.vvm", "2.vvm", "3.vvm", "4.vvm", "5.vvm"} {
		rc.RecordVoicevoxModel(m)
	}
	waitUntil(t, time.Second, "TierWarm MaxSlots expanded to 6", func() bool {
		return rc.CurrentPolicy().MaxSlots == 6
	})
	// Changing VC count within the same tier (3 -> 4 in TierWarm) must NOT cancel pruneTimer.
	rc.OnSessionsChanged(4)
	waitUntil(t, 2*time.Second, "TierWarm MaxSlots shrunk back to 5 after recentWindow + demoteDelay", func() bool {
		snap := rc.Snapshot()
		return snap.Policy.MaxSlots == 5 && snap.RecentVVMs == 0
	})

	var sawShrunk bool
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !sawShrunk {
		select {
		case p := <-appliedCh:
			if p.MaxSlots == 5 && p.BaseSlots == 2 && rc.Snapshot().RecentVVMs == 0 {
				sawShrunk = true
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !sawShrunk {
		t.Fatal("expected shrunk TierWarm MaxSlots=5 policy applied after recent model expiration")
	}
}

func TestResidencyControllerRetriesFailedPolicyAndReusesPruneTimer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		succeededCh := make(chan struct{}, 1)
		rc := NewResidencyController(ResidencyControllerConfig{
			BaseMaxRSSMB:     DefaultVoicevoxMaxRSSMB,
			CgroupLimitBytes: 4 << 30,
			ParentReserveMB:  512,
			RecentWindow:     2 * time.Minute,
			ApplyPolicy: func(_ context.Context, _ VoicevoxPoolPolicy) error {
				if attempts.Add(1) == 1 {
					return errors.New("transient worker timeout")
				}
				select {
				case succeededCh <- struct{}{}:
				default:
				}
				return nil
			},
		})
		defer rc.Close()

		// First apply fails -> must NOT commit lastAppliedPolicy; subsequent identical event must retry.
		rc.OnSessionsChanged(1)
		synctest.Wait()
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 failed policy attempt, got %d", attempts.Load())
		}
		rc.mu.Lock()
		committed := rc.hasAppliedPolicy
		rc.mu.Unlock()
		if committed {
			t.Fatal("expected hasAppliedPolicy=false after transient apply failure")
		}

		// Same VC count / model recording triggers retry and succeeds.
		rc.RecordVoicevoxModel("0.vvm")
		synctest.Wait()
		select {
		case <-succeededCh:
		default:
			t.Fatal("expected policy retry to succeed")
		}
		if attempts.Load() < 2 {
			t.Fatalf("expected >= 2 attempts after transient failure, got %d", attempts.Load())
		}

		// Recording additional models when earliest timestamp is unchanged must NOT recreate pruneTimer.
		rc.mu.Lock()
		genBefore := rc.pruneGen
		rc.mu.Unlock()
		time.Sleep(10 * time.Second)
		rc.RecordVoicevoxModel("1.vvm")
		time.Sleep(10 * time.Second)
		rc.RecordVoicevoxModel("2.vvm")
		rc.mu.Lock()
		genAfter := rc.pruneGen
		rc.mu.Unlock()
		if genAfter != genBefore {
			t.Fatalf("expected pruneTimer reused when earliest expiry unchanged (gen %d -> %d)", genBefore, genAfter)
		}
	})
}

func TestResidencyApplyCurrentPolicySkipsSleepAndSerializes(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		applied []VoicevoxPoolPolicy
	)
	blockFirst := make(chan struct{})
	firstEntered := make(chan struct{}, 1)
	var calls atomic.Int32

	rc := NewResidencyController(ResidencyControllerConfig{
		BaseMaxRSSMB:     DefaultVoicevoxMaxRSSMB,
		CgroupLimitBytes: 8 << 30,
		ParentReserveMB:  256,
		ApplyPolicy: func(_ context.Context, p VoicevoxPoolPolicy) error {
			n := calls.Add(1)
			if n == 1 {
				select {
				case firstEntered <- struct{}{}:
				default:
				}
				<-blockFirst
			}
			mu.Lock()
			applied = append(applied, p)
			mu.Unlock()
			return nil
		},
	})
	defer rc.Close()

	// 1. In TierSleep (0 active VCs), ApplyCurrentPolicy must NOT push TierSleep's 1-slot/256MiB policy.
	if err := rc.ApplyCurrentPolicy(context.Background()); err != nil {
		t.Fatalf("ApplyCurrentPolicy in TierSleep: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 applyPolicy calls in TierSleep, got %d", got)
	}

	// 2. Serialize ApplyCurrentPolicy with concurrent OnSessionsChanged promotions so an older
	// push never lands after a newer promotion.
	rc.OnSessionsChanged(1) // TierEco (MaxRSS=1024)
	<-firstEntered

	// While TierEco PUT is in flight, promote to TierWarm (MaxRSS=1280) and invoke ApplyCurrentPolicy.
	rc.OnSessionsChanged(3)
	applyErrCh := make(chan error, 1)
	go func() {
		applyErrCh <- rc.ApplyCurrentPolicy(context.Background())
	}()
	time.Sleep(25 * time.Millisecond)
	close(blockFirst)

	if err := <-applyErrCh; err != nil {
		t.Fatalf("ApplyCurrentPolicy during promotion: %v", err)
	}
	waitUntil(t, time.Second, "TierWarm applied last", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(applied) >= 2 && applied[len(applied)-1].MaxRSSMB == 1280
	})
	mu.Lock()
	last := applied[len(applied)-1]
	mu.Unlock()
	if last.MaxRSSMB != 1280 {
		t.Fatalf("expected final applied policy to be TierWarm (1280 MiB), got %+v", last)
	}
}
