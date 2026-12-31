// Package testkit provides test-only helpers shared across voicett Go test suites.
// Production packages must never import this package.
package testkit

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T {
	return &v
}

// Eventually polls cond until it returns true or timeout expires.
func Eventually(tb testing.TB, timeout time.Duration, desc string, cond func() bool) {
	tb.Helper()
	if cond() {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		if cond() {
			return
		}
	}
	if cond() {
		return
	}
	tb.Fatalf("timed out after %s waiting for %s", timeout, desc)
}

// Barrier synchronizes N concurrent participants before releasing them together,
// replacing flaky time.Sleep overlap assumptions in singleflight and concurrency tests.
type Barrier struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

// NewBarrier creates a Barrier buffered for at least n arrivals.
func NewBarrier(n int) *Barrier {
	if n < 1 {
		n = 1
	}
	return &Barrier{
		arrived: make(chan struct{}, n),
		release: make(chan struct{}),
	}
}

// Arrive signals arrival and blocks until Release is called or ctx is canceled.
func (b *Barrier) Arrive(ctx context.Context) error {
	select {
	case b.arrived <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitArrivals waits until n goroutines have called Arrive or timeout expires.
func (b *Barrier) WaitArrivals(tb testing.TB, n int, timeout time.Duration) {
	tb.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for i := range n {
		select {
		case <-b.arrived:
		case <-timer.C:
			tb.Fatalf("timed out waiting for barrier arrival %d/%d", i+1, n)
		}
	}
}

// Release unblocks all participants waiting in Arrive. Safe to call multiple times.
func (b *Barrier) Release() {
	b.once.Do(func() {
		close(b.release)
	})
}
