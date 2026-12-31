package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liria24/voicett/internal/store"
)

type stubMetricProvider struct {
	name    string
	blob    []byte
	err     error
	metrics *SynthesisMetrics
}

func (p *stubMetricProvider) Name() string { return p.name }

func (p *stubMetricProvider) SynthesizeRaw(ctx context.Context, _ SynthesisRequest) ([]byte, error) {
	if sink := metricsSinkFromContext(ctx); sink != nil && p.metrics != nil {
		*sink = *p.metrics
	}
	if p.err != nil {
		return nil, p.err
	}
	return p.blob, nil
}

func makeFakeLE32Opus(frames int) []byte {
	var buf bytes.Buffer
	pkt := []byte{0xF8, 0xFF, 0xFE}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
	for i := 0; i < frames; i++ {
		buf.Write(hdr[:])
		buf.Write(pkt)
	}
	return buf.Bytes()
}

func TestTelemetryRouterMetricsAndHeaderParsing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	col := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})

	// 1. Verify X-VV-* header/trailer parsing.
	sink := &SynthesisMetrics{}
	h := http.Header{}
	h.Set("X-VV-Load-Ms", "12")
	h.Set("X-VV-Slot-Hit", "0")
	h.Set("X-VV-Model-Id", "model-a")
	tr := http.Header{}
	tr.Set("X-VV-Query-Ms", "5")
	tr.Set("X-VV-Synth-Ms", "40")
	tr.Set("X-VV-Opus-Ms", "3")
	tr.Set("X-VV-Audio-Ms", "200")
	populateVoicevoxMetrics(sink, h, tr)
	if sink.LoadMs != 12 || sink.QueryMs != 5 || sink.SynthMs != 40 || sink.OpusMs != 3 ||
		sink.AudioMs != 200 || !sink.SlotHitKnown || sink.SlotHit || sink.ModelID != "model-a" {
		t.Fatalf("unexpected parsed metrics: %+v", sink)
	}

	// 2. Verify statm parser and LE32 frame counter.
	rssBytes, err := parseStatmRSSBytes("102400 2048 512 0 0 0 0\n", 4096)
	if err != nil || rssBytes != 2048*4096 {
		t.Fatalf("parseStatmRSSBytes = (%d, %v), want %d", rssBytes, err, 2048*4096)
	}
	blob5 := makeFakeLE32Opus(5)
	if got := CountLE32OpusFrames(blob5); got != 5 {
		t.Fatalf("CountLE32OpusFrames = %d, want 5", got)
	}

	// 3. Router records miss, cache hit, fallback audio_ms, RTF, and error.
	vvProv := &stubMetricProvider{
		name:    ProviderVoicevox,
		blob:    blob5, // 5 frames * 20ms = 100ms fallback when AudioMs == 0
		metrics: &SynthesisMetrics{LoadMs: 10, SynthMs: 50, SlotHitKnown: true, SlotHit: false},
	}
	ojtProv := &stubMetricProvider{name: ProviderOpenJTalk, err: errors.New("boom")}
	router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites(), WithRouterTelemetry(col)}, vvProv, ojtProv)

	if _, hit, err := router.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テスト"}); err != nil || hit {
		t.Fatalf("first synth hit=%v err=%v", hit, err)
	}
	if _, hit, err := router.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テスト"}); err != nil || !hit {
		t.Fatalf("second synth hit=%v err=%v", hit, err)
	}
	if _, _, err := router.Synthesize(ctx, SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: DefaultOpenJTalkVoiceID, Text: "エラー"}); err == nil {
		t.Fatal("expected error from failing openjtalk stub")
	}

	snap, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cw := snap.CurrentWindow
	if cw.Requests != 3 || cw.CacheHits != 1 || cw.Errors != 1 || cw.VVMLoads != 1 {
		t.Fatalf("unexpected current window counters: %+v", cw)
	}
	vvSum := cw.Providers[ProviderVoicevox]
	// PIPE-18: cache hits must NOT skew provider AudioMsSum/SynthMsSum/RTF downward.
	if vvSum.AudioMsSum != 100 || vvSum.SynthMsSum != 50 || vvSum.RTF != 0.5 {
		t.Fatalf("unexpected voicevox summary: %+v", vvSum)
	}
}

