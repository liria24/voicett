package main

import (
	"context"
	"log/slog"
	"time"
)

type devAutoStopTarget interface {
	ActiveSessionCount() int
	LastActivityAt() time.Time
	DisableHandoffOnShutdown()
}

type devAutoStopConfig struct {
	IdleTimeout time.Duration
	MaxUptime   time.Duration
	Now         func() time.Time
}

// startDevAutoStop starts an event-driven (zero-polling) auto-shutdown watcher for non-production
// environments. When both IdleTimeout and MaxUptime are <= 0, it is a no-op and spawns nothing.
func startDevAutoStop(
	ctx context.Context,
	cancel context.CancelFunc,
	cfg devAutoStopConfig,
	target devAutoStopTarget,
	logger *slog.Logger,
) (done <-chan struct{}) {
	if cfg.IdleTimeout <= 0 && cfg.MaxUptime <= 0 {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}

	ch := make(chan struct{})
	go func() {
		defer close(ch)
		runDevAutoStop(ctx, cancel, cfg, target, logger)
	}()
	return ch
}

func runDevAutoStop(
	ctx context.Context,
	cancel context.CancelFunc,
	cfg devAutoStopConfig,
	target devAutoStopTarget,
	logger *slog.Logger,
) {
	startedAt := cfg.Now()

	var (
		maxTimer *time.Timer
		maxCh    <-chan time.Time
	)
	if cfg.MaxUptime > 0 {
		maxTimer = time.NewTimer(cfg.MaxUptime)
		defer maxTimer.Stop()
		maxCh = maxTimer.C
	}

	var (
		idleTimer *time.Timer
		idleCh    <-chan time.Time
	)
	if cfg.IdleTimeout > 0 {
		idleTimer = time.NewTimer(cfg.IdleTimeout)
		defer idleTimer.Stop()
		idleCh = idleTimer.C
	}

	trigger := func(reason string, extra ...any) {
		attrs := append([]any{
			slog.String("reason", reason),
			slog.Duration("uptime", cfg.Now().Sub(startedAt).Round(time.Second)),
		}, extra...)
		logger.Info("dev auto-shutdown triggered; stopping without deploy handoff", attrs...)
		if target != nil {
			target.DisableHandoffOnShutdown()
		}
		if cancel != nil {
			cancel()
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-maxCh:
			active := 0
			if target != nil {
				active = target.ActiveSessionCount()
			}
			trigger("max_uptime",
				slog.Duration("max_uptime", cfg.MaxUptime),
				slog.Int("active_vcs", active),
			)
			return
		case <-idleCh:
			if target != nil && target.ActiveSessionCount() > 0 {
				idleTimer.Reset(cfg.IdleTimeout)
				continue
			}
			now := cfg.Now()
			last := startedAt
			if target != nil {
				if t := target.LastActivityAt(); !t.IsZero() && t.After(last) {
					last = t
				}
			}
			elapsed := now.Sub(last)
			if elapsed < cfg.IdleTimeout {
				rem := cfg.IdleTimeout - elapsed
				if rem <= 0 {
					rem = time.Millisecond
				}
				idleTimer.Reset(rem)
				continue
			}
			trigger("idle_timeout",
				slog.Duration("idle_timeout", cfg.IdleTimeout),
				slog.Duration("idle_elapsed", elapsed.Round(time.Second)),
			)
			return
		}
	}
}
