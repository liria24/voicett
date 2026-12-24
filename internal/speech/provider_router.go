package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/store"
)

const (
	cacheWriteQueueSize  = 64
	synthFlightMaxBudget = 2 * time.Minute
)

type cacheWriteJob struct {
	entry store.AudioCacheEntry
	seq   uint64
}

type inFlightWrite struct {
	blob []byte
	seq  uint64
}

type synthFlight struct {
	ctx     context.Context
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	blob    []byte
	err     error
}

// Router dispatches SynthesisRequests to registered SpeechProviders backed by tts_cache.db.
type Router struct {
	providers       map[string]SpeechProvider
	store           store.AudioCacheStore
	maxCache        int64
	logger          *slog.Logger
	nowFn           func() time.Time
	telemetry       *TelemetryCollector
	rescaler        OpusRescaler
	rescaler48k     OpusRescaler48k
	syncCacheWrites bool

	flightsMu sync.Mutex
	flights   map[string]*synthFlight

	inFlightMu     sync.RWMutex
	inFlightWrites map[string]inFlightWrite
	writeSeq       uint64
	cacheWriteCh   chan cacheWriteJob
	closed         atomic.Bool
	shutdownOnce   sync.Once
	writeWG        sync.WaitGroup
}

// RouterOption customizes Router.
type RouterOption func(*Router)

// WithSyncCacheWrites persists newly synthesized Opus blobs synchronously on Synthesize
// instead of spawning a background writer goroutine (intended for temporary one-shot routers).
func WithSyncCacheWrites() RouterOption {
	return func(r *Router) {
		r.syncCacheWrites = true
	}
}

// WithRouterCacheLimit overrides the byte ceiling enforced on tts_cache.db.
func WithRouterCacheLimit(maxBytes int64) RouterOption {
	return func(r *Router) {
		if maxBytes > 0 {
			r.maxCache = maxBytes
		}
	}
}

// WithRouterClock overrides the clock used for cache timestamps.
func WithRouterClock(now func() time.Time) RouterOption {
	return func(r *Router) {
		if now != nil {
			r.nowFn = now
		}
	}
}

// WithRouterTelemetry attaches a lock-free TelemetryCollector to record synthesis metrics.
func WithRouterTelemetry(c *TelemetryCollector) RouterOption {
	return func(r *Router) {
		r.telemetry = c
	}
}

// WithRouterOpusRescaler enables cross-guild canonical vol100 cache sharing by rescaling
// cached 24 kHz mono (VOICEVOX/Chibi) and, when supported, 48 kHz mono (Open JTalk) Opus
// streams in-process (~1.5 ms) for guilds configured with VolumePercent != 100.
func WithRouterOpusRescaler(rescaler OpusRescaler) RouterOption {
	return func(r *Router) {
		r.rescaler = rescaler
		if r48, ok := rescaler.(OpusRescaler48k); ok {
			r.rescaler48k = r48
		}
	}
}

// WithRouterOpusRescaler48k attaches a 48 kHz mono Opus rescaler for Open JTalk canonical vol100 cache sharing.
func WithRouterOpusRescaler48k(rescaler OpusRescaler48k) RouterOption {
	return func(r *Router) {
		r.rescaler48k = rescaler
	}
}

