package supervisor

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type fakeModule struct {
	name         string
	startFn      func(context.Context) error
	shutdownCall atomic.Bool
	healthy      atomic.Bool
}

func (m *fakeModule) Name() string { return m.name }
func (m *fakeModule) Start(ctx context.Context) error {
	m.healthy.Store(true)
	defer m.healthy.Store(false)
	return m.startFn(ctx)
}
func (m *fakeModule) Shutdown(_ context.Context) error {
	m.shutdownCall.Store(true)
	return nil
}
func (m *fakeModule) Healthy() bool { return m.healthy.Load() }

func TestSupervisorPanicIsolationAndShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var panicCount atomic.Int32
		healthyStarted := make(chan struct{}, 1)

		panicker := &fakeModule{
			name: "panicker",
			startFn: func(ctx context.Context) error {
				if panicCount.Add(1) == 1 {
					panic("boom")
				}
				<-ctx.Done()
				return nil
			},
		}

		steady := &fakeModule{
			name: "steady",
			startFn: func(ctx context.Context) error {
				select {
				case healthyStarted <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil
			},
		}

		sup := NewSupervisor(nil, []Module{panicker, steady},
			WithRestartBackoff(10*time.Millisecond, 50*time.Millisecond),
			WithShutdownTimeout(time.Second),
		)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- sup.Run(ctx)
		}()

		<-healthyStarted
		time.Sleep(20 * time.Millisecond)
		synctest.Wait()

		snap := sup.HealthSnapshot()
		if !snap["steady"] {
			t.Fatalf("expected steady module to remain healthy, got %+v", snap)
		}
		if !snap["panicker"] || panicCount.Load() < 2 {
			t.Fatalf("expected panicker to recover and restart, count=%d snap=%+v", panicCount.Load(), snap)
		}

		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("supervisor Run returned error: %v", err)
			}
		default:
			t.Fatal("supervisor did not shut down in time")
		}

		if !panicker.shutdownCall.Load() || !steady.shutdownCall.Load() {
			t.Fatal("expected Shutdown called on all modules")
		}
	})
}

type prioritizedModule struct {
	name       string
	prio       int
	onShutdown func()
}

func (m *prioritizedModule) Name() string          { return m.name }
func (m *prioritizedModule) ShutdownPriority() int { return m.prio }
func (m *prioritizedModule) Start(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
func (m *prioritizedModule) Shutdown(_ context.Context) error {
	if m.onShutdown != nil {
		m.onShutdown()
	}
	return nil
}
func (m *prioritizedModule) Healthy() bool { return true }

func TestSupervisorPhasedShutdownOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		record := func(name string) {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}

		httpMod := &prioritizedModule{
			name: "http",
			prio: ShutdownPriorityIngress,
			onShutdown: func() {
				time.Sleep(25 * time.Millisecond)
				record("http")
			},
		}
		workerMod := &prioritizedModule{
			name: "workers",
			prio: ShutdownPriorityWorkers,
			onShutdown: func() {
				time.Sleep(15 * time.Millisecond)
				record("workers")
			},
		}
		dispatchMod := &prioritizedModule{
			name: "dispatcher",
			prio: ShutdownPriorityDispatcher,
			onShutdown: func() {
				record("dispatcher")
			},
		}

		sup := NewSupervisor(nil, []Module{dispatchMod, workerMod, httpMod}, WithShutdownTimeout(2*time.Second))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- sup.Run(ctx)
		}()

		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("supervisor Run returned error: %v", err)
		}

		want := []string{"http", "workers", "dispatcher"}
		if !slices.Equal(order, want) {
			t.Fatalf("expected shutdown order %v, got %v", want, order)
		}
	})
}

type ctxAwareShutdownModule struct {
	name       string
	prio       int
	onShutdown func(context.Context) error
}

func (m *ctxAwareShutdownModule) Name() string          { return m.name }
func (m *ctxAwareShutdownModule) ShutdownPriority() int { return m.prio }
func (m *ctxAwareShutdownModule) Start(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
func (m *ctxAwareShutdownModule) Shutdown(ctx context.Context) error {
	return m.onShutdown(ctx)
}
func (m *ctxAwareShutdownModule) Healthy() bool { return true }

func TestSupervisorReservesDrainBudgetForFinalTier(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var finalCtxErr error
		var finalHadRemaining bool

		workerMod := &ctxAwareShutdownModule{
			name: "workers",
			prio: ShutdownPriorityWorkers,
			onShutdown: func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			},
		}
		dispatchMod := &ctxAwareShutdownModule{
			name: "dispatcher",
			prio: ShutdownPriorityDispatcher,
			onShutdown: func(ctx context.Context) error {
				finalCtxErr = ctx.Err()
				if dl, ok := ctx.Deadline(); ok {
					finalHadRemaining = time.Until(dl) > 20*time.Millisecond
				}
				return nil
			},
		}

		sup := NewSupervisor(nil, []Module{workerMod, dispatchMod}, WithShutdownTimeout(300*time.Millisecond))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- sup.Run(ctx)
		}()

		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("supervisor Run returned error: %v", err)
		}
		if finalCtxErr != nil {
			t.Fatalf("expected final tier context non-canceled, got %v", finalCtxErr)
		}
		if !finalHadRemaining {
			t.Fatal("expected reserved remaining drain budget (>20ms) for final tier")
		}
	})
}
