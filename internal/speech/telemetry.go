package speech

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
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
	LoadMs       int64
	QueryMs      int64
	SynthMs      int64
	OpusMs       int64
	AudioMs      int64
	SlotHit      bool
	SlotHitKnown bool
	ModelID      string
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

func parseStatmRSSBytes(content string, pageSize int) (uint64, error) {
	if pageSize <= 0 {
		return 0, fmt.Errorf("invalid page size: %d", pageSize)
	}
	fields := strings.Fields(content)
	if len(fields) < 2 {
		return 0, fmt.Errorf("unexpected statm format: %q", strings.TrimSpace(content))
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse resident pages from statm: %w", err)
	}
	return pages * uint64(pageSize), nil
}

// CountLE32OpusFrames counts valid 4-byte LE length-prefixed Opus packets inside blob.
func CountLE32OpusFrames(blob []byte) int {
	offset := 0
	frames := 0
	for offset+4 <= len(blob) {
		pktLen := int(binary.LittleEndian.Uint32(blob[offset : offset+4]))
		offset += 4
		if pktLen <= 0 || pktLen > maxOpusPacketBytes || offset+pktLen > len(blob) {
			break
		}
		offset += pktLen
		frames++
	}
	return frames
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
	Providers         map[string]TelemetryProviderSummary `json:"providers,omitempty"`
}

// TelemetryRuntimeSnapshot captures current sleep-safe process RSS and residency state.
type TelemetryRuntimeSnapshot struct {
	Residency          ResidencySnapshot `json:"residency"`
	ParentRSSMB        float64           `json:"parent_rss_mb"`
	VoicevoxRunning    bool              `json:"voicevox_running"`
	VoicevoxRSSMB      float64           `json:"voicevox_rss_mb"`
	VoicevoxLoadedSlot int               `json:"voicevox_loaded_slots"`
	OJTRunning         bool              `json:"ojt_running"`
	OJTRSSMB           float64           `json:"ojt_rss_mb"`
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

// TelemetryCollectorConfig configures TelemetryCollector.
type TelemetryCollectorConfig struct {
	Store               store.TelemetryStore
	Residency           *ResidencyController
	VoicevoxSupervisor  *VoicevoxSupervisor
	OpenJTalkSupervisor *OpenJTalkSupervisor
	VoicevoxMetrics     ProcessMetricsSource
	OpenJTalkMetrics    ProcessMetricsSource
	ChibiMetrics        ProcessMetricsSource
	Logger              *slog.Logger
	Now                 func() time.Time
	SampleInterval      time.Duration
	RollupInterval      time.Duration
	RetentionDays       int
	ReadRSS             func(pid int) (float64, error)
}

// TelemetryCollector tracks lock-free per-provider TTS metrics, samples RSS strictly without
// waking sleeping subprocesses, flushes active hourly rollups to SQLite, and emits silent-when-idle logs.
type TelemetryCollector struct {
	store          store.TelemetryStore
	residency      *ResidencyController
	vvMetrics      ProcessMetricsSource
	ojtMetrics     ProcessMetricsSource
	chibiMetrics   ProcessMetricsSource
	logger         *slog.Logger
	nowFn          func() time.Time
	sampleInterval time.Duration
	rollupInterval time.Duration
	retentionDays  int
	readRSS        func(pid int) (float64, error)

	providers map[string]*providerCounters

	currentActiveVCs atomic.Int64
	peakActiveVCs    atomic.Int64
	liveParentRSS    atomic.Uint64
	liveVoicevoxRSS  atomic.Uint64
	liveOJTRSS       atomic.Uint64
	liveVVSlots      atomic.Int64
	peakParentRSS    atomic.Uint64
	peakVoicevoxRSS  atomic.Uint64
	peakOJTRSS       atomic.Uint64
	windowEvictions  atomic.Int64

	windowStartUnix atomic.Int64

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

	guildMu            sync.Mutex
	guildPending       map[guildDayKey]*guildUsagePending
	activeGuilds       map[string]time.Time
	flushedGuildsByDay map[string]map[string]struct{}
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

	vvMetrics := cfg.VoicevoxMetrics
	if vvMetrics == nil && cfg.VoicevoxSupervisor != nil {
		vvMetrics = cfg.VoicevoxSupervisor
	}
	ojtMetrics := cfg.OpenJTalkMetrics
	if ojtMetrics == nil && cfg.OpenJTalkSupervisor != nil {
		ojtMetrics = cfg.OpenJTalkSupervisor
	}

	c := &TelemetryCollector{
		store:              cfg.Store,
		residency:          cfg.Residency,
		vvMetrics:          vvMetrics,
		ojtMetrics:         ojtMetrics,
		chibiMetrics:       cfg.ChibiMetrics,
		logger:             logger.With(slog.String("component", "tts-telemetry")),
		nowFn:              nowFn,
		sampleInterval:     sampleInterval,
		rollupInterval:     rollupInterval,
		retentionDays:      retentionDays,
		readRSS:            readRSS,
		providers:          providers,
		guildPending:       make(map[guildDayKey]*guildUsagePending),
		activeGuilds:       make(map[string]time.Time),
		flushedGuildsByDay: make(map[string]map[string]struct{}),
	}
	c.windowStartUnix.Store(truncateWindowStart(nowFn().UTC(), rollupInterval).Unix())
	return c
}

func truncateWindowStart(t time.Time, interval time.Duration) time.Time {
	if interval <= 0 {
		return t
	}
	return t.Truncate(interval)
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
}

// ObserveGuildSessionJoined starts tracking active VC duration for guildID.
func (c *TelemetryCollector) ObserveGuildSessionJoined(guildID string) {
	if c == nil {
		return
	}
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return
	}
	now := c.nowFn().UTC()
	c.guildMu.Lock()
	if _, exists := c.activeGuilds[gid]; !exists {
		c.activeGuilds[gid] = now
	}
	c.guildMu.Unlock()
}

