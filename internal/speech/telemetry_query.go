package speech

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/liria24/voicett/internal/store"
)

// Snapshot returns live sleep-safe telemetry, the current in-progress window, and 24h/7d rollups.
func (c *TelemetryCollector) Snapshot(ctx context.Context) (TelemetryResponse, error) {
	now := c.nowFn().UTC()
	var resSnap ResidencySnapshot
	if c.residency != nil {
		resSnap = c.residency.Snapshot()
	} else {
		resSnap = ResidencySnapshot{Tier: TierSleep.String()}
	}

	vvRunning := c.vvMetrics != nil && c.vvMetrics.IsRunning()
	ojtRunning := c.ojtMetrics != nil && c.ojtMetrics.IsRunning()
	var audioCacheEvictions int64
	if c.audioCacheEvictionsFn != nil {
		audioCacheEvictions = c.audioCacheEvictionsFn()
	}
	var sentenceSplitHits int64
	if fn := c.sentenceSplitHitsFn.Load(); fn != nil && *fn != nil {
		sentenceSplitHits = (*fn)()
	}
	runtimeSnap := TelemetryRuntimeSnapshot{
		Residency:           resSnap,
		ParentRSSMB:         round1(math.Float64frombits(c.liveParentRSS.Load())),
		VoicevoxRunning:     vvRunning,
		VoicevoxRSSMB:       round1(math.Float64frombits(c.liveVoicevoxRSS.Load())),
		VoicevoxLoadedSlot:  int(c.liveVVSlots.Load()),
		OJTRunning:          ojtRunning,
		OJTRSSMB:            round1(math.Float64frombits(c.liveOJTRSS.Load())),
		AudioCacheEvictions: audioCacheEvictions,
		SentenceSplitHits:   sentenceSplitHits,
	}

	cur := c.currentWindowSummary(now)

	var last24h, last7d TelemetryWindowSummary
	if c.store != nil {
		since7d := now.Add(-7 * 24 * time.Hour)
		rows7d, err := c.store.QueryTelemetryRollup(ctx, since7d)
		if err != nil {
			return TelemetryResponse{}, err
		}
		prewarm7d, err := c.store.QueryPrewarmTelemetryRollup(ctx, since7d)
		if err != nil {
			return TelemetryResponse{}, err
		}
		cutoff24h := now.Add(-24 * time.Hour).Unix()
		var rows24h []store.TelemetryRollupRow
		for _, r := range rows7d {
			if r.WindowStart >= cutoff24h {
				rows24h = append(rows24h, r)
			}
		}
		var prewarm24h []store.PrewarmTelemetryRollupRow
		for _, r := range prewarm7d {
			if r.WindowStart >= cutoff24h {
				prewarm24h = append(prewarm24h, r)
			}
		}
		last24h = aggregateRollupRows(rows24h)
		last24h.Prewarm = aggregatePrewarmRollupRows(prewarm24h)
		last7d = aggregateRollupRows(rows7d)
		last7d.Prewarm = aggregatePrewarmRollupRows(prewarm7d)
	}

	return TelemetryResponse{
		Timestamp:     now.Format(time.RFC3339),
		Runtime:       runtimeSnap,
		CurrentWindow: cur,
		Last24h:       last24h,
		Last7d:        last7d,
	}, nil
}

