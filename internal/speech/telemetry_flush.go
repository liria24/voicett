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

type windowFlushBatch struct {
	oldStart             int64
	newStart             int64
	windowSec            int64
	peakActive           int64
	peakParent           float64
	peakVV               float64
	peakOJT              float64
	evictions            int64
	providerSnaps        map[string]providerSnapshot
	prewarmSnaps         map[string]prewarmSnapshot
	guildRows            []store.GuildUsageDailyRow
	totalReqs            int64
	totalHits            int64
	totalErrors          int64
	totalSynthMs         int64
	totalAudioMs         int64
	totalVVMLoads        int64
	totalPrewarmActivity int64
	totalHist            [latencyBucketCount]uint64
}

func (b *windowFlushBatch) isIdle() bool {
	return b.peakActive == 0 && b.totalReqs == 0 && b.evictions == 0 && len(b.guildRows) == 0 && b.totalPrewarmActivity == 0
}

func (c *TelemetryCollector) swapWindowBatch(now time.Time) windowFlushBatch {
	newStart := truncateWindowStart(now, c.rollupInterval).Unix()
	oldStart := c.windowStartUnix.Swap(newStart)
	windowSec := now.Unix() - oldStart
	if windowSec <= 0 {
		windowSec = max(int64(c.rollupInterval/time.Second), 1)
	}

	curActive := c.currentActiveVCs.Load()
	peakActive := max(c.peakActiveVCs.Swap(curActive), curActive)

	b := windowFlushBatch{
		oldStart:      oldStart,
		newStart:      newStart,
		windowSec:     windowSec,
		peakActive:    peakActive,
		peakParent:    math.Float64frombits(c.peakParentRSS.Swap(0)),
		peakVV:        math.Float64frombits(c.peakVoicevoxRSS.Swap(0)),
		peakOJT:       math.Float64frombits(c.peakOJTRSS.Swap(0)),
		evictions:     c.windowEvictions.Swap(0),
		providerSnaps: make(map[string]providerSnapshot, len(knownTelemetryProviders)),
		prewarmSnaps:  make(map[string]prewarmSnapshot, len(knownPrewarmSources)),
		guildRows:     c.guilds.drainPending(now),
	}
	for _, name := range knownTelemetryProviders {
		s := c.providers[name].swap()
		b.providerSnaps[name] = s
		b.totalReqs += s.requests
		b.totalHits += s.cacheHits
		b.totalErrors += s.errors
		b.totalSynthMs += s.synthMsSum
		b.totalAudioMs += s.audioMsSum
		b.totalVVMLoads += s.vvmLoads
		for i := range b.totalHist {
			b.totalHist[i] += s.hist[i]
		}
	}
	for _, src := range knownPrewarmSources {
		ps := c.prewarms[src].swap()
		b.prewarmSnaps[src] = ps
		b.totalPrewarmActivity += ps.activityCount()
	}
	return b
}

func buildFlushRollupRows(b *windowFlushBatch) ([]store.TelemetryRollupRow, []store.PrewarmTelemetryRollupRow) {
	rows := make([]store.TelemetryRollupRow, 0, len(knownTelemetryProviders))
	for _, name := range knownTelemetryProviders {
		s := b.providerSnaps[name]
		if s.requests == 0 && s.errors == 0 && !(name == ProviderVoicevox && b.evictions > 0) {
			continue
		}
		var ev int64
		if name == ProviderVoicevox {
			ev = b.evictions
		}
		rows = append(rows, store.TelemetryRollupRow{
			WindowStart:       b.oldStart,
			WindowSeconds:     b.windowSec,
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
			PeakActiveVCs:     b.peakActive,
			PeakParentRSSMB:   b.peakParent,
			PeakVoicevoxRSSMB: b.peakVV,
			PeakOJTRSSMB:      b.peakOJT,
		})
	}
	if len(rows) == 0 && (b.peakActive > 0 || len(b.guildRows) > 0) {
		rows = append(rows, store.TelemetryRollupRow{
			WindowStart:       b.oldStart,
			WindowSeconds:     b.windowSec,
			Provider:          DefaultProvider,
			PeakActiveVCs:     b.peakActive,
			PeakParentRSSMB:   b.peakParent,
			PeakVoicevoxRSSMB: b.peakVV,
			PeakOJTRSSMB:      b.peakOJT,
		})
	}

	prewarmRows := make([]store.PrewarmTelemetryRollupRow, 0, len(knownPrewarmSources))
	for _, src := range knownPrewarmSources {
		ps := b.prewarmSnaps[src]
		if ps.activityCount() == 0 {
			continue
		}
		prewarmRows = append(prewarmRows, store.PrewarmTelemetryRollupRow{
			WindowStart:     b.oldStart,
			Source:          src,
			Attempts:        ps.attempts,
			Hits:            ps.hits,
			SkippedGuard:    ps.skippedGuard,
			SkippedCooldown: ps.skippedCooldown,
			Errors:          ps.errors,
		})
	}
	return rows, prewarmRows
}

