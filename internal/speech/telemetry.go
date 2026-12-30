package speech

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/store"
)

const (
	defaultTelemetrySampleInterval = 60 * time.Second
	defaultTelemetryRollupInterval = time.Hour
	defaultTelemetryRetentionDays  = 90
	telemetryPruneInterval         = 24 * time.Hour
	latencyBucketCount             = 16
	opusFrameDurationMs            = 20
)

var latencyBucketBoundsMs = [latencyBucketCount]int64{
	10, 20, 40, 80, 120, 160, 250, 400, 600, 1000, 1500, 2500, 4000, 6000, 10000, 30000,
}

type metricsSinkKey struct{}
type telemetryGuildIDKey struct{}

// WithTelemetryGuildID attaches a guild ID to ctx for privacy-safe daily usage counting
// without altering SynthesisRequest or CacheKeyV3 cross-guild cache sharing.
func WithTelemetryGuildID(ctx context.Context, guildID string) context.Context {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return ctx
	}
	return context.WithValue(ctx, telemetryGuildIDKey{}, gid)
}

// TelemetryGuildIDFromContext retrieves the guild ID attached via WithTelemetryGuildID.
func TelemetryGuildIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	gid, _ := ctx.Value(telemetryGuildIDKey{}).(string)
	return gid
}

// SynthesisMetrics collects per-request timing/slot metadata from speech providers
// (e.g. X-VV-* headers from voicevox-go) without allocating when telemetry is absent.
type SynthesisMetrics struct {
	LoadMs               int64
	QueryMs              int64
	SynthMs              int64
	OpusMs               int64
	AudioMs              int64
	SemWaitMs            int64
	SpawnMs              int64
	FirstSliceSynthMs    int64
	FirstSliceSynthKnown bool
	TTFBMs               int64
	TTFBKnown            bool
	Streamed             bool
	SlotHit              bool
	SlotHitKnown         bool
	ModelID              string
}

func withMetricsSink(ctx context.Context, sink *SynthesisMetrics) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, metricsSinkKey{}, sink)
}

func metricsSinkFromContext(ctx context.Context) *SynthesisMetrics {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(metricsSinkKey{}).(*SynthesisMetrics)
	return sink
}

func latencyBucketIndex(ms int64) int {
	for i, bound := range latencyBucketBoundsMs {
		if ms <= bound {
			return i
		}
	}
	return latencyBucketCount - 1
}

func estimatePercentileMs(buckets [latencyBucketCount]uint64, p float64) int64 {
	var total uint64
	for _, c := range buckets {
		total += c
	}
	if total == 0 {
		return 0
	}
	target := uint64(math.Ceil(float64(total) * p))
	if target == 0 {
		target = 1
	}
	var cum uint64
	for i, c := range buckets {
		cum += c
		if cum >= target {
			return latencyBucketBoundsMs[i]
		}
	}
	return latencyBucketBoundsMs[latencyBucketCount-1]
}