func (c *TelemetryCollector) currentWindowSummary(now time.Time) TelemetryWindowSummary {
	start := c.windowStartUnix.Load()
	sum := TelemetryWindowSummary{
		WindowStart:       start,
		WindowSeconds:     max(0, now.Unix()-start),
		PeakActiveVCs:     c.peakActiveVCs.Load(),
		PeakParentRSSMB:   round1(math.Float64frombits(c.peakParentRSS.Load())),
		PeakVoicevoxRSSMB: round1(math.Float64frombits(c.peakVoicevoxRSS.Load())),
		PeakOJTRSSMB:      round1(math.Float64frombits(c.peakOJTRSS.Load())),
		VVMEvictions:      c.windowEvictions.Load(),
		Providers:         make(map[string]TelemetryProviderSummary, len(knownTelemetryProviders)),
	}
	var synthSum, audioSum int64
	var totalHist [latencyBucketCount]uint64
	for _, name := range knownTelemetryProviders {
		s := c.providers[name].read()
		ps := TelemetryProviderSummary{
			Requests:   s.requests,
			CacheHits:  s.cacheHits,
			Errors:     s.errors,
			SynthMsSum: s.synthMsSum,
			AudioMsSum: s.audioMsSum,
			LoadMsSum:  s.loadMsSum,
			P50Ms:      estimatePercentileMs(s.hist, 0.50),
			P95Ms:      estimatePercentileMs(s.hist, 0.95),
			VVMLoads:   s.vvmLoads,
		}
		if name == ProviderVoicevox {
			ps.VVMEvictions = sum.VVMEvictions
		}
		if s.requests > 0 {
			ps.CacheHitRate = round3(float64(s.cacheHits) / float64(s.requests))
		}
		if s.audioMsSum > 0 {
			ps.RTF = round3(float64(s.synthMsSum) / float64(s.audioMsSum))
		}
		sum.Providers[name] = ps
		sum.Requests += s.requests
		sum.CacheHits += s.cacheHits
		sum.Errors += s.errors
		sum.VVMLoads += s.vvmLoads
		synthSum += s.synthMsSum
		audioSum += s.audioMsSum
		for i := range totalHist {
			totalHist[i] += s.hist[i]
		}
	}
	if sum.Requests > 0 {
		sum.CacheHitRate = round3(float64(sum.CacheHits) / float64(sum.Requests))
	}
	if audioSum > 0 {
		sum.RTF = round3(float64(synthSum) / float64(audioSum))
	}
	sum.P50Ms = estimatePercentileMs(totalHist, 0.50)
	sum.P95Ms = estimatePercentileMs(totalHist, 0.95)
	sum.Prewarm = c.currentPrewarmSummary()
	return sum
}

func computeHitRate(hits, attempts int64) float64 {
	if attempts <= 0 || hits <= 0 {
		return 0
	}
	rate := min(float64(hits)/float64(attempts), 1)
	return round3(rate)
}

func (c *TelemetryCollector) currentPrewarmSummary() *TelemetryPrewarmSummary {
	var out TelemetryPrewarmSummary
	bySource := make(map[string]TelemetryPrewarmSourceSummary)
	for _, src := range knownPrewarmSources {
		pc := c.prewarms[src]
		if pc == nil {
			continue
		}
		s := pc.read()
		if s.activityCount() == 0 {
			continue
		}
		bySource[src] = TelemetryPrewarmSourceSummary{
			Attempts:        s.attempts,
			Hits:            s.hits,
			HitRate:         computeHitRate(s.hits, s.attempts),
			SkippedGuard:    s.skippedGuard,
			SkippedCooldown: s.skippedCooldown,
			Errors:          s.errors,
		}
		out.Attempts += s.attempts
		out.Hits += s.hits
		out.SkippedGuard += s.skippedGuard
		out.SkippedCooldown += s.skippedCooldown
		out.Errors += s.errors
	}
	if len(bySource) == 0 {
		return nil
	}
	out.HitRate = computeHitRate(out.Hits, out.Attempts)
	out.BySource = bySource
	return &out
}