// ObserveGuildSessionLeft credits elapsed VC duration for guildID and removes it from active tracking.
func (c *TelemetryCollector) ObserveGuildSessionLeft(guildID string) {
	if c == nil {
		return
	}
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return
	}
	now := c.nowFn().UTC()
	c.guildMu.Lock()
	if since, ok := c.activeGuilds[gid]; ok {
		c.creditGuildDurationLocked(gid, since, now)
		delete(c.activeGuilds, gid)
	}
	c.guildMu.Unlock()
}

func (c *TelemetryCollector) creditActiveGuildsLocked(now time.Time) {
	for gid, since := range c.activeGuilds {
		if sec := c.creditGuildDurationLocked(gid, since, now); sec > 0 {
			c.activeGuilds[gid] = since.Add(time.Duration(sec) * time.Second)
		}
	}
}

func (c *TelemetryCollector) creditGuildDurationLocked(guildID string, since, now time.Time) int64 {
	if guildID == "" || !now.After(since) {
		return 0
	}
	sec := int64(now.Sub(since).Seconds())
	if sec <= 0 {
		return 0
	}
	day := now.UTC().Format("2006-01-02")
	k := guildDayKey{dayUTC: day, guildID: guildID}
	p := c.guildPending[k]
	if p == nil {
		p = &guildUsagePending{}
		c.guildPending[k] = p
	}
	p.activeVCSeconds += sec
	return sec
}

// Record updates lock-free atomic counters for a completed synthesis request.
func (c *TelemetryCollector) Record(provider string, cacheHit bool, err error, wallMs int64, sink *SynthesisMetrics, opusBlob []byte) {
	c.RecordForGuild("", provider, cacheHit, err, wallMs, sink, opusBlob)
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
		c.recordGuildDelta(guildID, 1, boolToInt64(cacheHit), 1, 0)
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
		pc.hist[latencyBucketIndex(max(wallMs, 0))].Add(1)
	}
	c.recordGuildDelta(guildID, 1, boolToInt64(cacheHit), 0, audioMs)
}

func (c *TelemetryCollector) recordGuildDelta(guildID string, reqs, hits, errs, audioMs int64) {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return
	}
	day := c.nowFn().UTC().Format("2006-01-02")
	k := guildDayKey{dayUTC: day, guildID: gid}
	c.guildMu.Lock()
	p := c.guildPending[k]
	if p == nil {
		p = &guildUsagePending{}
		c.guildPending[k] = p
	}
	p.requests += reqs
	p.cacheHits += hits
	p.errors += errs
	p.audioMsSum += audioMs
	c.guildMu.Unlock()
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