func updateAtomicMaxInt64(dst *atomic.Int64, val int64) {
	for {
		cur := dst.Load()
		if val <= cur {
			return
		}
		if dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

func updateAtomicMaxFloat64(dst *atomic.Uint64, val float64) {
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
		return
	}
	for {
		curBits := dst.Load()
		if val <= math.Float64frombits(curBits) {
			return
		}
		if dst.CompareAndSwap(curBits, math.Float64bits(val)) {
			return
		}
	}
}

type providerCounters struct {
	requests   atomic.Int64
	cacheHits  atomic.Int64
	errors     atomic.Int64
	synthMsSum atomic.Int64
	audioMsSum atomic.Int64
	loadMsSum  atomic.Int64
	vvmLoads   atomic.Int64
	hist       [latencyBucketCount]atomic.Uint64
}

type providerSnapshot struct {
	requests   int64
	cacheHits  int64
	errors     int64
	synthMsSum int64
	audioMsSum int64
	loadMsSum  int64
	vvmLoads   int64
	hist       [latencyBucketCount]uint64
}

func (c *providerCounters) swap() providerSnapshot {
	snap := providerSnapshot{
		requests:   c.requests.Swap(0),
		cacheHits:  c.cacheHits.Swap(0),
		errors:     c.errors.Swap(0),
		synthMsSum: c.synthMsSum.Swap(0),
		audioMsSum: c.audioMsSum.Swap(0),
		loadMsSum:  c.loadMsSum.Swap(0),
		vvmLoads:   c.vvmLoads.Swap(0),
	}
	for i := range c.hist {
		snap.hist[i] = c.hist[i].Swap(0)
	}
	return snap
}

func (c *providerCounters) restore(snap providerSnapshot) {
	c.requests.Add(snap.requests)
	c.cacheHits.Add(snap.cacheHits)
	c.errors.Add(snap.errors)
	c.synthMsSum.Add(snap.synthMsSum)
	c.audioMsSum.Add(snap.audioMsSum)
	c.loadMsSum.Add(snap.loadMsSum)
	c.vvmLoads.Add(snap.vvmLoads)
	for i := range c.hist {
		if snap.hist[i] > 0 {
			c.hist[i].Add(snap.hist[i])
		}
	}
}

func (c *providerCounters) read() providerSnapshot {
	snap := providerSnapshot{
		requests:   c.requests.Load(),
		cacheHits:  c.cacheHits.Load(),
		errors:     c.errors.Load(),
		synthMsSum: c.synthMsSum.Load(),
		audioMsSum: c.audioMsSum.Load(),
		loadMsSum:  c.loadMsSum.Load(),
		vvmLoads:   c.vvmLoads.Load(),
	}
	for i := range c.hist {
		snap.hist[i] = c.hist[i].Load()
	}
	return snap
}

const (
	PrewarmSourceJoinPredict = "join_predict"
	PrewarmSourceVCJoin      = "vc_join"
	PrewarmSourceTyping      = "typing"
	PrewarmSourceVoiceChange = "voice_change"
	PrewarmSourceQueueNext   = "queue_next"
)

var knownPrewarmSources = []string{
	PrewarmSourceJoinPredict,
	PrewarmSourceVCJoin,
	PrewarmSourceTyping,
	PrewarmSourceVoiceChange,
	PrewarmSourceQueueNext,
}

type prewarmCounters struct {
	attempts        atomic.Int64
	hits            atomic.Int64
	skippedGuard    atomic.Int64
	skippedCooldown atomic.Int64
	errors          atomic.Int64
}

type prewarmSnapshot struct {
	attempts        int64
	hits            int64
	skippedGuard    int64
	skippedCooldown int64
	errors          int64
}

func (c *prewarmCounters) swap() prewarmSnapshot {
	return prewarmSnapshot{
		attempts:        c.attempts.Swap(0),
		hits:            c.hits.Swap(0),
		skippedGuard:    c.skippedGuard.Swap(0),
		skippedCooldown: c.skippedCooldown.Swap(0),
		errors:          c.errors.Swap(0),
	}
}

func (c *prewarmCounters) restore(s prewarmSnapshot) {
	c.attempts.Add(s.attempts)
	c.hits.Add(s.hits)
	c.skippedGuard.Add(s.skippedGuard)
	c.skippedCooldown.Add(s.skippedCooldown)
	c.errors.Add(s.errors)
}

func (c *prewarmCounters) read() prewarmSnapshot {
	return prewarmSnapshot{
		attempts:        c.attempts.Load(),
		hits:            c.hits.Load(),
		skippedGuard:    c.skippedGuard.Load(),
		skippedCooldown: c.skippedCooldown.Load(),
		errors:          c.errors.Load(),
	}
}

func (s prewarmSnapshot) activityCount() int64 {
	return s.attempts + s.hits + s.skippedGuard + s.skippedCooldown + s.errors
}

// TelemetryPrewarmSourceSummary captures predictive prewarm metrics for a single trigger source.
type TelemetryPrewarmSourceSummary struct {
	Attempts        int64   `json:"attempts"`
	Hits            int64   `json:"hits"`
	HitRate         float64 `json:"hit_rate"`
	SkippedGuard    int64   `json:"skipped_guard"`
	SkippedCooldown int64   `json:"skipped_cooldown"`
	Errors          int64   `json:"errors"`
}

// TelemetryPrewarmSummary aggregates predictive prewarm effectiveness across all trigger sources.
type TelemetryPrewarmSummary struct {
	Attempts        int64                                    `json:"attempts"`
	Hits            int64                                    `json:"hits"`
	HitRate         float64                                  `json:"hit_rate"`
	SkippedGuard    int64                                    `json:"skipped_guard"`
	SkippedCooldown int64                                    `json:"skipped_cooldown"`
	Errors          int64                                    `json:"errors"`
	BySource        map[string]TelemetryPrewarmSourceSummary `json:"by_source,omitempty"`
}

// TelemetryProviderSummary aggregates telemetry statistics for a single provider or overall window.
type TelemetryProviderSummary struct {
	Requests     int64   `json:"requests"`
	CacheHits    int64   `json:"cache_hits"`
	CacheHitRate float64 `json:"cache_hit_rate"`
	Errors       int64   `json:"errors"`
	SynthMsSum   int64   `json:"synth_ms_sum"`
	AudioMsSum   int64   `json:"audio_ms_sum"`
	LoadMsSum    int64   `json:"load_ms_sum"`
	RTF          float64 `json:"rtf"`
	P50Ms        int64   `json:"p50_ms"`
	P95Ms        int64   `json:"p95_ms"`
	VVMLoads     int64   `json:"vvm_loads"`
	VVMEvictions int64   `json:"vvm_evictions"`
}

// TelemetryWindowSummary captures aggregated counts, latency, and peak RSS over a time range.
type TelemetryWindowSummary struct {
	WindowStart       int64                               `json:"window_start,omitempty"`
	WindowSeconds     int64                               `json:"window_seconds,omitempty"`
	Requests          int64                               `json:"requests"`
	CacheHits         int64                               `json:"cache_hits"`
	CacheHitRate      float64                             `json:"cache_hit_rate"`
	Errors            int64                               `json:"errors"`
	RTF               float64                             `json:"rtf"`
	P50Ms             int64                               `json:"p50_ms"`
	P95Ms             int64                               `json:"p95_ms"`
	VVMLoads          int64                               `json:"vvm_loads"`
	VVMEvictions      int64                               `json:"vvm_evictions"`
	PeakActiveVCs     int64                               `json:"peak_active_vcs"`
	PeakParentRSSMB   float64                             `json:"peak_parent_rss_mb"`
	PeakVoicevoxRSSMB float64                             `json:"peak_voicevox_rss_mb"`
	PeakOJTRSSMB      float64                             `json:"peak_ojt_rss_mb"`
	PeakChibiRSSMB    float64                             `json:"peak_chibi_rss_mb,omitempty"`
	Providers         map[string]TelemetryProviderSummary `json:"providers,omitempty"`
	Prewarm           *TelemetryPrewarmSummary            `json:"prewarm,omitempty"`
}

// TelemetryRuntimeSnapshot captures current sleep-safe process RSS and residency state.
type TelemetryRuntimeSnapshot struct {
	Residency           ResidencySnapshot `json:"residency"`
	ParentRSSMB         float64           `json:"parent_rss_mb"`
	VoicevoxRunning     bool              `json:"voicevox_running"`
	VoicevoxRSSMB       float64           `json:"voicevox_rss_mb"`
	VoicevoxLoadedSlot  int               `json:"voicevox_loaded_slots"`
	OJTRunning          bool              `json:"ojt_running"`
	OJTRSSMB            float64           `json:"ojt_rss_mb"`
	ChibiRunning        bool              `json:"chibi_running"`
	ChibiRSSMB          float64           `json:"chibi_rss_mb"`
	AudioCacheEvictions int64             `json:"audio_cache_evictions,omitempty"`
	SentenceSplitHits   int64             `json:"sentence_split_hits,omitempty"`
}

// TelemetryResponse is served by GET /v1/telemetry.
type TelemetryResponse struct {
	Timestamp     string                   `json:"timestamp"`
	Runtime       TelemetryRuntimeSnapshot `json:"runtime"`
	CurrentWindow TelemetryWindowSummary   `json:"current_window"`
	Last24h       TelemetryWindowSummary   `json:"last_24h"`
	Last7d        TelemetryWindowSummary   `json:"last_7d"`
}

// TelemetryTimeBucket represents an aggregated hourly time-series bucket across providers.
type TelemetryTimeBucket struct {
	WindowStart       int64   `json:"window_start"`
	WindowSeconds     int64   `json:"window_seconds"`
	Requests          int64   `json:"requests"`
	CacheHits         int64   `json:"cache_hits"`
	CacheHitRate      float64 `json:"cache_hit_rate"`
	Errors            int64   `json:"errors"`
	RTF               float64 `json:"rtf"`
	P50Ms             int64   `json:"p50_ms"`
	P95Ms             int64   `json:"p95_ms"`
	PeakActiveVCs     int64   `json:"peak_active_vcs"`
	PeakParentRSSMB   float64 `json:"peak_parent_rss_mb"`
	PeakVoicevoxRSSMB float64 `json:"peak_voicevox_rss_mb"`
	PeakOJTRSSMB      float64 `json:"peak_ojt_rss_mb"`
	VoicevoxRequests  int64   `json:"voicevox_requests"`
	ChibiRequests     int64   `json:"chibi_requests"`
	OpenJTalkRequests int64   `json:"openjtalk_requests"`
}

type guildDayKey struct {
	dayUTC  string
	guildID string
}

type guildUsagePending struct {
	requests        int64
	cacheHits       int64
	errors          int64
	audioMsSum      int64
	activeVCSeconds int64
}

// guildUsageLedger owns privacy-safe per-guild daily pending counters, non-guild (livestream)
// daily pending deltas, active VC start timestamps, and recently flushed guild sets.
type guildUsageLedger struct {
	mu              sync.Mutex
	pending         map[guildDayKey]*guildUsagePending
	nonGuildPending map[string]*guildUsagePending
	activeGuilds    map[string]time.Time
	flushedByDay    map[string]map[string]struct{}
}

func newGuildUsageLedger() guildUsageLedger {
	return guildUsageLedger{
		pending:         make(map[guildDayKey]*guildUsagePending),
		nonGuildPending: make(map[string]*guildUsagePending),
		activeGuilds:    make(map[string]time.Time),
		flushedByDay:    make(map[string]map[string]struct{}),
	}
}

func (l *guildUsageLedger) pendingEntryLocked(k guildDayKey) *guildUsagePending {
	p := l.pending[k]
	if p == nil {
		p = &guildUsagePending{}
		l.pending[k] = p
	}
	return p
}

func (l *guildUsageLedger) nonGuildEntryLocked(dayUTC string) *guildUsagePending {
	p := l.nonGuildPending[dayUTC]
	if p == nil {
		p = &guildUsagePending{}
		l.nonGuildPending[dayUTC] = p
	}
	return p
}

func (l *guildUsageLedger) joined(guildID string, now time.Time) {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return
	}
	l.mu.Lock()
	if _, exists := l.activeGuilds[gid]; !exists {
		l.activeGuilds[gid] = now
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) left(guildID string, now time.Time) {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return
	}
	l.mu.Lock()
	if since, ok := l.activeGuilds[gid]; ok {
		l.creditDurationLocked(gid, since, now)
		delete(l.activeGuilds, gid)
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) recordDelta(guildID, dayUTC string, reqs, hits, errs, audioMs int64) {
	gid := strings.TrimSpace(guildID)
	l.mu.Lock()
	var p *guildUsagePending
	if gid == "" {
		p = l.nonGuildEntryLocked(dayUTC)
	} else {
		p = l.pendingEntryLocked(guildDayKey{dayUTC: dayUTC, guildID: gid})
	}
	p.requests += reqs
	p.cacheHits += hits
	p.errors += errs
	p.audioMsSum += audioMs
	l.mu.Unlock()
}

func (l *guildUsageLedger) creditActive(now time.Time) {
	l.mu.Lock()
	if len(l.activeGuilds) > 0 {
		l.creditActiveLocked(now)
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) creditActiveLocked(now time.Time) {
	for gid, since := range l.activeGuilds {
		if sec := l.creditDurationLocked(gid, since, now); sec > 0 {
			l.activeGuilds[gid] = since.Add(time.Duration(sec) * time.Second)
		}
	}
}

func (l *guildUsageLedger) creditDurationLocked(guildID string, since, now time.Time) int64 {
	if guildID == "" || !now.After(since) {
		return 0
	}
	sec := int64(now.Sub(since).Seconds())
	if sec <= 0 {
		return 0
	}
	p := l.pendingEntryLocked(guildDayKey{dayUTC: now.UTC().Format("2006-01-02"), guildID: guildID})
	p.activeVCSeconds += sec
	return sec
}

func (l *guildUsageLedger) drainPending(now time.Time) ([]store.GuildUsageDailyRow, map[string]guildUsagePending) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.activeGuilds) > 0 {
		l.creditActiveLocked(now)
	}
	rows := make([]store.GuildUsageDailyRow, 0, len(l.pending))
	for k, p := range l.pending {
		if p.requests == 0 && p.errors == 0 && p.activeVCSeconds == 0 {
			continue
		}
		rows = append(rows, store.GuildUsageDailyRow{
			DayUTC:          k.dayUTC,
			GuildID:         k.guildID,
			Requests:        p.requests,
			CacheHits:       p.cacheHits,
			Errors:          p.errors,
			AudioMsSum:      p.audioMsSum,
			ActiveVCSeconds: p.activeVCSeconds,
		})
	}
	if len(l.pending) > 0 {
		l.pending = make(map[guildDayKey]*guildUsagePending)
	}
	var nonGuild map[string]guildUsagePending
	if len(l.nonGuildPending) > 0 {
		nonGuild = make(map[string]guildUsagePending, len(l.nonGuildPending))
		for day, p := range l.nonGuildPending {
			if p.requests == 0 && p.errors == 0 && p.audioMsSum == 0 {
				continue
			}
			nonGuild[day] = *p
		}
		l.nonGuildPending = make(map[string]*guildUsagePending)
	}
	return rows, nonGuild
}

