package speech

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/liria24/voicett/internal/store"
)

func truncateWindowStart(t time.Time, interval time.Duration) time.Time {
	if interval <= 0 {
		return t
	}
	return t.Truncate(interval)
}

// FlushWindow atomically rotates the current window counters. If no VCs were active and no
// requests occurred, it writes zero SQLite rows and emits zero log lines.
func (c *TelemetryCollector) FlushWindow(ctx context.Context) error {
	if c == nil {
		return nil
	}
	now := c.nowFn().UTC()
	newStart := truncateWindowStart(now, c.rollupInterval).Unix()
	oldStart := c.windowStartUnix.Swap(newStart)
	windowSec := now.Unix() - oldStart
	if windowSec <= 0 {
		windowSec = int64(c.rollupInterval / time.Second)
		if windowSec <= 0 {
			windowSec = 1
		}
	}

	curActive := c.currentActiveVCs.Load()
	peakActive := c.peakActiveVCs.Swap(curActive)
	if curActive > peakActive {
		peakActive = curActive
	}
	peakParent := math.Float64frombits(c.peakParentRSS.Swap(0))
	peakVV := math.Float64frombits(c.peakVoicevoxRSS.Swap(0))
	peakOJT := math.Float64frombits(c.peakOJTRSS.Swap(0))
	evictions := c.windowEvictions.Swap(0)

	snaps := make(map[string]providerSnapshot, len(knownTelemetryProviders))
	var totalReqs, totalHits, totalErrors, totalSynthMs, totalAudioMs, totalVVMLoads int64
	var totalHist [latencyBucketCount]uint64
	for _, name := range knownTelemetryProviders {
		s := c.providers[name].swap()
		snaps[name] = s
		totalReqs += s.requests
		totalHits += s.cacheHits
		totalErrors += s.errors
		totalSynthMs += s.synthMsSum
		totalAudioMs += s.audioMsSum
		totalVVMLoads += s.vvmLoads
		for i := range totalHist {
			totalHist[i] += s.hist[i]
		}
	}

	prewarmSnaps := make(map[string]prewarmSnapshot, len(knownPrewarmSources))
	var totalPrewarmActivity int64
	for _, src := range knownPrewarmSources {
		ps := c.prewarms[src].swap()
		prewarmSnaps[src] = ps
		totalPrewarmActivity += ps.activityCount()
	}

	c.guildMu.Lock()
	if len(c.activeGuilds) > 0 {
		c.creditActiveGuildsLocked(now)
	}
	guildRows := make([]store.GuildUsageDailyRow, 0, len(c.guildPending))
	for k, p := range c.guildPending {
		if p.requests == 0 && p.errors == 0 && p.activeVCSeconds == 0 {
			continue
		}
		guildRows = append(guildRows, store.GuildUsageDailyRow{
			DayUTC:          k.dayUTC,
			GuildID:         k.guildID,
			Requests:        p.requests,
			CacheHits:       p.cacheHits,
			Errors:          p.errors,
			AudioMsSum:      p.audioMsSum,
			ActiveVCSeconds: p.activeVCSeconds,
		})
	}
	if len(c.guildPending) > 0 {
		c.guildPending = make(map[guildDayKey]*guildUsagePending)
	}
	c.guildMu.Unlock()

	// Silent-when-idle invariant: zero DB writes and zero log lines when inactive.
	if peakActive == 0 && totalReqs == 0 && evictions == 0 && len(guildRows) == 0 && totalPrewarmActivity == 0 {
		return nil
	}

	rows := make([]store.TelemetryRollupRow, 0, len(knownTelemetryProviders))
	for _, name := range knownTelemetryProviders {
		s := snaps[name]
		if s.requests == 0 && s.errors == 0 && !(name == ProviderVoicevox && evictions > 0) {
			continue
		}
		var ev int64
		if name == ProviderVoicevox {
			ev = evictions
		}
		rows = append(rows, store.TelemetryRollupRow{
			WindowStart:       oldStart,
			WindowSeconds:     windowSec,
			Provider:          name,
			Requests:          s.requests,
			CacheHits:         s.cacheHits,
			Errors:            s.errors,
			SynthMsSum:        s.synthMsSum,
			AudioMsSum:        s.audioMsSum,
			LoadMsSum:         s.loadMsSum,
			VVMLoads:          s.vvmLoads,
			VVMEvictions:      ev,
			P50Ms:             estimatePercentileMs(s.hist, 0.50),
			P95Ms:             estimatePercentileMs(s.hist, 0.95),
			PeakActiveVCs:     peakActive,
			PeakParentRSSMB:   peakParent,
			PeakVoicevoxRSSMB: peakVV,
			PeakOJTRSSMB:      peakOJT,
		})
	}
	if len(rows) == 0 && (peakActive > 0 || len(guildRows) > 0) {
		rows = append(rows, store.TelemetryRollupRow{
			WindowStart:       oldStart,
			WindowSeconds:     windowSec,
			Provider:          DefaultProvider,
			PeakActiveVCs:     peakActive,
			PeakParentRSSMB:   peakParent,
			PeakVoicevoxRSSMB: peakVV,
			PeakOJTRSSMB:      peakOJT,
		})
	}

	prewarmRows := make([]store.PrewarmTelemetryRollupRow, 0, len(knownPrewarmSources))
	for _, src := range knownPrewarmSources {
		ps := prewarmSnaps[src]
		if ps.activityCount() == 0 {
			continue
		}
		prewarmRows = append(prewarmRows, store.PrewarmTelemetryRollupRow{
			WindowStart:     oldStart,
			Source:          src,
			Attempts:        ps.attempts,
			Hits:            ps.hits,
			SkippedGuard:    ps.skippedGuard,
			SkippedCooldown: ps.skippedCooldown,
			Errors:          ps.errors,
		})
	}

	var firstErr error
	rollupFailed := false
	if c.store != nil {
		if len(rows) > 0 {
			if err := c.store.InsertTelemetryRollup(ctx, rows); err != nil {
				c.logger.Warn("failed to persist tts telemetry rollup", slog.Any("err", err))
				firstErr = err
				rollupFailed = true
				// Restore swapped window counters so transient SQLite errors (e.g. SQLITE_BUSY) do not lose telemetry.
				for _, name := range knownTelemetryProviders {
					c.providers[name].restore(snaps[name])
				}
				if evictions > 0 {
					c.windowEvictions.Add(evictions)
				}
				updateAtomicMaxInt64(&c.peakActiveVCs, peakActive)
				updateAtomicMaxFloat64(&c.peakParentRSS, peakParent)
				updateAtomicMaxFloat64(&c.peakVoicevoxRSS, peakVV)
				updateAtomicMaxFloat64(&c.peakOJTRSS, peakOJT)
				c.windowStartUnix.CompareAndSwap(newStart, oldStart)
			}
		}
		if len(prewarmRows) > 0 {
			if err := c.store.InsertPrewarmTelemetryRollup(ctx, prewarmRows); err != nil {
				c.logger.Warn("failed to persist prewarm telemetry rollup", slog.Any("err", err))
				if firstErr == nil {
					firstErr = err
				}
				for _, src := range knownPrewarmSources {
					c.prewarms[src].restore(prewarmSnaps[src])
				}
			}
		}
		if len(guildRows) > 0 {
			if err := c.store.UpsertGuildUsageDaily(ctx, guildRows); err != nil {
				c.logger.Warn("failed to persist guild usage daily rollup", slog.Any("err", err))
				if firstErr == nil {
					firstErr = err
				}
				// Merge unflushed guild usage rows back into guildPending for the next flush attempt.
				c.guildMu.Lock()
				for _, r := range guildRows {
					k := guildDayKey{dayUTC: r.DayUTC, guildID: r.GuildID}
					p := c.guildPending[k]
					if p == nil {
						p = &guildUsagePending{}
						c.guildPending[k] = p
					}
					p.requests += r.Requests
					p.cacheHits += r.CacheHits
					p.errors += r.Errors
					p.audioMsSum += r.AudioMsSum
					p.activeVCSeconds += r.ActiveVCSeconds
				}
				c.guildMu.Unlock()
			} else {
				today := now.Format("2006-01-02")
				yesterday := now.Add(-24 * time.Hour).Format("2006-01-02")
				c.guildMu.Lock()
				for _, r := range guildRows {
					if r.DayUTC < yesterday {
						continue
					}
					if c.flushedGuildsByDay[r.DayUTC] == nil {
						c.flushedGuildsByDay[r.DayUTC] = make(map[string]struct{})
					}
					c.flushedGuildsByDay[r.DayUTC][r.GuildID] = struct{}{}
				}
				for d := range c.flushedGuildsByDay {
					if d < yesterday && d != today {
						delete(c.flushedGuildsByDay, d)
					}
				}
				c.guildMu.Unlock()
			}
		}
		c.sampleMu.Lock()
		shouldPrune := c.lastPruneUnix == 0 || now.Unix()-c.lastPruneUnix >= int64(telemetryPruneInterval/time.Second)
		if shouldPrune {
			c.lastPruneUnix = now.Unix()
		}
		c.sampleMu.Unlock()
		if shouldPrune {
			cutoff := now.Add(-time.Duration(c.retentionDays) * 24 * time.Hour)
			if _, err := c.store.PruneTelemetryRollup(ctx, cutoff); err != nil {
				c.logger.Warn("failed to prune old tts telemetry rollups", slog.Any("err", err))
			}
			if _, err := c.store.PrunePrewarmTelemetryRollup(ctx, cutoff); err != nil {
				c.logger.Warn("failed to prune old prewarm telemetry rollups", slog.Any("err", err))
			}
			dailyDays := max(c.retentionDays, 370)
			dailyCutoff := now.Add(-time.Duration(dailyDays) * 24 * time.Hour)
			if _, err := c.store.PruneGuildUsageDaily(ctx, dailyCutoff.UTC().Format("2006-01-02")); err != nil {
				c.logger.Warn("failed to prune old guild usage daily rows", slog.Any("err", err))
			}
			if c.onDailyPrune != nil {
				c.onDailyPrune(ctx, cutoff)
			}
		}
	}

	if c.onFlush != nil {
		c.onFlush(ctx)
	}

	if rollupFailed {
		return firstErr
	}

	var hitRate, rtf float64
	if totalReqs > 0 {
		hitRate = float64(totalHits) / float64(totalReqs)
	}
	if totalAudioMs > 0 {
		rtf = float64(totalSynthMs) / float64(totalAudioMs)
	}
	tier := TierSleep.String()
	if c.residency != nil {
		tier = c.residency.Snapshot().Tier
	}
	c.logger.Info("tts_telemetry_window",
		slog.Int64("window_start", oldStart),
		slog.Int64("window_seconds", windowSec),
		slog.String("tier", tier),
		slog.Int64("peak_active_vcs", peakActive),
		slog.Int64("requests", totalReqs),
		slog.Int64("cache_hits", totalHits),
		slog.Float64("cache_hit_rate", round3(hitRate)),
		slog.Int64("errors", totalErrors),
		slog.Float64("rtf", round3(rtf)),
		slog.Int64("p50_ms", estimatePercentileMs(totalHist, 0.50)),
		slog.Int64("p95_ms", estimatePercentileMs(totalHist, 0.95)),
		slog.Int64("vvm_loads", totalVVMLoads),
		slog.Int64("vvm_evictions", evictions),
		slog.Float64("peak_parent_rss_mb", round1(peakParent)),
		slog.Float64("peak_voicevox_rss_mb", round1(peakVV)),
		slog.Float64("peak_ojt_rss_mb", round1(peakOJT)),
	)
	return firstErr
}