// NewRouter creates a multi-provider Synthesizer router.
func NewRouter(st store.AudioCacheStore, logger *slog.Logger, opts []RouterOption, providers ...SpeechProvider) *Router {
	if logger == nil {
		logger = slog.Default()
	}
	r := &Router{
		providers: make(map[string]SpeechProvider, len(providers)),
		store:     st,
		maxCache:  DefaultTTSCacheMaxBytes,
		logger:    logger.With(slog.String("component", "speech-router")),
		nowFn:     time.Now,
		flights:   make(map[string]*synthFlight),
	}
	for _, p := range providers {
		if p != nil {
			r.providers[strings.ToLower(p.Name())] = p
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if !r.syncCacheWrites && r.store != nil {
		r.inFlightWrites = make(map[string]inFlightWrite)
		r.cacheWriteCh = make(chan cacheWriteJob, cacheWriteQueueSize)
		r.writeWG.Go(r.runCacheWriter)
	}
	return r
}

func (r *Router) runCacheWriter() {
	for job := range r.cacheWriteCh {
		wCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := r.store.PutAudioCache(wCtx, job.entry, r.maxCache); err != nil {
			r.logger.Warn("failed to write tts_cache.db", slog.Any("err", err))
		}
		cancel()

		r.inFlightMu.Lock()
		if cur, ok := r.inFlightWrites[job.entry.CacheKey]; ok && cur.seq == job.seq {
			delete(r.inFlightWrites, job.entry.CacheKey)
		}
		r.inFlightMu.Unlock()
	}
}

// Shutdown drains pending asynchronous tts_cache.db writes before store closure.
func (r *Router) Shutdown(ctx context.Context) {
	if r == nil {
		return
	}
	r.shutdownOnce.Do(func() {
		r.inFlightMu.Lock()
		r.closed.Store(true)
		if r.cacheWriteCh != nil {
			close(r.cacheWriteCh)
		}
		r.inFlightMu.Unlock()
	})
	done := make(chan struct{})
	go func() {
		r.writeWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (r *Router) supportsCanonicalVolume(provider string) bool {
	switch provider {
	case ProviderVoicevox, ProviderChibi:
		return r.rescaler != nil
	case ProviderOpenJTalk:
		return r.rescaler48k != nil
	default:
		return false
	}
}

func (r *Router) rescaleOpusForProvider(provider string, blob []byte, gainRatio float64) ([]byte, error) {
	switch provider {
	case ProviderVoicevox, ProviderChibi:
		if r.rescaler == nil {
			return nil, ErrOpusRescaleUnsupported
		}
		return r.rescaler.RescaleOpus24kMono(blob, gainRatio)
	case ProviderOpenJTalk:
		if r.rescaler48k == nil {
			return nil, ErrOpusRescaleUnsupported
		}
		return r.rescaler48k.RescaleOpus48kMono(blob, gainRatio)
	default:
		return nil, ErrOpusRescaleUnsupported
	}
}

// Synthesize resolves cache first (never waking voicevox-go on cache hit), coalesces concurrent
// identical misses across guilds via waiter-refcounted singleflight, shares canonical vol100
// entries across guilds via fast in-process Opus rescaling, and persists eligible results.
func (r *Router) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	norm := NormalizeRequest(req)
	if norm.Text == "" {
		return nil, false, errors.New("speech: empty synthesis text")
	}
	runeCount := utf8.RuneCountInString(norm.Text)
	if runeCount > HardMaxChunkRunes {
		return nil, false, fmt.Errorf("speech: chunk exceeds hard cap (%d runes)", HardMaxChunkRunes)
	}

	provider, ok := r.providers[norm.Provider]
	if !ok {
		return nil, false, fmt.Errorf("%w: %q", ErrUnknownProvider, norm.Provider)
	}

	// Only apply burst speed-boost to longer chunks so short high-reuse phrases (<= 20 runes)
	// always hit and populate the normal-speed cache during active multi-VC chat bursts.
	boosted := norm.SpeedBoostMultiplier > 1.0 && runeCount >= minBurstBoostRunes

	useCanonicalVol := r.supportsCanonicalVolume(norm.Provider)
	needsRescale := useCanonicalVol && norm.VolumePercent != DefaultVolumePercent

	lookupReq := norm
	if useCanonicalVol {
		lookupReq.VolumePercent = DefaultVolumePercent
	}

	cacheKey, textHash := CacheKeyV3(lookupReq)
	start := r.nowFn()
	now := start.UTC()
	guildID := TelemetryGuildIDFromContext(ctx)

	if cachedBlob, ok := r.lookupCache(ctx, cacheKey, now); ok {
		if !needsRescale {
			r.telemetry.RecordForGuild(guildID, norm.Provider, true, nil, r.nowFn().Sub(start).Milliseconds(), nil, cachedBlob)
			return cachedBlob, true, nil
		}
		if rescaled, err := r.rescaleOpusForProvider(norm.Provider, cachedBlob, float64(norm.VolumePercent)/float64(DefaultVolumePercent)); err == nil {
			r.telemetry.RecordForGuild(guildID, norm.Provider, true, nil, r.nowFn().Sub(start).Milliseconds(), nil, rescaled)
			return rescaled, true, nil
		} else if !errors.Is(err, ErrOpusRescaleUnsupported) {
			r.logger.Warn("failed to rescale cached opus blob; falling back to direct synthesis",
				slog.String("provider", norm.Provider),
				slog.Int("volume_percent", norm.VolumePercent),
				slog.Any("err", err),
			)
		}
		// Fallback when rescaler cannot handle the cached stream: disable canonical volume path for this call.
		useCanonicalVol = false
		needsRescale = false
		lookupReq = norm
		cacheKey, textHash = CacheKeyV3(norm)
		if exactBlob, exactOK := r.lookupCache(ctx, cacheKey, now); exactOK {
			r.telemetry.RecordForGuild(guildID, norm.Provider, true, nil, r.nowFn().Sub(start).Milliseconds(), nil, exactBlob)
			return exactBlob, true, nil
		}
	}

	var (
		synthReq     SynthesisRequest
		flightKey    string
		shouldCache  bool
		rescaleAfter bool
	)
	if boosted {
		synthReq = norm
		synthReq.SpeedScale = ClampSpeedScale(norm.SpeedScale * norm.SpeedBoostMultiplier)
		// Key includes effective speed & volume so boosted misses never collide with normal cache flights.
		flightKey = fmt.Sprintf("boost|%s|spd%.2f|vol%d", cacheKey, synthReq.SpeedScale, synthReq.VolumePercent)
		shouldCache = false
		rescaleAfter = false
	} else {
		synthReq = lookupReq
		flightKey = fmt.Sprintf("norm|%s|spd%.2f|vol%d", cacheKey, synthReq.SpeedScale, synthReq.VolumePercent)
		shouldCache = r.store != nil && runeCount <= maxCacheableChunkRunes
		rescaleAfter = needsRescale
	}

	opusBlob, coalescedHit, err := r.synthesizeCoalesced(ctx, guildID, flightKey, provider, synthReq, cacheKey, textHash, shouldCache, start, now)
	if err != nil {
		return nil, false, err
	}

	if rescaleAfter {
		rescaled, rErr := r.rescaleOpusForProvider(norm.Provider, opusBlob, float64(norm.VolumePercent)/float64(DefaultVolumePercent))
		if rErr == nil {
			return rescaled, coalescedHit, nil
		}
		if !errors.Is(rErr, ErrOpusRescaleUnsupported) {
			r.logger.Warn("failed to rescale synthesized opus blob; falling back to direct synthesis",
				slog.String("provider", norm.Provider),
				slog.Int("volume_percent", norm.VolumePercent),
				slog.Any("err", rErr),
			)
		}
		directStart := r.nowFn()
		var sink *SynthesisMetrics
		directCtx := ctx
		if r.telemetry != nil {
			sink = &SynthesisMetrics{}
			directCtx = withMetricsSink(ctx, sink)
		}
		directBlob, dErr := provider.SynthesizeRaw(directCtx, norm)
		r.telemetry.RecordForGuild(guildID, norm.Provider, false, dErr, r.nowFn().Sub(directStart).Milliseconds(), sink, directBlob)
		if dErr != nil {
			return nil, false, dErr
		}
		return directBlob, false, nil
	}

	return opusBlob, coalescedHit, nil
}

func (r *Router) lookupCache(ctx context.Context, cacheKey string, now time.Time) ([]byte, bool) {
	if r.cacheWriteCh != nil {
		r.inFlightMu.RLock()
		pending, ok := r.inFlightWrites[cacheKey]
		r.inFlightMu.RUnlock()
		if ok && len(pending.blob) > 0 {
			return pending.blob, true
		}
	}
	if r.store != nil {
		if hit, err := r.store.GetAudioCache(ctx, cacheKey, now); err == nil && hit != nil && len(hit.OpusBlob) > 0 {
			return hit.OpusBlob, true
		}
	}
	return nil, false
}

func (r *Router) synthesizeCoalesced(
	ctx context.Context,
	guildID string,
	flightKey string,
	provider SpeechProvider,
	synthReq SynthesisRequest,
	cacheKey string,
	textHash string,
	shouldCache bool,
	start time.Time,
	now time.Time,
) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	r.flightsMu.Lock()
	f, joined := r.flights[flightKey]
	if joined {
		f.waiters++
	} else {
		fCtx, fCancel := context.WithTimeout(context.Background(), synthFlightMaxBudget)
		f = &synthFlight{
			ctx:     fCtx,
			cancel:  fCancel,
			waiters: 1,
			done:    make(chan struct{}),
		}
		r.flights[flightKey] = f
		go r.runSynthFlight(guildID, flightKey, f, provider, synthReq, cacheKey, textHash, shouldCache, start, now)
	}
	r.flightsMu.Unlock()

	select {
	case <-f.done:
		r.releaseFlightWaiter(flightKey, f)
		if f.err != nil {
			if joined {
				r.telemetry.RecordForGuild(guildID, synthReq.Provider, false, f.err, r.nowFn().Sub(start).Milliseconds(), nil, nil)
			}
			return nil, false, f.err
		}
		if joined {
			// Followers reuse the leader's inference without double-counting SynthMsSum or VVMLoads.
			r.telemetry.RecordForGuild(guildID, synthReq.Provider, true, nil, r.nowFn().Sub(start).Milliseconds(), nil, f.blob)
			return f.blob, true, nil
		}
		return f.blob, false, nil
	case <-ctx.Done():
		r.releaseFlightWaiter(flightKey, f)
		return nil, false, ctx.Err()
	}
}

func (r *Router) releaseFlightWaiter(flightKey string, f *synthFlight) {
	var cancel context.CancelFunc
	r.flightsMu.Lock()
	f.waiters--
	if f.waiters == 0 && r.flights[flightKey] == f {
		delete(r.flights, flightKey)
		cancel = f.cancel
	}
	r.flightsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Router) runSynthFlight(
	guildID string,
	flightKey string,
	f *synthFlight,
	provider SpeechProvider,
	synthReq SynthesisRequest,
	cacheKey string,
	textHash string,
	shouldCache bool,
	start time.Time,
	now time.Time,
) {
	defer f.cancel()

	var sink *SynthesisMetrics
	synthCtx := f.ctx
	if r.telemetry != nil {
		sink = &SynthesisMetrics{}
		synthCtx = withMetricsSink(f.ctx, sink)
	}
	opusBlob, err := provider.SynthesizeRaw(synthCtx, synthReq)
	r.telemetry.RecordForGuild(guildID, synthReq.Provider, false, err, r.nowFn().Sub(start).Milliseconds(), sink, opusBlob)
	if err == nil && shouldCache && len(opusBlob) > 0 && len(opusBlob) <= maxCacheableOpusBytes {
		r.enqueueCacheWrite(f.ctx, synthReq, cacheKey, textHash, opusBlob, now)
	}

	f.blob = opusBlob
	f.err = err

	r.flightsMu.Lock()
	if r.flights[flightKey] == f {
		delete(r.flights, flightKey)
	}
	r.flightsMu.Unlock()

	close(f.done)
}

func (r *Router) enqueueCacheWrite(
	ctx context.Context,
	norm SynthesisRequest,
	cacheKey string,
	textHash string,
	opusBlob []byte,
	now time.Time,
) {
	entry := store.AudioCacheEntry{
		CacheKey:       cacheKey,
		Provider:       norm.Provider,
		VoiceID:        norm.VoiceID,
		StyleID:        norm.StyleID,
		SpeedScale:     norm.SpeedScale,
		TextHash:       textHash,
		OpusBlob:       opusBlob,
		ByteSize:       int64(len(opusBlob)),
		LastAccessedAt: now,
		CreatedAt:      now,
		ScoreUpdatedAt: now,
	}
	if r.syncCacheWrites || r.cacheWriteCh == nil {
		if err := r.store.PutAudioCache(ctx, entry, r.maxCache); err != nil {
			r.logger.Warn("failed to write tts_cache.db", slog.Any("err", err))
		}
		return
	}
	r.inFlightMu.Lock()
	if !r.closed.Load() {
		r.writeSeq++
		seq := r.writeSeq
		select {
		case r.cacheWriteCh <- cacheWriteJob{entry: entry, seq: seq}:
			r.inFlightWrites[cacheKey] = inFlightWrite{blob: opusBlob, seq: seq}
		default:
			r.logger.Debug("dropping async tts cache write: queue full", slog.String("cache_key", cacheKey[:min(len(cacheKey), 12)]))
		}
	}
	r.inFlightMu.Unlock()
}
