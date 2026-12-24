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
		if mp.stopStarted.CompareAndSwap(false, true) {
			s.stopProcessWithCtx(ctx, mp, false)
		} else {
			select {
			case <-mp.waitDone:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		s.CloseIdleConnections()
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
	}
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

	if mp.stopStarted.CompareAndSwap(false, true) {
		s.stopProcessWithCtx(ctx, mp, true)
	} else {
		select {
		case <-mp.waitDone:
		case <-ctx.Done():
		}
	}
	s.CloseIdleConnections()
	return true
}

func (s *udsProcessSupervisor) cancelStopTimerLocked() {
	s.stopTimerGen++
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

	if mp.stopStarted.CompareAndSwap(false, true) {
		s.stopProcess(mp, true)
	} else {
		<-mp.waitDone
	}
	s.CloseIdleConnections()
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
		mp = s.proc
		waitDone = s.stoppingDone
		if mp != nil {
			mp.expectedStop.Store(true)
			if s.state != StateStopping {
				s.state = StateStopping
				s.stoppingDone = mp.waitDone
				waitDone = mp.waitDone
			}
		}
		s.mu.Unlock()
	}

	if mp != nil {
		if mp.stopStarted.CompareAndSwap(false, true) {
			s.stopProcessWithCtx(ctx, mp, true)
		} else if waitDone != nil {
			select {
			case <-waitDone:
			case <-ctx.Done():
				killProcessBestEffort(mp)
				s.CloseIdleConnections()
				return ctx.Err()
			}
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