func aggregatePrewarmRollupRows(rows []store.PrewarmTelemetryRollupRow) *TelemetryPrewarmSummary {
	if len(rows) == 0 {
		return nil
	}
	var out TelemetryPrewarmSummary
	bySource := make(map[string]TelemetryPrewarmSourceSummary)
	for _, r := range rows {
		if r.Attempts == 0 && r.Hits == 0 && r.SkippedGuard == 0 && r.SkippedCooldown == 0 && r.Errors == 0 {
			continue
		}
		ps := bySource[r.Source]
		ps.Attempts += r.Attempts
		ps.Hits += r.Hits
		ps.SkippedGuard += r.SkippedGuard
		ps.SkippedCooldown += r.SkippedCooldown
		ps.Errors += r.Errors
		bySource[r.Source] = ps

		out.Attempts += r.Attempts
		out.Hits += r.Hits
		out.SkippedGuard += r.SkippedGuard
		out.SkippedCooldown += r.SkippedCooldown
		out.Errors += r.Errors
	}
	if len(bySource) == 0 {
		return nil
	}
	for src, ps := range bySource {
		ps.HitRate = computeHitRate(ps.Hits, ps.Attempts)
		bySource[src] = ps
	}
	out.HitRate = computeHitRate(out.Hits, out.Attempts)
	out.BySource = bySource
	return &out
}

func latencyWeightForRow(requests, cacheHits, errors, p50Ms int64) int64 {
	if p50Ms <= 0 {
		return 0
	}
	w := requests - cacheHits - errors
	if w <= 0 {
		w = requests
	}
	if w <= 0 {
		return 1
	}
	return w
}