func (c *TelemetryCollector) isIdleForSampling() bool {
	if c.currentActiveVCs.Load() > 0 {
		return false
	}
	if c.vvMetrics != nil && c.vvMetrics.IsRunning() {
		return false
	}
	if c.ojtMetrics != nil && c.ojtMetrics.IsRunning() {
		return false
	}
	if c.chibiMetrics != nil && c.chibiMetrics.IsRunning() {
		return false
	}
	return true
}

func nextWindowBoundaryDelay(now time.Time, interval time.Duration) time.Duration {
	if interval <= 0 {
		interval = defaultTelemetryRollupInterval
	}
	utcNow := now.UTC()
	next := truncateWindowStart(utcNow, interval).Add(interval)
	d := next.Sub(utcNow)
	if d <= 0 {
		return interval
	}
	return d
}

// Run executes the periodic sampler and UTC boundary-aligned hourly rollup loop until ctx is canceled.
func (c *TelemetryCollector) Run(ctx context.Context) {
	if c == nil {
		return
	}
	sampleTicker := time.NewTicker(c.sampleInterval)
	defer sampleTicker.Stop()
	rollupTimer := time.NewTimer(nextWindowBoundaryDelay(c.nowFn(), c.rollupInterval))
	defer rollupTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sampleTicker.C:
			if !c.isIdleForSampling() {
				c.SampleOnce(ctx)
			}
		case <-rollupTimer.C:
			fCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = c.FlushWindow(fCtx)
			cancel()
			rollupTimer.Reset(nextWindowBoundaryDelay(c.nowFn(), c.rollupInterval))
		}
	}
}