func TestTelemetryZeroWakeIdleSilentAndRollupRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	now := time.Unix(1750003200, 0).UTC()
	var childRSSProbes atomic.Int32

	// Stopped supervisors -> SampleOnce MUST never probe child /proc RSS or wake workers.
	vvSup := NewVoicevoxSupervisor(VoicevoxSupervisorConfig{BinaryPath: "/nonexistent/voicevox-go"}, logger)
	ojtSup := NewOpenJTalkSupervisor(OpenJTalkSupervisorConfig{BinaryPath: "/nonexistent/ojt-worker"}, logger)
	chibiSup := NewChibiSupervisor(ChibiSupervisorConfig{BinaryPath: "/nonexistent/chibi-worker"}, logger)
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store:            st,
		VoicevoxMetrics:  vvSup,
		OpenJTalkMetrics: ojtSup,
		ChibiMetrics:     chibiSup,
		Logger:           logger,
		Now:              func() time.Time { return now },
		ReadRSS: func(pid int) (float64, error) {
			if pid != 0 {
				childRSSProbes.Add(1)
			}
			return 48.0, nil
		},
	})

	col.SampleOnce(ctx)
	if got := childRSSProbes.Load(); got != 0 {
		t.Fatalf("expected ZERO child /proc RSS probes while stopped, got %d", got)
	}
	if vvSup.State() != StateStopped || ojtSup.State() != StateStopped || chibiSup.State() != StateStopped {
		t.Fatalf("expected all stopped supervisors to remain StateStopped after SampleOnce, got vv=%s ojt=%s chibi=%s",
			vvSup.State(), ojtSup.State(), chibiSup.State())
	}

	// Idle FlushWindow -> ZERO SQLite rows and ZERO slog output.
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected zero log output on idle FlushWindow, got %s", logBuf.String())
	}
	rows, err := st.QueryTelemetryRollup(ctx, now.Add(-24*time.Hour))
	if err != nil || len(rows) != 0 {
		t.Fatalf("expected zero DB rows on idle FlushWindow, got %+v err=%v", rows, err)
	}

	// Seed an expired 100-day-old row to verify 90-day pruning during active flush.
	if err := st.InsertTelemetryRollup(ctx, []store.TelemetryRollupRow{
		{WindowStart: now.Add(-100 * 24 * time.Hour).Unix(), WindowSeconds: 3600, Provider: ProviderOpenJTalk, Requests: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// Seed a 3-day-old row to verify last_24h vs last_7d aggregation split.
	if err := st.InsertTelemetryRollup(ctx, []store.TelemetryRollupRow{
		{WindowStart: now.Add(-3 * 24 * time.Hour).Unix(), WindowSeconds: 3600, Provider: ProviderChibi, Requests: 7, PeakActiveVCs: 2},
	}); err != nil {
		t.Fatal(err)
	}

	// Active window -> persists rollup, prunes >90d row, emits exactly 1 tts_telemetry_window log.
	col.ObserveActiveVCs(2)
	col.Record(ProviderVoicevox, false, nil, 120, &SynthesisMetrics{SynthMs: 80, AudioMs: 160, SlotHitKnown: true, SlotHit: false}, nil)
	now = now.Add(time.Hour)
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(logBuf.String(), "tts_telemetry_window"); lines != 1 {
		t.Fatalf("expected 1 tts_telemetry_window log line, got %d (%s)", lines, logBuf.String())
	}

	// 100-day-old row must be pruned.
	allRows, err := st.QueryTelemetryRollup(ctx, now.Add(-120*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(allRows) != 2 {
		t.Fatalf("expected 2 rows (3d + current) after pruning >90d row, got %+v", allRows)
	}

	resp, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Last24h.Requests != 1 || resp.Last7d.Requests != 8 {
		t.Fatalf("unexpected 24h/7d aggregates: 24h=%+v 7d=%+v", resp.Last24h, resp.Last7d)
	}
}

func TestTelemetryGuildDailyUsageAndTimeSeries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store: st,
		Now:   func() time.Time { return now },
	})

	col.ObserveGuildSessionJoined("g1")
	col.RecordForGuild("g1", ProviderVoicevox, false, nil, 100, &SynthesisMetrics{SynthMs: 40, AudioMs: 200}, nil)
	now = now.Add(2 * time.Minute)
	col.SampleOnce(ctx)
	col.ObserveGuildSessionLeft("g1")

	// Live view before flush includes both requests and credited VC seconds.
	liveUsage, err := col.GuildUsageSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(liveUsage) != 1 || liveUsage[0].GuildID != "g1" || liveUsage[0].Requests != 1 || liveUsage[0].ActiveVCSeconds != 120 {
		t.Fatalf("unexpected live guild usage: %+v", liveUsage)
	}

	now = now.Add(time.Hour)
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}

	// Persisted view after flush retains the daily counters and hourly timeseries bucket.
	persistedUsage, err := col.GuildUsageSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(persistedUsage) != 1 || persistedUsage[0].Requests != 1 || persistedUsage[0].ActiveVCSeconds != 120 {
		t.Fatalf("unexpected persisted guild usage: %+v", persistedUsage)
	}

	buckets, err := col.TimeSeries(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 || buckets[0].VoicevoxRequests != 1 || buckets[0].Requests != 1 {
		t.Fatalf("unexpected timeseries buckets: %+v", buckets)
	}
}

type failingTelemetryStore struct {
	store.TelemetryStore
	failRollup atomic.Bool
	failGuild  atomic.Bool
}

func (f *failingTelemetryStore) InsertTelemetryRollup(ctx context.Context, rows []store.TelemetryRollupRow) error {
	if f.failRollup.Load() {
		return errors.New("SQLITE_BUSY: simulated rollup write error")
	}
	return f.TelemetryStore.InsertTelemetryRollup(ctx, rows)
}

func (f *failingTelemetryStore) UpsertGuildUsageDaily(ctx context.Context, rows []store.GuildUsageDailyRow) error {
	if f.failGuild.Load() {
		return errors.New("SQLITE_BUSY: simulated guild daily write error")
	}
	return f.TelemetryStore.UpsertGuildUsageDaily(ctx, rows)
}

func TestTelemetrySubSecondVCCreditAndFlushFailurePreserve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rawStore, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rawStore.Close(ctx)
	st := &failingTelemetryStore{TelemetryStore: rawStore}

	now := time.Date(2026, 12, 23, 14, 37, 0, 0, time.UTC)
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store: st,
		Now:   func() time.Time { return now },
	})

	// PIPE-11: nextWindowBoundaryDelay aligns 14:37 UTC to 15:00 UTC (23m).
	if d := nextWindowBoundaryDelay(now, time.Hour); d != 23*time.Minute {
		t.Fatalf("nextWindowBoundaryDelay = %v, want 23m", d)
	}

	// PIPE-05: Repeated sub-second queries must NOT truncate VC seconds to zero.
	col.ObserveGuildSessionJoined("g-subsec")
	for i := 0; i < 10; i++ {
		now = now.Add(300 * time.Millisecond) // total 3.0s
		if _, err := col.GuildUsageSince(ctx, now.Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	usage, err := col.GuildUsageSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 1 || usage[0].ActiveVCSeconds != 3 {
		t.Fatalf("expected 3s credited across 10x300ms polls, got %+v", usage)
	}

	// PIPE-06: Transient SQLite write failure restores counters & guildPending for the next flush.
	col.RecordForGuild("g-subsec", ProviderVoicevox, false, nil, 100, &SynthesisMetrics{SynthMs: 60, AudioMs: 120}, nil)
	st.failRollup.Store(true)
	st.failGuild.Store(true)
	now = now.Add(time.Hour)
	if err := col.FlushWindow(ctx); err == nil {
		t.Fatal("expected FlushWindow error when SQLite write fails")
	}

	// Counters must still be intact in current window and guildPending.
	snap, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrentWindow.Requests != 1 {
		t.Fatalf("expected preserved request counter=1 after failed flush, got %+v", snap.CurrentWindow)
	}

	// Recovery flush succeeds and persists the preserved counters + guild usage.
	st.failRollup.Store(false)
	st.failGuild.Store(false)
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatalf("expected recovery FlushWindow to succeed, got %v", err)
	}
	rows, err := rawStore.QueryTelemetryRollup(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Requests != 1 {
		t.Fatalf("expected persisted rollup after retry, got %+v", rows)
	}
	persistedGuild, err := rawStore.QueryGuildUsageSince(ctx, now.Add(-24*time.Hour).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if len(persistedGuild) != 1 || persistedGuild[0].Requests != 1 || persistedGuild[0].ActiveVCSeconds < 3 {
		t.Fatalf("expected preserved guild usage after retry, got %+v", persistedGuild)
	}
}

func TestTelemetryWeightedP50DailyUnionAndSampleInFlightDedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	// PIPE-07: Weighted P50 prevents single-request outlier hour from dominating 7d P50.
	rows := []store.TelemetryRollupRow{
		{WindowStart: now.Add(-2 * time.Hour).Unix(), WindowSeconds: 3600, Provider: ProviderVoicevox, Requests: 1000, P50Ms: 80, P95Ms: 160},
		{WindowStart: now.Add(-1 * time.Hour).Unix(), WindowSeconds: 3600, Provider: ProviderVoicevox, Requests: 1, P50Ms: 4000, P95Ms: 4000},
	}
	agg := aggregateRollupRows(rows)
	if agg.P50Ms > 100 || agg.P50Ms < 80 {
		t.Fatalf("expected weighted P50 near ~84ms (not max 4000ms), got %d", agg.P50Ms)
	}
	if agg.P95Ms != 4000 {
		t.Fatalf("expected conservative max P95=4000, got %d", agg.P95Ms)
	}

	// PIPE-08: DailyActivitySince must union persisted today guilds + pending today guilds (A + B = 2, not max(1,1)=1).
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store: st,
		Now:   func() time.Time { return now },
	})
	col.RecordForGuild("guild-A", ProviderVoicevox, false, nil, 50, &SynthesisMetrics{SynthMs: 20, AudioMs: 100}, nil)
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	col.RecordForGuild("guild-B", ProviderVoicevox, false, nil, 50, &SynthesisMetrics{SynthMs: 20, AudioMs: 100}, nil)
	daily, err := col.DailyActivitySince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 || daily[0].ActiveGuilds != 2 || daily[0].Requests != 2 {
		t.Fatalf("expected ActiveGuilds=2 (union of guild-A & guild-B) and Requests=2, got %+v", daily)
	}

	// PIPE-12: SampleOnceBounded deduplicates concurrent in-flight probes.
	var probeCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	colSample := NewTelemetryCollector(TelemetryCollectorConfig{
		Now: func() time.Time { return now },
		ReadRSS: func(int) (float64, error) {
			if probeCalls.Add(1) == 1 {
				close(started)
				<-release
			}
			return 32.0, nil
		},
	})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		colSample.SampleOnceBounded(ctx, time.Minute, time.Second)
	}()
	<-started
	go func() {
		defer wg.Done()
		colSample.SampleOnceBounded(ctx, time.Minute, time.Second)
	}()
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated probe call, got %d", got)
	}
}