func aggregateRollupRows(rows []store.TelemetryRollupRow) TelemetryWindowSummary {
	sum := TelemetryWindowSummary{
		Providers: make(map[string]TelemetryProviderSummary),
	}
	type p50Accum struct {
		weightedSum int64
		weight      int64
	}
	provP50 := make(map[string]p50Accum)
	var totalP50 p50Accum
	var synthSum, audioSum int64
	for _, r := range rows {
		ps := sum.Providers[r.Provider]
		ps.Requests += r.Requests
		ps.CacheHits += r.CacheHits
		ps.Errors += r.Errors
		ps.SynthMsSum += r.SynthMsSum
		ps.AudioMsSum += r.AudioMsSum
		ps.LoadMsSum += r.LoadMsSum
		ps.VVMLoads += r.VVMLoads
		ps.VVMEvictions += r.VVMEvictions
		if w := latencyWeightForRow(r.Requests, r.CacheHits, r.Errors, r.P50Ms); w > 0 {
			pa := provP50[r.Provider]
			pa.weightedSum += r.P50Ms * w
			pa.weight += w
			provP50[r.Provider] = pa

			totalP50.weightedSum += r.P50Ms * w
			totalP50.weight += w
		}
		ps.P95Ms = max(ps.P95Ms, r.P95Ms)
		sum.Providers[r.Provider] = ps

		sum.Requests += r.Requests
		sum.CacheHits += r.CacheHits
		sum.Errors += r.Errors
		sum.VVMLoads += r.VVMLoads
		sum.VVMEvictions += r.VVMEvictions
		synthSum += r.SynthMsSum
		audioSum += r.AudioMsSum
		sum.P95Ms = max(sum.P95Ms, r.P95Ms)
		sum.PeakActiveVCs = max(sum.PeakActiveVCs, r.PeakActiveVCs)
		sum.PeakParentRSSMB = max(sum.PeakParentRSSMB, r.PeakParentRSSMB)
		sum.PeakVoicevoxRSSMB = max(sum.PeakVoicevoxRSSMB, r.PeakVoicevoxRSSMB)
		sum.PeakOJTRSSMB = max(sum.PeakOJTRSSMB, r.PeakOJTRSSMB)
	}
	for name, ps := range sum.Providers {
		if ps.Requests > 0 {
			ps.CacheHitRate = round3(float64(ps.CacheHits) / float64(ps.Requests))
		}
		if ps.AudioMsSum > 0 {
			ps.RTF = round3(float64(ps.SynthMsSum) / float64(ps.AudioMsSum))
		}
		if pa := provP50[name]; pa.weight > 0 {
			ps.P50Ms = int64(math.Round(float64(pa.weightedSum) / float64(pa.weight)))
		}
		sum.Providers[name] = ps
	}
	if sum.Requests > 0 {
		sum.CacheHitRate = round3(float64(sum.CacheHits) / float64(sum.Requests))
	}
	if audioSum > 0 {
		sum.RTF = round3(float64(synthSum) / float64(audioSum))
	}
	if totalP50.weight > 0 {
		sum.P50Ms = int64(math.Round(float64(totalP50.weightedSum) / float64(totalP50.weight)))
	}
	sum.PeakParentRSSMB = round1(sum.PeakParentRSSMB)
	sum.PeakVoicevoxRSSMB = round1(sum.PeakVoicevoxRSSMB)
	sum.PeakOJTRSSMB = round1(sum.PeakOJTRSSMB)
	return sum
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

type timeSeriesAccum struct {
	bucket         TelemetryTimeBucket
	synthSum       int64
	audioSum       int64
	p50WeightedSum int64
	p50Weight      int64
}

func (a *timeSeriesAccum) addMetrics(
	windowSec, requests, cacheHits, errors, synthMs, audioMs, p50Ms, p95Ms, peakActiveVCs int64,
	peakParent, peakVV, peakOJT float64,
) {
	a.bucket.WindowSeconds = max(a.bucket.WindowSeconds, windowSec)
	a.bucket.Requests += requests
	a.bucket.CacheHits += cacheHits
	a.bucket.Errors += errors
	a.synthSum += synthMs
	a.audioSum += audioMs
	if w := latencyWeightForRow(requests, cacheHits, errors, p50Ms); w > 0 {
		a.p50WeightedSum += p50Ms * w
		a.p50Weight += w
	}
	a.bucket.P95Ms = max(a.bucket.P95Ms, p95Ms)
	a.bucket.PeakActiveVCs = max(a.bucket.PeakActiveVCs, peakActiveVCs)
	a.bucket.PeakParentRSSMB = max(a.bucket.PeakParentRSSMB, peakParent)
	a.bucket.PeakVoicevoxRSSMB = max(a.bucket.PeakVoicevoxRSSMB, peakVV)
	a.bucket.PeakOJTRSSMB = max(a.bucket.PeakOJTRSSMB, peakOJT)
}

func (a *timeSeriesAccum) addProviderRequests(provider string, reqs int64) {
	switch provider {
	case ProviderVoicevox:
		a.bucket.VoicevoxRequests += reqs
	case ProviderChibi:
		a.bucket.ChibiRequests += reqs
	case ProviderOpenJTalk:
		a.bucket.OpenJTalkRequests += reqs
	}
}

func getOrInitTimeSeriesAccum(byWindow map[int64]*timeSeriesAccum, windowStart, windowSec int64) *timeSeriesAccum {
	a := byWindow[windowStart]
	if a == nil {
		a = &timeSeriesAccum{
			bucket: TelemetryTimeBucket{
				WindowStart:   windowStart,
				WindowSeconds: windowSec,
			},
		}
		byWindow[windowStart] = a
	}
	return a
}

// TimeSeries returns ordered hourly telemetry buckets from since through the live current window.
func (c *TelemetryCollector) TimeSeries(ctx context.Context, since time.Time) ([]TelemetryTimeBucket, error) {
	now := c.nowFn().UTC()
	byWindow := make(map[int64]*timeSeriesAccum)

	if c.store != nil {
		rows, err := c.store.QueryTelemetryRollup(ctx, since)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			a := getOrInitTimeSeriesAccum(byWindow, r.WindowStart, r.WindowSeconds)
			a.addMetrics(
				r.WindowSeconds, r.Requests, r.CacheHits, r.Errors,
				r.SynthMsSum, r.AudioMsSum, r.P50Ms, r.P95Ms,
				r.PeakActiveVCs, r.PeakParentRSSMB, r.PeakVoicevoxRSSMB, r.PeakOJTRSSMB,
			)
			a.addProviderRequests(r.Provider, r.Requests)
		}
	}

	// Merge current in-progress window if it has activity or falls within range.
	cur := c.currentWindowSummary(now)
	if cur.WindowStart >= since.UTC().Unix() && (cur.Requests > 0 || cur.PeakActiveVCs > 0) {
		a := getOrInitTimeSeriesAccum(byWindow, cur.WindowStart, cur.WindowSeconds)
		var synthSum, audioSum int64
		for name, ps := range cur.Providers {
			synthSum += ps.SynthMsSum
			audioSum += ps.AudioMsSum
			a.addProviderRequests(name, ps.Requests)
		}
		a.addMetrics(
			cur.WindowSeconds, cur.Requests, cur.CacheHits, cur.Errors,
			synthSum, audioSum, cur.P50Ms, cur.P95Ms,
			cur.PeakActiveVCs, cur.PeakParentRSSMB, cur.PeakVoicevoxRSSMB, cur.PeakOJTRSSMB,
		)
	}

	keys := slices.Sorted(maps.Keys(byWindow))
	out := make([]TelemetryTimeBucket, 0, len(keys))
	for _, ts := range keys {
		a := byWindow[ts]
		if a.bucket.Requests > 0 {
			a.bucket.CacheHitRate = round3(float64(a.bucket.CacheHits) / float64(a.bucket.Requests))
		}
		if a.audioSum > 0 {
			a.bucket.RTF = round3(float64(a.synthSum) / float64(a.audioSum))
		}
		if a.p50Weight > 0 {
			a.bucket.P50Ms = int64(math.Round(float64(a.p50WeightedSum) / float64(a.p50Weight)))
		}
		a.bucket.PeakParentRSSMB = round1(a.bucket.PeakParentRSSMB)
		a.bucket.PeakVoicevoxRSSMB = round1(a.bucket.PeakVoicevoxRSSMB)
		a.bucket.PeakOJTRSSMB = round1(a.bucket.PeakOJTRSSMB)
		out = append(out, a.bucket)
	}
	return out, nil
}

