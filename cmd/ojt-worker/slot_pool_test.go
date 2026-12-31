package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type stubSlot struct {
	id       int
	voice    string
	unloaded atomic.Int32
	closed   atomic.Bool
}

func TestLazySlotPoolScalingAffinityReapAndClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var created atomic.Int32
		pool, err := newLazySlotPool(
			3,
			40*time.Millisecond,
			func() (*stubSlot, error) {
				id := int(created.Add(1))
				return &stubSlot{id: id}, nil
			},
			func(s *stubSlot) {
				s.closed.Store(true)
			},
			func(s *stubSlot) {
				s.voice = ""
				s.unloaded.Add(1)
			},
		)
		if err != nil {
			t.Fatalf("newLazySlotPool: %v", err)
		}
		defer pool.Close()

		// Small-scale invariant: starts with strictly 1 slot allocated.
		total, idle, inFlight := pool.Stats()
		if total != 1 || idle != 1 || inFlight != 0 {
			t.Fatalf("expected initial (1,1,0), got (%d,%d,%d)", total, idle, inFlight)
		}

		// Sequential calls reuse slot 1 without expanding.
		s1, g1, err := pool.Acquire(nil)
		if err != nil {
			t.Fatal(err)
		}
		s1.voice = "mei"
		pool.Release(s1, g1)
		if created.Load() != 1 {
			t.Fatalf("sequential reuse should not allocate extra slots, created=%d", created.Load())
		}

		// Concurrent contention lazily creates up to maxSlots (3) and blocks the 4th until release.
		var slots [3]*stubSlot
		var gens [3]uint64
		for i := range 3 {
			s, g, err := pool.Acquire(nil)
			if err != nil {
				t.Fatalf("acquire %d: %v", i, err)
			}
			slots[i] = s
			gens[i] = g
		}
		slots[0].voice = "mei"
		slots[1].voice = "takumi"
		slots[2].voice = "atr"

		if created.Load() != 3 {
			t.Fatalf("expected 3 slots allocated under concurrency, got %d", created.Load())
		}

		// 4th concurrent Acquire must block until one slot is released.
		acquired4 := make(chan *stubSlot, 1)
		go func() {
			s, g, err := pool.Acquire(nil)
			if err == nil {
				acquired4 <- s
				pool.Release(s, g)
			}
		}()
		synctest.Wait()
		select {
		case <-acquired4:
			t.Fatal("4th acquire succeeded while all 3 slots were busy")
		default:
		}

		pool.Release(slots[0], gens[0])
		synctest.Wait()
		select {
		case got := <-acquired4:
			if got != slots[0] {
				t.Fatalf("expected released slot %d, got %d", slots[0].id, got.id)
			}
		default:
			t.Fatal("4th acquire did not unblock after slot release")
		}

		// Release remaining slots; UnloadAll while one is in-flight must unload on Release.
		sHold, gHold, err := pool.Acquire(func(s *stubSlot) bool { return s.voice == "mei" })
		if err != nil {
			t.Fatal(err)
		}
		if sHold.voice != "mei" {
			t.Fatalf("expected affinity match for mei, got %q", sHold.voice)
		}
		pool.Release(slots[1], gens[1])
		pool.Release(slots[2], gens[2])

		pool.UnloadAll()
		if slots[1].unloaded.Load() != 1 || slots[2].unloaded.Load() != 1 {
			t.Fatalf("expected idle slots unloaded immediately")
		}
		pool.Release(sHold, gHold)
		if sHold.unloaded.Load() != 1 {
			t.Fatalf("expected in-flight slot unloaded on release")
		}

		// Advance virtual time past burstIdleTTL so reaper shrinks idle slots back to 1 primary slot.
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		total, idle, _ = pool.Stats()
		if total != 1 || idle != 1 {
			t.Fatalf("expected burst slots reaped back to (1,1), got (%d,%d)", total, idle)
		}

		// Close waits for in-flight synthesis to finish cleanly.
		sLast, gLast, err := pool.Acquire(nil)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			time.Sleep(25 * time.Millisecond)
			pool.Release(sLast, gLast)
		})
		pool.Close()
		wg.Wait()
		if !sLast.closed.Load() {
			t.Fatal("expected last slot closed after Close()")
		}
	})
}