func (c *TelemetryCollector) restoreRollupBatch(b *windowFlushBatch) {
	for _, name := range knownTelemetryProviders {
		c.providers[name].restore(b.providerSnaps[name])
	}
	if b.evictions > 0 {
		c.windowEvictions.Add(b.evictions)
	}
	updateAtomicMaxInt64(&c.peakActiveVCs, b.peakActive)
	updateAtomicMaxFloat64(&c.peakParentRSS, b.peakParent)
	updateAtomicMaxFloat64(&c.peakVoicevoxRSS, b.peakVV)
	updateAtomicMaxFloat64(&c.peakOJTRSS, b.peakOJT)
	c.windowStartUnix.CompareAndSwap(b.newStart, b.oldStart)
}

func (c *TelemetryCollector) persistFlushBatch(
	ctx context.Context,
	now time.Time,
	b *windowFlushBatch,
	rows []store.TelemetryRollupRow,
	prewarmRows []store.PrewarmTelemetryRollupRow,
) (firstErr error, rollupFailed bool) {
	if len(rows) > 0 {
		if err := c.store.InsertTelemetryRollup(ctx, rows); err != nil {
			c.logger.Warn("failed to persist tts telemetry rollup", slog.Any("err", err))
			firstErr = err
			rollupFailed = true
			// Restore swapped window counters so transient SQLite errors (e.g. SQLITE_BUSY) do not lose telemetry.
			c.restoreRollupBatch(b)
		}
	}
	if len(prewarmRows) > 0 {
		if err := c.store.InsertPrewarmTelemetryRollup(ctx, prewarmRows); err != nil {
			c.logger.Warn("failed to persist prewarm telemetry rollup", slog.Any("err", err))
			if firstErr == nil {
				firstErr = err
			}
			for _, src := range knownPrewarmSources {
				c.prewarms[src].restore(b.prewarmSnaps[src])
			}
		}
	}
	if len(b.guildRows) > 0 {
		if err := c.store.UpsertGuildUsageDaily(ctx, b.guildRows); err != nil {
			c.logger.Warn("failed to persist guild usage daily rollup", slog.Any("err", err))
			if firstErr == nil {
				firstErr = err
			}
			c.guilds.restorePending(b.guildRows)
		} else {
			c.guilds.markFlushed(b.guildRows, now)
		}
	}
	return firstErr, rollupFailed
}

func (c *TelemetryCollector) pruneExpiredIfDue(ctx context.Context, now time.Time) {
	c.sampleMu.Lock()
	shouldPrune := c.lastPruneUnix == 0 || now.Unix()-c.lastPruneUnix >= int64(telemetryPruneInterval/time.Second)
	if shouldPrune {
		c.lastPruneUnix = now.Unix()
	}
	c.sampleMu.Unlock()
	if !shouldPrune {
		return
	}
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

func (c *TelemetryCollector) logWindowSummary(b *windowFlushBatch) {
	var hitRate, rtf float64
	if b.totalReqs > 0 {
		hitRate = float64(b.totalHits) / float64(b.totalReqs)
	}
	if b.totalAudioMs > 0 {
		rtf = float64(b.totalSynthMs) / float64(b.totalAudioMs)
	}
	tier := TierSleep.String()
	if c.residency != nil {
		tier = c.residency.Snapshot().Tier
	}
	c.logger.Info("tts_telemetry_window",
		slog.Int64("window_start", b.oldStart),
		slog.Int64("window_seconds", b.windowSec),
		slog.String("tier", tier),
		slog.Int64("peak_active_vcs", b.peakActive),
		slog.Int64("requests", b.totalReqs),
		slog.Int64("cache_hits", b.totalHits),
		slog.Float64("cache_hit_rate", round3(hitRate)),
		slog.Int64("errors", b.totalErrors),
		slog.Float64("rtf", round3(rtf)),
		slog.Int64("p50_ms", estimatePercentileMs(b.totalHist, 0.50)),
		slog.Int64("p95_ms", estimatePercentileMs(b.totalHist, 0.95)),
		slog.Int64("vvm_loads", b.totalVVMLoads),
		slog.Int64("vvm_evictions", b.evictions),
		slog.Float64("peak_parent_rss_mb", round1(b.peakParent)),
		slog.Float64("peak_voicevox_rss_mb", round1(b.peakVV)),
		slog.Float64("peak_ojt_rss_mb", round1(b.peakOJT)),
	)
}

// FlushWindow atomically rotates the current window counters. If no VCs were active and no
// requests occurred, it writes zero SQLite rows and emits zero log lines.
func (c *TelemetryCollector) FlushWindow(ctx context.Context) error {
	if c == nil {
		return nil
	}
	now := c.nowFn().UTC()
	batch := c.swapWindowBatch(now)

	// Silent-when-idle invariant: zero DB writes and zero log lines when inactive.
	if batch.isIdle() {
		return nil
	}

	rows, prewarmRows := buildFlushRollupRows(&batch)

	var firstErr error
	rollupFailed := false
	if c.store != nil {
		firstErr, rollupFailed = c.persistFlushBatch(ctx, now, &batch, rows, prewarmRows)
		c.pruneExpiredIfDue(ctx, now)
	}

	if c.onFlush != nil {
		c.onFlush(ctx)
	}
	if rollupFailed {
		return firstErr
	}

	c.logWindowSummary(&batch)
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