type guildActivityOverviewQuerier interface {
	QueryGuildActivityOverview(ctx context.Context, since24h, since7d, since30d string) (store.GuildActivityOverviewRow, error)
}

// GuildActivityOverviewResult summarizes distinct active guild counts (24h/7d) and 30d scalar totals.
type GuildActivityOverviewResult struct {
	ActiveGuilds24h   int
	ActiveGuilds7d    int
	Requests30d       int64
	ActiveVCSeconds30 int64
}

// GuildActivityOverview computes 24h/7d distinct active guild counts and 30d request/VC totals
// in a single pass over guild_usage_daily + live unflushed activity without per-guild sorting.
func (c *TelemetryCollector) GuildActivityOverview(ctx context.Context, now time.Time) (GuildActivityOverviewResult, error) {
	now = now.UTC()
	since24h := now.Add(-24 * time.Hour).Format("2006-01-02")
	since7d := now.Add(-7 * 24 * time.Hour).Format("2006-01-02")
	since30d := now.Add(-30 * 24 * time.Hour).Format("2006-01-02")

	active24h := make(map[string]struct{})
	active7d := make(map[string]struct{})
	var req30d int64
	var vcSec30d int64

	if c.store != nil {
		if fast, ok := c.store.(guildActivityOverviewQuerier); ok {
			row, err := fast.QueryGuildActivityOverview(ctx, since24h, since7d, since30d)
			if err != nil {
				return GuildActivityOverviewResult{}, err
			}
			active24h = row.ActiveGuilds24h
			active7d = row.ActiveGuilds7d
			req30d = row.Requests30d
			vcSec30d = row.ActiveVCSeconds30
		} else {
			rows30d, err := c.store.QueryGuildUsageSince(ctx, since30d)
			if err != nil {
				return GuildActivityOverviewResult{}, err
			}
			for _, r := range rows30d {
				req30d += r.Requests
				vcSec30d += r.ActiveVCSeconds
				if r.LastActiveDay >= since7d {
					active7d[r.GuildID] = struct{}{}
					if r.LastActiveDay >= since24h {
						active24h[r.GuildID] = struct{}{}
					}
				}
			}
		}
	}

	c.guilds.visitPending(now, since30d, func(k guildDayKey, p *guildUsagePending) {
		req30d += p.requests
		vcSec30d += p.activeVCSeconds
		if k.dayUTC >= since7d {
			active7d[k.guildID] = struct{}{}
			if k.dayUTC >= since24h {
				active24h[k.guildID] = struct{}{}
			}
		}
	})

	return GuildActivityOverviewResult{
		ActiveGuilds24h:   len(active24h),
		ActiveGuilds7d:    len(active7d),
		Requests30d:       req30d,
		ActiveVCSeconds30: vcSec30d,
	}, nil
}

