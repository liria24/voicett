package main

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubAutoStopTarget struct {
	mu          sync.Mutex
	activeVCs   int
	lastActive  time.Time
	handoffOff  atomic.Bool
	handoffTime atomic.Int64
}

func (s *stubAutoStopTarget) ActiveSessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeVCs
}

func (s *stubAutoStopTarget) LastActivityAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActive
}

func (s *stubAutoStopTarget) DisableHandoffOnShutdown() {
	s.handoffOff.Store(true)
	s.handoffTime.Store(time.Now().UnixNano())
}

func (s *stubAutoStopTarget) setActive(vcs int) {
	s.mu.Lock()
	s.activeVCs = vcs
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func (s *stubAutoStopTarget) touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

func TestDevAutoStopDisabledNoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := &stubAutoStopTarget{}
	done := startDevAutoStop(ctx, cancel, devAutoStopConfig{}, target, slog.New(slog.NewTextHandler(io.Discard, nil)))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected disabled auto-stop channel to be already closed")
	}
	if ctx.Err() != nil || target.handoffOff.Load() {
		t.Fatal("disabled auto-stop must not cancel ctx or disable handoff")
	}
}

func TestDevAutoStopIdleTimeoutAndActivityReset(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	target := &stubAutoStopTarget{lastActive: time.Now()}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var cancelAt atomic.Int64
	wrappedCancel := func() {
		cancelAt.Store(time.Now().UnixNano())
		cancel()
	}

	start := time.Now()
	done := startDevAutoStop(ctx, wrappedCancel, devAutoStopConfig{
		IdleTimeout: 70 * time.Millisecond,
	}, target, logger)

	// Touch activity halfway through to verify the idle deadline extends instead of firing early.
	time.Sleep(40 * time.Millisecond)
	target.touch()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for idle auto-shutdown")
	}

	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond {
		t.Fatalf("idle auto-shutdown fired too early (%s); activity reset did not extend deadline", elapsed)
	}
	if ctx.Err() == nil {
		t.Fatal("expected context to be cancelled on idle timeout")
	}
	if !target.handoffOff.Load() {
		t.Fatal("expected DisableHandoffOnShutdown to be called")
	}
	if target.handoffTime.Load() > cancelAt.Load() {
		t.Fatal("DisableHandoffOnShutdown must be called before cancel()")
	}
}

func TestDevAutoStopPausesWhileVCActiveThenStopsAfterLeave(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	target := &stubAutoStopTarget{activeVCs: 1, lastActive: time.Now()}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	done := startDevAutoStop(ctx, cancel, devAutoStopConfig{
		IdleTimeout: 50 * time.Millisecond,
	}, target, logger)

	time.Sleep(90 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("idle auto-shutdown must not fire while VC sessions are active")
	}

	target.setActive(0)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected idle auto-shutdown after all VCs closed")
	}
	if !target.handoffOff.Load() {
		t.Fatal("expected DisableHandoffOnShutdown to be called")
	}
}

func TestDevAutoStopMaxUptimeOverridesActiveVC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	target := &stubAutoStopTarget{activeVCs: 2, lastActive: time.Now()}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	done := startDevAutoStop(ctx, cancel, devAutoStopConfig{
		IdleTimeout: 5 * time.Second,
		MaxUptime:   60 * time.Millisecond,
	}, target, logger)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected max_uptime auto-shutdown to fire even with active VCs")
	}
	if ctx.Err() == nil || !target.handoffOff.Load() {
		t.Fatalf("expected cancel and DisableHandoffOnShutdown on max_uptime, err=%v handoffOff=%v", ctx.Err(), target.handoffOff.Load())
	}
}
