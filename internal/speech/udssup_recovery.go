package speech

import (
	"context"
	"time"
)

// RecoverFromError handles a retryable socket error or 503 worker_draining returned by failedGen,
// waiting for the draining/dying child to fully exit before spawning a fresh generation.
func (s *udsProcessSupervisor) RecoverFromError(ctx context.Context, failedGen uint64) error {
	s.CloseIdleConnections()

	var mp *managedProcess
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSupervisorClosed
	}
	if s.state == StateRunning && s.proc != nil && s.proc.gen == failedGen {
		mp = s.proc
		mp.recovering.Store(true)
		s.state = StateStopping
		s.stoppingDone = mp.waitDone
	}
	s.mu.Unlock()

	if mp != nil {
		if err := s.stopOrWait(ctx, mp, false); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.EnsureRunning(ctx)
}

// ScheduleStop arms the 0-VC debounce timer to gracefully unload and terminate the worker.
func (s *udsProcessSupervisor) ScheduleStop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.stopTimerGen++
	gen := s.stopTimerGen
	if s.stopTimer != nil {
		s.stopTimer.Stop()
		s.stopTimer = nil
	}
	if s.state == StateStopped && s.proc == nil && s.starting == nil {
		// Sleep-Safe: avoid allocating a background timer while stopped, while still remembering
		// the grace deadline in case an in-flight prewarm starts immediately after /leave.
		s.stopPendingUntil = s.nowFn().Add(s.spec.stopGrace)
		return
	}
	s.stopPendingUntil = time.Time{}
	s.stopTimer = time.AfterFunc(s.spec.stopGrace, func() {
		s.executeScheduledStop(gen)
	})
}

// CancelScheduledStop cancels a pending 0-VC debounce stop timer.
func (s *udsProcessSupervisor) CancelScheduledStop() {
	s.mu.Lock()
	s.cancelStopTimerLocked()
	s.mu.Unlock()
}

// TryStopIfRunning gracefully unloads and stops the running worker immediately.
// Returns true if a running worker was stopped (or waited on while stopping).
func (s *udsProcessSupervisor) TryStopIfRunning(ctx context.Context) bool {
	s.mu.Lock()
	if s.closed || s.state != StateRunning || s.proc == nil {
		s.mu.Unlock()
		return false
	}
	s.cancelStopTimerLocked()
	mp := s.proc
	mp.expectedStop.Store(true)
	s.state = StateStopping
	s.stoppingDone = mp.waitDone
	s.mu.Unlock()

	_ = s.stopOrWait(ctx, mp, true)
	return true
}

func (s *udsProcessSupervisor) cancelStopTimerLocked() {
	s.stopTimerGen++
	s.stopPendingUntil = time.Time{}
	if s.stopTimer != nil {
		s.stopTimer.Stop()
		s.stopTimer = nil
	}
}

func (s *udsProcessSupervisor) executeScheduledStop(timerGen uint64) {
	s.mu.Lock()
	if s.closed || s.stopTimerGen != timerGen {
		s.mu.Unlock()
		return
	}
	if s.state == StateStarting || s.state == StateStopping {
		s.stopTimer = time.AfterFunc(s.spec.stopGrace, func() {
			s.executeScheduledStop(timerGen)
		})
		s.mu.Unlock()
		return
	}
	if s.state != StateRunning || s.proc == nil {
		s.stopTimer = nil
		s.mu.Unlock()
		return
	}
	mp := s.proc
	mp.expectedStop.Store(true)
	s.state = StateStopping
	s.stoppingDone = mp.waitDone
	s.stopTimer = nil
	s.mu.Unlock()

	_ = s.stopOrWait(context.Background(), mp, true)
}

func (s *udsProcessSupervisor) claimProcForShutdownLocked() (*managedProcess, chan struct{}) {
	mp := s.proc
	waitDone := s.stoppingDone
	if mp != nil {
		mp.expectedStop.Store(true)
		if s.state != StateStopping {
			s.state = StateStopping
			s.stoppingDone = mp.waitDone
			waitDone = mp.waitDone
		}
	}
	return mp, waitDone
}

// Shutdown permanently closes the supervisor and stops any active worker subprocess.
func (s *udsProcessSupervisor) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.cancelStopTimerLocked()
	starting := s.starting
	if starting != nil && starting.cancel != nil {
		starting.cancel()
	}
	mp, waitDone := s.claimProcForShutdownLocked()
	s.mu.Unlock()

	if starting != nil {
		select {
		case <-starting.done:
		case <-ctx.Done():
			killProcessBestEffort(s.activeProc())
			s.CloseIdleConnections()
			return ctx.Err()
		}
		// Refresh mp/waitDone in case runStartup finished spawning right before cancel took effect.
		s.mu.Lock()
		mp, waitDone = s.claimProcForShutdownLocked()
		s.mu.Unlock()
	}

	if mp != nil {
		if err := s.stopOrWait(ctx, mp, true); err != nil {
			killProcessBestEffort(mp)
			return err
		}
	} else if waitDone != nil {
		select {
		case <-waitDone:
		case <-ctx.Done():
			killProcessBestEffort(s.activeProc())
			s.CloseIdleConnections()
			return ctx.Err()
		}
	}

	s.CloseIdleConnections()
	return nil
}

func (s *udsProcessSupervisor) activeProc() *managedProcess {
	s.mu.Lock()
	mp := s.proc
	s.mu.Unlock()
	return mp
}

func killProcessBestEffort(mp *managedProcess) {
	if mp == nil {
		return
	}
	mp.closePipe()
	if mp.cmd != nil && mp.cmd.Process != nil {
		_ = mp.cmd.Process.Kill()
	}
}

func (s *udsProcessSupervisor) recordFailureLocked() {
	s.crashCount++
	delay := s.spec.initialCrashBackoff
	for i := 1; i < s.crashCount; i++ {
		delay *= 2
		if delay >= s.spec.maxCrashBackoff {
			delay = s.spec.maxCrashBackoff
			break
		}
	}
	if delay > s.spec.maxCrashBackoff {
		delay = s.spec.maxCrashBackoff
	}
	s.nextStartAllowed = s.nowFn().Add(delay)
}