// GuildUsageSince returns per-guild daily usage aggregates from sinceDayUTC through live unflushed activity.
func (c *TelemetryCollector) GuildUsageSince(ctx context.Context, since time.Time) ([]store.GuildUsageAggregate, error) {
	now := c.nowFn().UTC()
	sinceDay := since.UTC().Format("2006-01-02")
	merged := make(map[string]*store.GuildUsageAggregate)

	if c.store != nil {
		rows, err := c.store.QueryGuildUsageSince(ctx, sinceDay)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			cp := r
			merged[r.GuildID] = &cp
		}
	}

	c.guilds.visitPending(now, sinceDay, func(k guildDayKey, p *guildUsagePending) {
		agg := merged[k.guildID]
		if agg == nil {
			agg = &store.GuildUsageAggregate{GuildID: k.guildID}
			merged[k.guildID] = agg
		}
		agg.Requests += p.requests
		agg.CacheHits += p.cacheHits
		agg.Errors += p.errors
		agg.AudioMsSum += p.audioMsSum
		agg.ActiveVCSeconds += p.activeVCSeconds
		if k.dayUTC > agg.LastActiveDay {
			agg.LastActiveDay = k.dayUTC
		}
	})

	out := make([]store.GuildUsageAggregate, 0, len(merged))
	for _, agg := range merged {
		out = append(out, *agg)
	}
	slices.SortFunc(out, func(a, b store.GuildUsageAggregate) int {
		return cmp.Or(
			cmp.Compare(b.Requests, a.Requests),
			cmp.Compare(b.ActiveVCSeconds, a.ActiveVCSeconds),
			strings.Compare(a.GuildID, b.GuildID),
		)
	})
	return out, nil
}

func (c *TelemetryCollector) loadPersistedDailyActivity(ctx context.Context, since time.Time, sinceDay string, now time.Time) (map[string]*store.DailyActivityRow, error) {
	byDay := make(map[string]*store.DailyActivityRow)
	if c.store == nil {
		return byDay, nil
	}
	rows, err := c.store.QueryDailyActivitySince(ctx, sinceDay)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		cp := r
		byDay[r.DayUTC] = &cp
	}

	// Backfill any day where hourly telemetry_rollup recorded usage prior to guild_usage_daily.
	// Cached for 10m to avoid re-scanning up to 6,480 rollup rows on every /v1/admin/activity request.
	for day, rAgg := range c.cachedRollupBackfillByDay(ctx, since, sinceDay, now) {
		if day < sinceDay {
			continue
		}
		cur := byDay[day]
		if cur == nil {
			cp := rAgg
			byDay[day] = &cp
		} else if rAgg.Requests > cur.Requests {
			// Adopt consistent request/hit/error/audio metrics from the same rollup source.
			cur.Requests = rAgg.Requests
			cur.CacheHits = rAgg.CacheHits
			cur.Errors = rAgg.Errors
			cur.AudioMsSum = rAgg.AudioMsSum
		}
	}
	return byDay, nil
}