type vvStatusTelemetry struct {
	RSSMB       float64 `json:"rss_mb"`
	LoadedSlots int     `json:"loaded_slots"`
	Evictions   uint64  `json:"evictions"`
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

	c.guildMu.Lock()
	if len(c.activeGuilds) > 0 {
		c.creditActiveGuildsLocked(c.nowFn().UTC())
	}
	c.guildMu.Unlock()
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
	if peakActive == 0 && totalReqs == 0 && evictions == 0 && len(guildRows) == 0 {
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
	if len(rows) == 0 {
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

	var firstErr error
	rollupFailed := false
	if c.store != nil {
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
			dailyDays := max(c.retentionDays, 370)
			dailyCutoff := now.Add(-time.Duration(dailyDays) * 24 * time.Hour)
			if _, err := c.store.PruneGuildUsageDaily(ctx, dailyCutoff.UTC().Format("2006-01-02")); err != nil {
				c.logger.Warn("failed to prune old guild usage daily rows", slog.Any("err", err))
			}
		}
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
	runtimeSnap := TelemetryRuntimeSnapshot{
		Residency:          resSnap,
		ParentRSSMB:        round1(math.Float64frombits(c.liveParentRSS.Load())),
		VoicevoxRunning:    vvRunning,
		VoicevoxRSSMB:      round1(math.Float64frombits(c.liveVoicevoxRSS.Load())),
		VoicevoxLoadedSlot: int(c.liveVVSlots.Load()),
		OJTRunning:         ojtRunning,
		OJTRSSMB:           round1(math.Float64frombits(c.liveOJTRSS.Load())),
	}

	cur := c.currentWindowSummary(now)

	var last24h, last7d TelemetryWindowSummary
	if c.store != nil {
		rows7d, err := c.store.QueryTelemetryRollup(ctx, now.Add(-7*24*time.Hour))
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
		last24h = aggregateRollupRows(rows24h)
		last7d = aggregateRollupRows(rows7d)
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
	return sum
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
		if r.P95Ms > ps.P95Ms {
			ps.P95Ms = r.P95Ms
		}
		sum.Providers[r.Provider] = ps

		sum.Requests += r.Requests
		sum.CacheHits += r.CacheHits
		sum.Errors += r.Errors
		sum.VVMLoads += r.VVMLoads
		sum.VVMEvictions += r.VVMEvictions
		synthSum += r.SynthMsSum
		audioSum += r.AudioMsSum
		if r.P95Ms > sum.P95Ms {
			sum.P95Ms = r.P95Ms
		}
		if r.PeakActiveVCs > sum.PeakActiveVCs {
			sum.PeakActiveVCs = r.PeakActiveVCs
		}
		if r.PeakParentRSSMB > sum.PeakParentRSSMB {
			sum.PeakParentRSSMB = r.PeakParentRSSMB
		}
		if r.PeakVoicevoxRSSMB > sum.PeakVoicevoxRSSMB {
			sum.PeakVoicevoxRSSMB = r.PeakVoicevoxRSSMB
		}
		if r.PeakOJTRSSMB > sum.PeakOJTRSSMB {
			sum.PeakOJTRSSMB = r.PeakOJTRSSMB
		}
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

// TimeSeries returns ordered hourly telemetry buckets from since through the live current window.
func (c *TelemetryCollector) TimeSeries(ctx context.Context, since time.Time) ([]TelemetryTimeBucket, error) {
	now := c.nowFn().UTC()
	type accum struct {
		bucket         TelemetryTimeBucket
		synthSum       int64
		audioSum       int64
		p50WeightedSum int64
		p50Weight      int64
	}
	byWindow := make(map[int64]*accum)

	if c.store != nil {
		rows, err := c.store.QueryTelemetryRollup(ctx, since)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			a := byWindow[r.WindowStart]
			if a == nil {
				a = &accum{
					bucket: TelemetryTimeBucket{
						WindowStart:   r.WindowStart,
						WindowSeconds: r.WindowSeconds,
					},
				}
				byWindow[r.WindowStart] = a
			}
			if r.WindowSeconds > a.bucket.WindowSeconds {
				a.bucket.WindowSeconds = r.WindowSeconds
			}
			a.bucket.Requests += r.Requests
			a.bucket.CacheHits += r.CacheHits
			a.bucket.Errors += r.Errors
			a.synthSum += r.SynthMsSum
			a.audioSum += r.AudioMsSum
			if w := latencyWeightForRow(r.Requests, r.CacheHits, r.Errors, r.P50Ms); w > 0 {
				a.p50WeightedSum += r.P50Ms * w
				a.p50Weight += w
			}
			if r.P95Ms > a.bucket.P95Ms {
				a.bucket.P95Ms = r.P95Ms
			}
			if r.PeakActiveVCs > a.bucket.PeakActiveVCs {
				a.bucket.PeakActiveVCs = r.PeakActiveVCs
			}
			if r.PeakParentRSSMB > a.bucket.PeakParentRSSMB {
				a.bucket.PeakParentRSSMB = r.PeakParentRSSMB
			}
			if r.PeakVoicevoxRSSMB > a.bucket.PeakVoicevoxRSSMB {
				a.bucket.PeakVoicevoxRSSMB = r.PeakVoicevoxRSSMB
			}
			if r.PeakOJTRSSMB > a.bucket.PeakOJTRSSMB {
				a.bucket.PeakOJTRSSMB = r.PeakOJTRSSMB
			}
			switch r.Provider {
			case ProviderVoicevox:
				a.bucket.VoicevoxRequests += r.Requests
			case ProviderChibi:
				a.bucket.ChibiRequests += r.Requests
			case ProviderOpenJTalk:
				a.bucket.OpenJTalkRequests += r.Requests
			}
		}
	}

	// Merge current in-progress window if it has activity or falls within range.
	cur := c.currentWindowSummary(now)
	if cur.WindowStart >= since.UTC().Unix() && (cur.Requests > 0 || cur.PeakActiveVCs > 0) {
		a := byWindow[cur.WindowStart]
		if a == nil {
			a = &accum{
				bucket: TelemetryTimeBucket{
					WindowStart:   cur.WindowStart,
					WindowSeconds: cur.WindowSeconds,
				},
			}
			byWindow[cur.WindowStart] = a
		}
		if cur.WindowSeconds > a.bucket.WindowSeconds {
			a.bucket.WindowSeconds = cur.WindowSeconds
		}
		a.bucket.Requests += cur.Requests
		a.bucket.CacheHits += cur.CacheHits
		a.bucket.Errors += cur.Errors
		for name, ps := range cur.Providers {
			a.synthSum += ps.SynthMsSum
			a.audioSum += ps.AudioMsSum
			switch name {
			case ProviderVoicevox:
				a.bucket.VoicevoxRequests += ps.Requests
			case ProviderChibi:
				a.bucket.ChibiRequests += ps.Requests
			case ProviderOpenJTalk:
				a.bucket.OpenJTalkRequests += ps.Requests
			}
		}
		if w := latencyWeightForRow(cur.Requests, cur.CacheHits, cur.Errors, cur.P50Ms); w > 0 {
			a.p50WeightedSum += cur.P50Ms * w
			a.p50Weight += w
		}
		if cur.P95Ms > a.bucket.P95Ms {
			a.bucket.P95Ms = cur.P95Ms
		}
		if cur.PeakActiveVCs > a.bucket.PeakActiveVCs {
			a.bucket.PeakActiveVCs = cur.PeakActiveVCs
		}
		if cur.PeakParentRSSMB > a.bucket.PeakParentRSSMB {
			a.bucket.PeakParentRSSMB = cur.PeakParentRSSMB
		}
		if cur.PeakVoicevoxRSSMB > a.bucket.PeakVoicevoxRSSMB {
			a.bucket.PeakVoicevoxRSSMB = cur.PeakVoicevoxRSSMB
		}
		if cur.PeakOJTRSSMB > a.bucket.PeakOJTRSSMB {
			a.bucket.PeakOJTRSSMB = cur.PeakOJTRSSMB
		}
	}

	keys := make([]int64, 0, len(byWindow))
	for ts := range byWindow {
		keys = append(keys, ts)
	}
	slices.Sort(keys)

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

	c.guildMu.Lock()
	if len(c.activeGuilds) > 0 {
		c.creditActiveGuildsLocked(now)
	}
	for k, p := range c.guildPending {
		if k.dayUTC < since30d {
			continue
		}
		req30d += p.requests
		vcSec30d += p.activeVCSeconds
		if k.dayUTC >= since7d {
			active7d[k.guildID] = struct{}{}
			if k.dayUTC >= since24h {
				active24h[k.guildID] = struct{}{}
			}
		}
	}
	c.guildMu.Unlock()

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

	c.guildMu.Lock()
	if len(c.activeGuilds) > 0 {
		c.creditActiveGuildsLocked(now)
	}
	for k, p := range c.guildPending {
		if k.dayUTC < sinceDay {
			continue
		}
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
	}
	c.guildMu.Unlock()

	out := make([]store.GuildUsageAggregate, 0, len(merged))
	for _, agg := range merged {
		out = append(out, *agg)
	}
	slices.SortFunc(out, func(a, b store.GuildUsageAggregate) int {
		if a.Requests != b.Requests {
			if a.Requests > b.Requests {
				return -1
			}
			return 1
		}
		if a.ActiveVCSeconds != b.ActiveVCSeconds {
			if a.ActiveVCSeconds > b.ActiveVCSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GuildID, b.GuildID)
	})
	return out, nil
}

// DailyActivitySince returns per-day aggregated usage across all guilds from since through live unflushed activity.
func (c *TelemetryCollector) DailyActivitySince(ctx context.Context, since time.Time) ([]store.DailyActivityRow, error) {
	now := c.nowFn().UTC()
	sinceDay := since.UTC().Format("2006-01-02")
	byDay := make(map[string]*store.DailyActivityRow)

	if c.store != nil {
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
		rollupByDay := c.cachedRollupBackfillByDay(ctx, since, sinceDay, now)
		for day, rAgg := range rollupByDay {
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
	}

	pendingGuildsByDay := make(map[string]map[string]struct{})
	flushedCopyByDay := make(map[string]map[string]struct{})
	c.guildMu.Lock()
	if len(c.activeGuilds) > 0 {
		c.creditActiveGuildsLocked(now)
	}
	for k, p := range c.guildPending {
		if k.dayUTC < sinceDay {
			continue
		}
		if p.requests == 0 && p.errors == 0 && p.activeVCSeconds == 0 {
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
		if pendingGuildsByDay[k.dayUTC] == nil {
			pendingGuildsByDay[k.dayUTC] = make(map[string]struct{})
		}
		pendingGuildsByDay[k.dayUTC][k.guildID] = struct{}{}
	}
	for day := range pendingGuildsByDay {
		if src := c.flushedGuildsByDay[day]; len(src) > 0 {
			dst := make(map[string]struct{}, len(src))
			for gid := range src {
				dst[gid] = struct{}{}
			}
			flushedCopyByDay[day] = dst
		}
	}
	c.guildMu.Unlock()

	today := now.Format("2006-01-02")
	var persistedToday map[string]struct{}
	if c.store != nil && len(pendingGuildsByDay[today]) > 0 {
		if rowsToday, qErr := c.store.QueryGuildUsageSince(ctx, today); qErr == nil {
			persistedToday = make(map[string]struct{}, len(rowsToday))
			for _, r := range rowsToday {
				persistedToday[r.GuildID] = struct{}{}
			}
		}
	}

	for day, gSet := range pendingGuildsByDay {
		agg := byDay[day]
		if agg == nil {
			continue
		}
		if day == today && persistedToday != nil {
			union := make(map[string]struct{}, len(persistedToday)+len(gSet))
			for gid := range persistedToday {
				union[gid] = struct{}{}
			}
			for gid := range gSet {
				union[gid] = struct{}{}
			}
			if len(union) > agg.ActiveGuilds {
				agg.ActiveGuilds = len(union)
			}
			continue
		}
		// For pre-midnight pending rows, add pending guilds not already counted in flushedGuildsByDay.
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