func (l *guildUsageLedger) restorePending(rows []store.GuildUsageDailyRow) {
	l.mu.Lock()
	for _, r := range rows {
		p := l.pendingEntryLocked(guildDayKey{dayUTC: r.DayUTC, guildID: r.GuildID})
		p.requests += r.Requests
		p.cacheHits += r.CacheHits
		p.errors += r.Errors
		p.audioMsSum += r.AudioMsSum
		p.activeVCSeconds += r.ActiveVCSeconds
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) restoreNonGuildPending(rows map[string]guildUsagePending) {
	if len(rows) == 0 {
		return
	}
	l.mu.Lock()
	for day, r := range rows {
		p := l.nonGuildEntryLocked(day)
		p.requests += r.requests
		p.cacheHits += r.cacheHits
		p.errors += r.errors
		p.audioMsSum += r.audioMsSum
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) markFlushed(rows []store.GuildUsageDailyRow, now time.Time) {
	today := now.Format("2006-01-02")
	yesterday := now.Add(-24 * time.Hour).Format("2006-01-02")
	l.mu.Lock()
	for _, r := range rows {
		if r.DayUTC < yesterday {
			continue
		}
		if l.flushedByDay[r.DayUTC] == nil {
			l.flushedByDay[r.DayUTC] = make(map[string]struct{})
		}
		l.flushedByDay[r.DayUTC][r.GuildID] = struct{}{}
	}
	for d := range l.flushedByDay {
		if d < yesterday && d != today {
			delete(l.flushedByDay, d)
		}
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) visitPending(now time.Time, sinceDay string, fn func(k guildDayKey, p *guildUsagePending)) {
	l.mu.Lock()
	if len(l.activeGuilds) > 0 {
		l.creditActiveLocked(now)
	}
	for k, p := range l.pending {
		if k.dayUTC < sinceDay {
			continue
		}
		fn(k, p)
	}
	l.mu.Unlock()
}

func (l *guildUsageLedger) mergePendingDaily(now time.Time, sinceDay string, byDay map[string]*store.DailyActivityRow) (map[string]map[string]struct{}, map[string]map[string]struct{}) {
	pendingByDay := make(map[string]map[string]struct{})
	flushedCopyByDay := make(map[string]map[string]struct{})
	l.mu.Lock()
	if len(l.activeGuilds) > 0 {
		l.creditActiveLocked(now)
	}
	for k, p := range l.pending {
		if k.dayUTC < sinceDay || (p.requests == 0 && p.errors == 0 && p.activeVCSeconds == 0) {
			continue
		}
		agg := byDay[k.dayUTC]
		if agg == nil {
			agg = &store.DailyActivityRow{DayUTC: k.dayUTC}
			byDay[k.dayUTC] = agg
		}
		agg.Requests += p.requests
		agg.CacheHits += p.cacheHits
		agg.Errors += p.errors
		agg.AudioMsSum += p.audioMsSum
		agg.ActiveVCSeconds += p.activeVCSeconds
		if pendingByDay[k.dayUTC] == nil {
			pendingByDay[k.dayUTC] = make(map[string]struct{})
		}
		pendingByDay[k.dayUTC][k.guildID] = struct{}{}
	}
	for day, p := range l.nonGuildPending {
		if day < sinceDay || (p.requests == 0 && p.errors == 0 && p.audioMsSum == 0) {
			continue
		}
		agg := byDay[day]
		if agg == nil {
			agg = &store.DailyActivityRow{DayUTC: day}
			byDay[day] = agg
		}
		agg.Requests += p.requests
		agg.CacheHits += p.cacheHits
		agg.Errors += p.errors
		agg.AudioMsSum += p.audioMsSum
	}
	for day := range pendingByDay {
		if src := l.flushedByDay[day]; len(src) > 0 {
			flushedCopyByDay[day] = maps.Clone(src)
		}
	}
	l.mu.Unlock()
	return pendingByDay, flushedCopyByDay
}

// TelemetryCollectorConfig configures TelemetryCollector.
type TelemetryCollectorConfig struct {
	Store               store.TelemetryStore
	Residency           *ResidencyController
	VoicevoxMetrics     ProcessMetricsSource
	OpenJTalkMetrics    ProcessMetricsSource
	ChibiMetrics        ProcessMetricsSource
	AudioCacheEvictions func() int64
	Logger              *slog.Logger
	Now                 func() time.Time
	SampleInterval      time.Duration
	RollupInterval      time.Duration
	RetentionDays       int
	ReadRSS             func(pid int) (float64, error)
	OnFlush             func(ctx context.Context)
	OnDailyPrune        func(ctx context.Context, cutoff time.Time)
}

// TelemetryCollector tracks lock-free per-provider TTS metrics, samples RSS strictly without
// waking sleeping subprocesses, flushes active hourly rollups to SQLite, and emits silent-when-idle logs.
type TelemetryCollector struct {
	store                 store.TelemetryStore
	residency             *ResidencyController
	vvMetrics             ProcessMetricsSource
	ojtMetrics            ProcessMetricsSource
	chibiMetrics          ProcessMetricsSource
	audioCacheEvictionsFn func() int64
	sentenceSplitHitsFn   atomic.Pointer[func() int64]
	logger                *slog.Logger
	nowFn                 func() time.Time
	sampleInterval        time.Duration
	rollupInterval        time.Duration
	retentionDays         int
	readRSS               func(pid int) (float64, error)
	onFlush               func(ctx context.Context)
	onDailyPrune          func(ctx context.Context, cutoff time.Time)

	providers map[string]*providerCounters
	prewarms  map[string]*prewarmCounters

	currentActiveVCs atomic.Int64
	peakActiveVCs    atomic.Int64
	liveParentRSS    atomic.Uint64
	liveVoicevoxRSS  atomic.Uint64
	liveOJTRSS       atomic.Uint64
	liveChibiRSS     atomic.Uint64
	liveVVSlots      atomic.Int64
	peakParentRSS    atomic.Uint64
	peakVoicevoxRSS  atomic.Uint64
	peakOJTRSS       atomic.Uint64
	peakChibiRSS     atomic.Uint64
	windowEvictions  atomic.Int64

	windowStartUnix atomic.Int64
	wakeCh          chan struct{}

	sampleMu        sync.Mutex
	sampleInFlight  bool
	lastSampleAt    time.Time
	lastVVPID       int
	lastVVEvictions uint64
	lastPruneUnix   int64

	rollupBackfillMu    sync.Mutex
	rollupBackfillAt    time.Time
	rollupBackfillSince string
	rollupBackfillByDay map[string]store.DailyActivityRow

	guilds guildUsageLedger
}

var knownTelemetryProviders = []string{ProviderOpenJTalk, ProviderChibi, ProviderVoicevox}

// NewTelemetryCollector creates a lock-free TTS telemetry collector.
func NewTelemetryCollector(cfg TelemetryCollectorConfig) *TelemetryCollector {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sampleInterval := cfg.SampleInterval
	if sampleInterval <= 0 {
		sampleInterval = defaultTelemetrySampleInterval
	}
	rollupInterval := cfg.RollupInterval
	if rollupInterval <= 0 {
		rollupInterval = defaultTelemetryRollupInterval
	}
	retentionDays := cfg.RetentionDays
	if retentionDays <= 0 {
		retentionDays = defaultTelemetryRetentionDays
	}
	readRSS := cfg.ReadRSS
	if readRSS == nil {
		readRSS = ReadProcessRSSMB
	}

	providers := make(map[string]*providerCounters, len(knownTelemetryProviders))
	for _, name := range knownTelemetryProviders {
		providers[name] = &providerCounters{}
	}
	prewarms := make(map[string]*prewarmCounters, len(knownPrewarmSources))
	for _, src := range knownPrewarmSources {
		prewarms[src] = &prewarmCounters{}
	}

	c := &TelemetryCollector{
		store:                 cfg.Store,
		residency:             cfg.Residency,
		vvMetrics:             cfg.VoicevoxMetrics,
		ojtMetrics:            cfg.OpenJTalkMetrics,
		chibiMetrics:          cfg.ChibiMetrics,
		audioCacheEvictionsFn: cfg.AudioCacheEvictions,
		logger:                logger.With(slog.String("component", "tts-telemetry")),
		nowFn:                 nowFn,
		sampleInterval:        sampleInterval,
		rollupInterval:        rollupInterval,
		retentionDays:         retentionDays,
		readRSS:               readRSS,
		onFlush:               cfg.OnFlush,
		onDailyPrune:          cfg.OnDailyPrune,
		providers:             providers,
		prewarms:              prewarms,
		wakeCh:                make(chan struct{}, 1),
		guilds:                newGuildUsageLedger(),
	}
	c.windowStartUnix.Store(truncateWindowStart(nowFn().UTC(), rollupInterval).Unix())
	return c
}

func (c *TelemetryCollector) notifyActivity() {
	if c == nil || c.wakeCh == nil {
		return
	}
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

// SetSentenceSplitHitsFunc attaches a lock-free reader for cumulative H6 sentence-split L1 hits.
func (c *TelemetryCollector) SetSentenceSplitHitsFunc(fn func() int64) {
	if c == nil {
		return
	}
	if fn == nil {
		c.sentenceSplitHitsFn.Store(nil)
		return
	}
	f := fn
	c.sentenceSplitHitsFn.Store(&f)
}

func (c *TelemetryCollector) prewarmCountersFor(source string) *prewarmCounters {
	if c == nil {
		return nil
	}
	return c.prewarms[strings.TrimSpace(source)]
}

// RecordPrewarmAttempt records a predictive/lookahead prewarm dispatch for source.
func (c *TelemetryCollector) RecordPrewarmAttempt(source string) {
	if pc := c.prewarmCountersFor(source); pc != nil {
		pc.attempts.Add(1)
		c.notifyActivity()
	}
}

// RecordPrewarmHit records a confirmed synthesis matching a prior prewarm from source.
func (c *TelemetryCollector) RecordPrewarmHit(source string) {
	if pc := c.prewarmCountersFor(source); pc != nil {
		pc.hits.Add(1)
		c.notifyActivity()
	}
}

// RecordPrewarmSkippedGuard records a prewarm suppressed by engine-safety/busy/rate guards.
func (c *TelemetryCollector) RecordPrewarmSkippedGuard(source string) {
	if pc := c.prewarmCountersFor(source); pc != nil {
		pc.skippedGuard.Add(1)
		c.notifyActivity()
	}
}

// RecordPrewarmSkippedCooldown records a prewarm suppressed by style/debounce cooldown.
func (c *TelemetryCollector) RecordPrewarmSkippedCooldown(source string) {
	if pc := c.prewarmCountersFor(source); pc != nil {
		pc.skippedCooldown.Add(1)
		c.notifyActivity()
	}
}

// RecordPrewarmError records a failed prewarm execution for source.
func (c *TelemetryCollector) RecordPrewarmError(source string) {
	if pc := c.prewarmCountersFor(source); pc != nil {
		pc.errors.Add(1)
		c.notifyActivity()
	}
}

func (c *TelemetryCollector) countersFor(provider string) *providerCounters {
	key := strings.ToLower(strings.TrimSpace(provider))
	if pc, ok := c.providers[key]; ok {
		return pc
	}
	return c.providers[DefaultProvider]
}

// ObserveActiveVCs updates current and window-peak active VC counts.
func (c *TelemetryCollector) ObserveActiveVCs(n int) {
	if c == nil {
		return
	}
	if n < 0 {
		n = 0
	}
	c.currentActiveVCs.Store(int64(n))
	updateAtomicMaxInt64(&c.peakActiveVCs, int64(n))
	if n > 0 {
		c.notifyActivity()
	}
}

// ObserveGuildSessionJoined starts tracking active VC duration for guildID.
func (c *TelemetryCollector) ObserveGuildSessionJoined(guildID string) {
	if c == nil {
		return
	}
	c.guilds.joined(guildID, c.nowFn().UTC())
	c.notifyActivity()
}

// ObserveGuildSessionLeft credits elapsed VC duration for guildID and removes it from active tracking.
func (c *TelemetryCollector) ObserveGuildSessionLeft(guildID string) {
	if c == nil {
		return
	}
	c.guilds.left(guildID, c.nowFn().UTC())
}

// Record updates lock-free atomic counters for a completed synthesis request.
func (c *TelemetryCollector) Record(provider string, cacheHit bool, err error, wallMs int64, sink *SynthesisMetrics, opusBlob []byte) {
	c.RecordForGuild("", provider, cacheHit, err, wallMs, sink, opusBlob)
}

// RecordErrorOnly increments the error counter without double-counting requests (used when a
// downstream streaming rescaler fails after the logical request was already counted).
func (c *TelemetryCollector) RecordErrorOnly(guildID, provider string) {
	if c == nil {
		return
	}
	pc := c.countersFor(provider)
	pc.errors.Add(1)
	c.guilds.recordDelta(guildID, c.nowFn().UTC().Format("2006-01-02"), 0, 0, 1, 0)
	c.notifyActivity()
}

// RecordForGuild updates global provider telemetry and optional privacy-safe per-guild daily counters.
func (c *TelemetryCollector) RecordForGuild(guildID, provider string, cacheHit bool, err error, wallMs int64, sink *SynthesisMetrics, opusBlob []byte) {
	if c == nil {
		return
	}
	pc := c.countersFor(provider)
	pc.requests.Add(1)
	if cacheHit {
		pc.cacheHits.Add(1)
	}
	if err != nil {
		pc.errors.Add(1)
		c.guilds.recordDelta(guildID, c.nowFn().UTC().Format("2006-01-02"), 1, boolToInt64(cacheHit), 1, 0)
		c.notifyActivity()
		return
	}

	audioMs := int64(0)
	synthMs := wallMs
	loadMs := int64(0)
	if sink != nil {
		if sink.AudioMs > 0 {
			audioMs = sink.AudioMs
		}
		if sink.SynthMs > 0 || sink.QueryMs > 0 || sink.OpusMs > 0 {
			synthMs = sink.SynthMs + sink.QueryMs + sink.OpusMs
		}
		if sink.LoadMs > 0 {
			loadMs = sink.LoadMs
		}
		if sink.SlotHitKnown && !sink.SlotHit {
			pc.vvmLoads.Add(1)
		}
	}
	if audioMs <= 0 && len(opusBlob) > 0 {
		audioMs = int64(CountLE32OpusFrames(opusBlob) * opusFrameDurationMs)
	}
	if synthMs < 0 {
		synthMs = 0
	}
	if !cacheHit {
		pc.synthMsSum.Add(synthMs)
		pc.audioMsSum.Add(audioMs)
		if loadMs > 0 {
			pc.loadMsSum.Add(loadMs)
		}
		histMs := wallMs
		if sink != nil && sink.Streamed && sink.TTFBKnown {
			histMs = sink.TTFBMs
		}
		pc.hist[latencyBucketIndex(max(histMs, 0))].Add(1)
	}
	c.guilds.recordDelta(guildID, c.nowFn().UTC().Format("2006-01-02"), 1, boolToInt64(cacheHit), 0, audioMs)
	c.notifyActivity()
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// SampleOnce collects parent RSS and, ONLY when subprocesses are already running, child RSS
// and voicevox-go /v1/status metrics. Strictly never wakes sleeping workers.
func (c *TelemetryCollector) SampleOnce(ctx context.Context) {
	if c == nil {
		return
	}
	if parentRSS, err := c.readRSS(0); err == nil && parentRSS > 0 {
		c.liveParentRSS.Store(math.Float64bits(parentRSS))
		updateAtomicMaxFloat64(&c.peakParentRSS, parentRSS)
	}

	if c.vvMetrics != nil {
		m := c.vvMetrics.RuntimeMetrics(ctx, c.readRSS)
		if m.Running {
			if m.HasEvictions {
				c.liveVVSlots.Store(int64(m.LoadedSlots))
				c.sampleMu.Lock()
				if m.PID != c.lastVVPID || m.Evictions < c.lastVVEvictions {
					c.lastVVPID = m.PID
					c.lastVVEvictions = m.Evictions
				} else if delta := m.Evictions - c.lastVVEvictions; delta > 0 {
					c.windowEvictions.Add(int64(delta))
					c.lastVVEvictions = m.Evictions
				}
				c.sampleMu.Unlock()
			}
			if m.RSSMB > 0 {
				c.liveVoicevoxRSS.Store(math.Float64bits(m.RSSMB))
				updateAtomicMaxFloat64(&c.peakVoicevoxRSS, m.RSSMB)
			}
		} else {
			c.liveVoicevoxRSS.Store(0)
			c.liveVVSlots.Store(0)
			c.sampleMu.Lock()
			c.lastVVPID = 0
			c.lastVVEvictions = 0
			c.sampleMu.Unlock()
		}
	}

	if c.ojtMetrics != nil {
		m := c.ojtMetrics.RuntimeMetrics(ctx, c.readRSS)
		if m.Running {
			if m.RSSMB > 0 {
				c.liveOJTRSS.Store(math.Float64bits(m.RSSMB))
				updateAtomicMaxFloat64(&c.peakOJTRSS, m.RSSMB)
			}
		} else {
			c.liveOJTRSS.Store(0)
		}
	}

	if c.chibiMetrics != nil {
		m := c.chibiMetrics.RuntimeMetrics(ctx, c.readRSS)
		if m.Running {
			if m.RSSMB > 0 {
				c.liveChibiRSS.Store(math.Float64bits(m.RSSMB))
				updateAtomicMaxFloat64(&c.peakChibiRSS, m.RSSMB)
			}
		} else {
			c.liveChibiRSS.Store(0)
		}
	}

	c.guilds.creditActive(c.nowFn().UTC())
}

// SampleOnceBounded samples running processes at most once per minInterval with a bounded
// context timeout and singleflight/in-flight deduplication so concurrent admin snapshots
// never duplicate voicevox-go UDS probes.
func (c *TelemetryCollector) SampleOnceBounded(ctx context.Context, minInterval, probeTimeout time.Duration) {
	now := c.nowFn().UTC()
	c.sampleMu.Lock()
	if c.sampleInFlight || (!c.lastSampleAt.IsZero() && now.Sub(c.lastSampleAt) < minInterval) {
		c.sampleMu.Unlock()
		return
	}
	c.sampleInFlight = true
	c.sampleMu.Unlock()

	defer func() {
		c.sampleMu.Lock()
		c.sampleInFlight = false
		c.lastSampleAt = c.nowFn().UTC()
		c.sampleMu.Unlock()
	}()

	sCtx := ctx
	var cancel context.CancelFunc
	if probeTimeout > 0 {
		sCtx, cancel = context.WithTimeout(ctx, probeTimeout)
		defer cancel()
	}
	c.SampleOnce(sCtx)
}