func (c *TelemetryCollector) reconcileDailyActiveGuildCounts(
	ctx context.Context,
	today string,
	byDay map[string]*store.DailyActivityRow,
	pendingByDay map[string]map[string]struct{},
	flushedCopyByDay map[string]map[string]struct{},
) {
	var persistedToday map[string]struct{}
	if c.store != nil && len(pendingByDay[today]) > 0 {
		if rowsToday, qErr := c.store.QueryGuildUsageSince(ctx, today); qErr == nil {
			persistedToday = make(map[string]struct{}, len(rowsToday))
			for _, r := range rowsToday {
				persistedToday[r.GuildID] = struct{}{}
			}
		}
	}

	for day, gSet := range pendingByDay {
		agg := byDay[day]
		if agg == nil {
			continue
		}
		if day == today && persistedToday != nil {
			union := maps.Clone(persistedToday)
			for gid := range gSet {
				union[gid] = struct{}{}
			}
			agg.ActiveGuilds = max(agg.ActiveGuilds, len(union))
			continue
		}
		// For pre-midnight pending rows, add pending guilds not already counted in flushedByDay.
		flushed := flushedCopyByDay[day]
		newGuilds := 0
		for gid := range gSet {
			if _, ok := flushed[gid]; !ok {
				newGuilds++
			}
		}
		if agg.ActiveGuilds == 0 {
			agg.ActiveGuilds = len(gSet)
		} else {
			agg.ActiveGuilds += newGuilds
		}
	}
}

// DailyActivitySince returns per-day aggregated usage across all guilds from since through live unflushed activity.
func (c *TelemetryCollector) DailyActivitySince(ctx context.Context, since time.Time) ([]store.DailyActivityRow, error) {
	now := c.nowFn().UTC()
	sinceDay := since.UTC().Format("2006-01-02")

	byDay, err := c.loadPersistedDailyActivity(ctx, since, sinceDay, now)
	if err != nil {
		return nil, err
	}

	pendingByDay, flushedCopyByDay := c.guilds.mergePendingDaily(now, sinceDay, byDay)
	today := now.Format("2006-01-02")
	c.reconcileDailyActiveGuildCounts(ctx, today, byDay, pendingByDay, flushedCopyByDay)

	// Ensure un-flushed requests without guild context also appear for today.
	cur := c.currentWindowSummary(now)
	if today >= sinceDay && cur.Requests > 0 {
		agg := byDay[today]
		if agg == nil {
			agg = &store.DailyActivityRow{DayUTC: today}
			byDay[today] = agg
		}
		if cur.Requests > agg.Requests {
			agg.Requests = cur.Requests
			agg.CacheHits = cur.CacheHits
			agg.Errors = cur.Errors
		}
	}

	out := make([]store.DailyActivityRow, 0, len(byDay))
	for _, r := range byDay {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b store.DailyActivityRow) int {
		return strings.Compare(a.DayUTC, b.DayUTC)
	})
	return out, nil
}

func (c *TelemetryCollector) cachedRollupBackfillByDay(ctx context.Context, since time.Time, sinceDay string, now time.Time) map[string]store.DailyActivityRow {
	const backfillCacheTTL = 10 * time.Minute
	c.rollupBackfillMu.Lock()
	if c.rollupBackfillByDay != nil &&
		!c.rollupBackfillAt.IsZero() &&
		now.Sub(c.rollupBackfillAt) < backfillCacheTTL &&
		c.rollupBackfillSince <= sinceDay {
		cached := c.rollupBackfillByDay
		c.rollupBackfillMu.Unlock()
		return cached
	}
	c.rollupBackfillMu.Unlock()

	rollups, err := c.store.QueryTelemetryRollup(ctx, since)
	if err != nil {
		return nil
	}
	aggByDay := make(map[string]store.DailyActivityRow)
	for _, r := range rollups {
		day := time.Unix(r.WindowStart, 0).UTC().Format("2006-01-02")
		if day < sinceDay {
			continue
		}
		agg := aggByDay[day]
		agg.DayUTC = day
		agg.Requests += r.Requests
		agg.CacheHits += r.CacheHits
		agg.Errors += r.Errors
		agg.AudioMsSum += r.AudioMsSum
		aggByDay[day] = agg
	}

	c.rollupBackfillMu.Lock()
	c.rollupBackfillByDay = aggByDay
	c.rollupBackfillAt = now
	c.rollupBackfillSince = sinceDay
	c.rollupBackfillMu.Unlock()
	return aggByDay
}