type failingPrewarmTelemetryStore struct {
	store.TelemetryStore
	failPrewarm atomic.Bool
}

func (f *failingPrewarmTelemetryStore) InsertPrewarmTelemetryRollup(ctx context.Context, rows []store.PrewarmTelemetryRollupRow) error {
	if f.failPrewarm.Load() {
		return errors.New("SQLITE_BUSY: simulated prewarm rollup write error")
	}
	return f.TelemetryStore.InsertPrewarmTelemetryRollup(ctx, rows)
}

func TestTelemetryPrewarmRollupSilentIdleAndErrorRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rawStore, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rawStore.Close(ctx)
	st := &failingPrewarmTelemetryStore{TelemetryStore: rawStore}

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var flushHookCalls, pruneHookCalls atomic.Int32
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store: st,
		Now:   func() time.Time { return now },
		OnFlush: func(context.Context) {
			flushHookCalls.Add(1)
		},
		OnDailyPrune: func(context.Context, time.Time) {
			pruneHookCalls.Add(1)
		},
	})

	// 1. Silent-when-idle: zero prewarm rows and zero OnFlush invocations when completely idle.
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if flushHookCalls.Load() != 0 || pruneHookCalls.Load() != 0 {
		t.Fatalf("expected zero flush/prune hooks while idle, got flush=%d prune=%d", flushHookCalls.Load(), pruneHookCalls.Load())
	}
	snapIdle, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snapIdle.CurrentWindow.Prewarm != nil || snapIdle.Last24h.Prewarm != nil || snapIdle.Last7d.Prewarm != nil {
		t.Fatalf("expected nil Prewarm summaries when idle, got cur=%+v 24h=%+v 7d=%+v", snapIdle.CurrentWindow.Prewarm, snapIdle.Last24h.Prewarm, snapIdle.Last7d.Prewarm)
	}

	// Seed an expired 100d row and a 3d historical row.
	if err := rawStore.InsertPrewarmTelemetryRollup(ctx, []store.PrewarmTelemetryRollupRow{
		{WindowStart: now.Add(-100 * 24 * time.Hour).Unix(), Source: PrewarmSourceTyping, Attempts: 5, Hits: 2},
		{WindowStart: now.Add(-3 * 24 * time.Hour).Unix(), Source: PrewarmSourceJoinPredict, Attempts: 10, Hits: 8},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Record live prewarm metrics and verify current_window summary.
	col.RecordPrewarmAttempt(PrewarmSourceTyping)
	col.RecordPrewarmAttempt(PrewarmSourceTyping)
	col.RecordPrewarmHit(PrewarmSourceTyping)
	col.RecordPrewarmSkippedGuard(PrewarmSourceTyping)
	col.RecordPrewarmSkippedCooldown(PrewarmSourceVCJoin)
	col.RecordPrewarmError(PrewarmSourceQueueNext)
	col.RecordPrewarmAttempt("unknown_source_ignored")

	snapLive, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pw := snapLive.CurrentWindow.Prewarm
	if pw == nil || pw.Attempts != 2 || pw.Hits != 1 || pw.HitRate != 0.5 || pw.SkippedGuard != 1 || pw.SkippedCooldown != 1 || pw.Errors != 1 {
		t.Fatalf("unexpected live current_window prewarm summary: %+v", pw)
	}

	// 3. Transient prewarm rollup write failure restores counters without losing data.
	st.failPrewarm.Store(true)
	now = now.Add(time.Hour)
	if err := col.FlushWindow(ctx); err == nil {
		t.Fatal("expected error when InsertPrewarmTelemetryRollup fails")
	}
	snapAfterErr, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snapAfterErr.CurrentWindow.Prewarm == nil || snapAfterErr.CurrentWindow.Prewarm.Attempts != 2 || snapAfterErr.CurrentWindow.Prewarm.Hits != 1 {
		t.Fatalf("expected restored prewarm counters after failed flush, got %+v", snapAfterErr.CurrentWindow.Prewarm)
	}

	// 4. Retry succeeds, prunes >90d row, invokes hooks, and reflects in 24h vs 7d summaries.
	st.failPrewarm.Store(false)
	if err := col.FlushWindow(ctx); err != nil {
		t.Fatalf("recovery FlushWindow failed: %v", err)
	}
	if flushHookCalls.Load() == 0 || pruneHookCalls.Load() == 0 {
		t.Fatalf("expected OnFlush and OnDailyPrune hooks to run, got flush=%d prune=%d", flushHookCalls.Load(), pruneHookCalls.Load())
	}

	rowsAll, err := rawStore.QueryPrewarmTelemetryRollup(ctx, now.Add(-120*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rowsAll {
		if r.WindowStart < now.Add(-90*24*time.Hour).Unix() {
			t.Fatalf("expected >90d prewarm rollup to be pruned, still present: %+v", r)
		}
	}

	snapPersisted, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snapPersisted.CurrentWindow.Prewarm != nil {
		t.Fatalf("expected empty current_window prewarm after flush, got %+v", snapPersisted.CurrentWindow.Prewarm)
	}
	if snapPersisted.Last24h.Prewarm == nil || snapPersisted.Last24h.Prewarm.Attempts != 2 || snapPersisted.Last24h.Prewarm.Hits != 1 {
		t.Fatalf("unexpected last_24h prewarm: %+v", snapPersisted.Last24h.Prewarm)
	}
	if snapPersisted.Last7d.Prewarm == nil || snapPersisted.Last7d.Prewarm.Attempts != 12 || snapPersisted.Last7d.Prewarm.Hits != 9 || snapPersisted.Last7d.Prewarm.HitRate != 0.75 {
		t.Fatalf("unexpected last_7d prewarm: %+v", snapPersisted.Last7d.Prewarm)
	}
}

type countingProcessMetrics struct {
	running atomic.Bool
	calls   atomic.Int32
}

func (m *countingProcessMetrics) IsRunning() bool {
	return m.running.Load()
}

func (m *countingProcessMetrics) RuntimeMetrics(_ context.Context, _ func(pid int) (float64, error)) ProcessRuntimeMetrics {
	m.calls.Add(1)
	if !m.running.Load() {
		return ProcessRuntimeMetrics{}
	}
	return ProcessRuntimeMetrics{Running: true, PID: 1234, RSSMB: 42.5}
}

// SPEC-02 & Telemetry non-guild delta: Verify TelemetryCollector.Run stays strictly event-driven
// (zero idle polling before activity and after returning idle) and DailyActivitySince includes
// non-guild livestream requests from nonGuildPending.
func TestTelemetryCollectorEventDrivenAndNonGuildDailyActivity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	var tel *TelemetryCollector
	synctest.Test(t, func(t *testing.T) {
		chibiSrc := &countingProcessMetrics{}
		tel = NewTelemetryCollector(TelemetryCollectorConfig{
			Store:          st,
			ChibiMetrics:   chibiSrc,
			Now:            func() time.Time { return now },
			RollupInterval: time.Hour,
			SampleInterval: 5 * time.Second,
		})
		runCtx, runCancel := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			tel.Run(runCtx)
		}()

		// 1. Sleep-Safe idle: before any activity, Run() must not poll RuntimeMetrics even across minutes.
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := chibiSrc.calls.Load(); got != 0 {
			t.Fatalf("expected 0 idle RuntimeMetrics polls before activity, got %d", got)
		}

		// 2. When Chibi worker is active and activity is recorded, Run() starts sampling and captures Chibi RSS.
		chibiSrc.running.Store(true)
		tel.RecordForGuild("", ProviderVoicevox, false, nil, 120, nil, makeDummyOpusLE32(12))
		tel.RecordErrorOnly("", ProviderVoicevox)

		time.Sleep(6 * time.Second)
		synctest.Wait()
		if chibiSrc.calls.Load() == 0 {
			t.Fatal("expected TelemetryCollector.Run to sample running ChibiMetrics after activity")
		}

		// 3. Once workers stop and a quiet tick elapses, the sample ticker stops (zero further polls while idle).
		chibiSrc.running.Store(false)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		afterIdle := chibiSrc.calls.Load()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := chibiSrc.calls.Load(); got != afterIdle {
			t.Fatalf("expected sample ticker to stop while idle, calls grew %d -> %d", afterIdle, got)
		}

		runCancel()
		synctest.Wait()
		select {
		case <-runDone:
		default:
			t.Fatal("TelemetryCollector.Run did not exit promptly on cancel")
		}
	})

	days, err := tel.DailyActivitySince(ctx, now.AddDate(0, 0, -7))
	if err != nil {
		t.Fatalf("DailyActivitySince: %v", err)
	}
	var totalReqs int64
	for _, d := range days {
		totalReqs += d.Requests
	}
	if totalReqs != 1 {
		t.Fatalf("expected DailyActivitySince to include non-guild livestream request delta (1), got %d (%+v)", totalReqs, days)
	}
}

func TestTelemetryGuildActivityOverviewAndSentenceSplitHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	var nowUnix atomic.Int64
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	nowUnix.Store(base.Unix())
	col := NewTelemetryCollector(TelemetryCollectorConfig{
		Store: st,
		Now:   func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() },
	})
	col.SetSentenceSplitHitsFunc(func() int64 { return 7 })

	// Persisted historical activity (3 days ago -> counted in 7d & 30d, not 24h).
	day3Ago := base.AddDate(0, 0, -3).Format("2006-01-02")
	if err := st.UpsertGuildUsageDaily(ctx, []store.GuildUsageDailyRow{
		{DayUTC: day3Ago, GuildID: "g-old", Requests: 5, ActiveVCSeconds: 120},
	}); err != nil {
		t.Fatalf("UpsertGuildUsageDaily: %v", err)
	}

	// Unflushed live pending activity for g-live today -> merged into 24h, 7d, and 30d totals.
	col.RecordForGuild("g-live", "openjtalk", false, nil, 20, nil, nil)
	col.ObserveGuildSessionJoined("g-live")
	nowUnix.Store(base.Add(45 * time.Second).Unix())
	col.ObserveGuildSessionLeft("g-live")

	ov, err := col.GuildActivityOverview(ctx, time.Unix(nowUnix.Load(), 0).UTC())
	if err != nil {
		t.Fatalf("GuildActivityOverview: %v", err)
	}
	if ov.ActiveGuilds24h != 1 || ov.ActiveGuilds7d != 2 || ov.Requests30d != 6 || ov.ActiveVCSeconds30 != 165 {
		t.Fatalf("unexpected GuildActivityOverview: %+v (want 24h=1, 7d=2, req30d=6, vcSec30d=165)", ov)
	}

	snap, err := col.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.Runtime.SentenceSplitHits != 7 {
		t.Fatalf("Snapshot.Runtime.SentenceSplitHits = %d, want 7", snap.Runtime.SentenceSplitHits)
	}
}
