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
	cacheWriteQueueSize         = 256
	cacheWriteBatchMax          = 16
	synthFlightMaxBudget        = 2 * time.Minute
	fallbackDirectTimeout       = 60 * time.Second
	slowStreamTTFBThresholdMs   = 2500
	slowStreamRTFThreshold      = 0.85
	slowStreamMinAudioForRTFMs  = 1000
	slowBufferedWallThresholdMs = 4000
)

type cacheWriteJob struct {
	entry store.AudioCacheEntry
	seq   uint64
}

type inFlightWrite struct {
	blob []byte
	seq  uint64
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
	streamRescaler  StreamingOpusRescaler
	syncCacheWrites bool

	flightsMu sync.Mutex
	flights   map[string]*streamFlight

	inFlightMu        sync.RWMutex
	inFlightWrites    map[string]inFlightWrite
	writeSeq          uint64
	cacheWriteCh      chan cacheWriteJob
	closed            atomic.Bool
	shutdownOnce      sync.Once
	writeWG           sync.WaitGroup
	sentenceSplitHits atomic.Int64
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
// cached 24 kHz mono (VOICEVOX/Chibi) and 48 kHz mono (Open JTalk) Opus streams in-process
// (~1.5 ms) for guilds configured with VolumePercent != 100.
func WithRouterOpusRescaler(rescaler OpusRescaler) RouterOption {
	return func(r *Router) {
		r.rescaler = rescaler
		if sr, ok := rescaler.(StreamingOpusRescaler); ok {
			r.streamRescaler = sr
		}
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
		flights:   make(map[string]*streamFlight),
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
	batchStore, hasBatch := r.store.(store.AudioCacheBatchStore)
	jobs := make([]cacheWriteJob, 0, cacheWriteBatchMax)
	entries := make([]store.AudioCacheEntry, 0, cacheWriteBatchMax)
	for first := range r.cacheWriteCh {
		jobs = append(jobs[:0], first)
		if hasBatch {
			// Opportunistically drain already-queued writes without blocking
			// so single small-scale writes incur zero batching delay.
		drain:
			for len(jobs) < cacheWriteBatchMax {
				select {
				case next, ok := <-r.cacheWriteCh:
					if !ok {
						break drain
					}
					jobs = append(jobs, next)
				default:
					break drain
				}
			}
		}

		wCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if len(jobs) == 1 || !hasBatch {
			if err := r.store.PutAudioCache(wCtx, jobs[0].entry, r.maxCache); err != nil {
				r.logger.Warn("failed to write tts_cache.db", slog.Any("err", err))
			}
		} else {
			entries = entries[:0]
			for i := range jobs {
				entries = append(entries, jobs[i].entry)
			}
			if err := batchStore.PutAudioCacheBatch(wCtx, entries, r.maxCache); err != nil {
				r.logger.Warn("failed to batch write tts_cache.db", slog.Int("batch_size", len(entries)), slog.Any("err", err))
			}
		}
		cancel()

		r.inFlightMu.Lock()
		for i := range jobs {
			if cur, ok := r.inFlightWrites[jobs[i].entry.CacheKey]; ok && cur.seq == jobs[i].seq {
				delete(r.inFlightWrites, jobs[i].entry.CacheKey)
			}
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

func providerOpusSampleRate(provider string) (int, bool) {
	switch provider {
	case ProviderVoicevox, ProviderChibi:
		return chibiOpusSampleRate, true
	case ProviderOpenJTalk:
		return ExpectedSampleRate, true
	default:
		return 0, false
	}
}

func (r *Router) supportsCanonicalVolume(provider string) bool {
	_, ok := providerOpusSampleRate(provider)
	return ok && r.rescaler != nil
}

func (r *Router) supportsStreamingCanonicalVolume(provider string) bool {
	_, ok := providerOpusSampleRate(provider)
	return ok && r.streamRescaler != nil
}

func (r *Router) newStreamRescalerForProvider(provider string, gainRatio float64) (OpusFrameRescaler, error) {
	sr, ok := providerOpusSampleRate(provider)
	if !ok || r.streamRescaler == nil {
		return nil, ErrOpusRescaleUnsupported
	}
	return r.streamRescaler.NewFrameRescalerMono(sr, gainRatio)
}

func (r *Router) rescaleOpusForProvider(provider string, blob []byte, gainRatio float64) ([]byte, error) {
	sr, ok := providerOpusSampleRate(provider)
	if !ok || r.rescaler == nil {
		return nil, ErrOpusRescaleUnsupported
	}
	return r.rescaler.RescaleOpusMono(blob, sr, gainRatio)
}

type resolvedRoute struct {
	norm         SynthesisRequest
	runeCount    int
	provider     SpeechProvider
	isStreamProv bool
	guildID      string
	start        time.Time
	now          time.Time

	synthReq      SynthesisRequest
	flightKey     string
	cacheKey      string
	textHash      string
	useStream     bool
	boosted       bool
	shouldCache   bool
	rescaleAfter  bool
	frameRescaler OpusFrameRescaler
}

type routeDecision struct {
	hit         bool
	cachedBlob  []byte
	hitRescaler OpusFrameRescaler
	route       resolvedRoute
}

type routeInput struct {
	norm             SynthesisRequest
	lookupReq        SynthesisRequest
	cacheKey         string
	textHash         string
	runeCount        int
	provider         SpeechProvider
	isStreamProv     bool
	guildID          string
	start            time.Time
	now              time.Time
	forStreaming     bool
	boosted          bool
	needsRescale     bool
	useStreamRescale bool
	gainRatio        float64
}

func (r *Router) resolveCacheOrRoute(ctx context.Context, req SynthesisRequest, forStreaming bool) (routeDecision, error) {
	norm := NormalizeRequest(req)
	if norm.Text == "" {
		return routeDecision{}, errors.New("speech: empty synthesis text")
	}
	runeCount := utf8.RuneCountInString(norm.Text)
	if runeCount > HardMaxChunkRunes {
		return routeDecision{}, fmt.Errorf("speech: chunk exceeds hard cap (%d runes)", HardMaxChunkRunes)
	}

	provider, ok := r.providers[norm.Provider]
	if !ok {
		return routeDecision{}, fmt.Errorf("%w: %q", ErrUnknownProvider, norm.Provider)
	}
	_, isStreamProv := provider.(StreamingSpeechProvider)

	// Only apply burst speed-boost to longer chunks so short high-reuse phrases (<= 20 runes)
	// always hit and populate the normal-speed cache during active multi-VC chat bursts.
	boosted := norm.SpeedBoostMultiplier > 1.0 && runeCount >= minBurstBoostRunes

	useStreamRescale := forStreaming && !norm.PreferBuffered && r.supportsStreamingCanonicalVolume(norm.Provider)
	useCanonicalVol := useStreamRescale || r.supportsCanonicalVolume(norm.Provider)
	needsRescale := useCanonicalVol && norm.VolumePercent != DefaultVolumePercent
	gainRatio := float64(norm.VolumePercent) / float64(DefaultVolumePercent)

	lookupReq := norm
	if useCanonicalVol {
		lookupReq.VolumePercent = DefaultVolumePercent
	}
	cacheKey, textHash := CacheKeyV3(lookupReq)
	start := r.nowFn()
	in := routeInput{
		norm:             norm,
		lookupReq:        lookupReq,
		cacheKey:         cacheKey,
		textHash:         textHash,
		runeCount:        runeCount,
		provider:         provider,
		isStreamProv:     isStreamProv,
		guildID:          TelemetryGuildIDFromContext(ctx),
		start:            start,
		now:              start.UTC(),
		forStreaming:     forStreaming,
		boosted:          boosted,
		needsRescale:     needsRescale,
		useStreamRescale: useStreamRescale,
		gainRatio:        gainRatio,
	}

	if dec, fallbackToExact, hit := r.lookupRescaledCache(ctx, &in); hit {
		return dec, nil
	} else if fallbackToExact {
		in.useStreamRescale = false
		in.needsRescale = false
		in.lookupReq = in.norm
		in.cacheKey, in.textHash = CacheKeyV3(in.norm)
	}

	return r.buildMissRoute(ctx, &in), nil
}

func (r *Router) lookupRescaledCache(ctx context.Context, in *routeInput) (routeDecision, bool, bool) {
	cachedBlob, ok := r.lookupCache(ctx, in.cacheKey, in.now)
	if !ok {
		return routeDecision{}, false, false
	}
	if !in.needsRescale {
		r.telemetry.RecordForGuild(in.guildID, in.norm.Provider, true, nil, r.nowFn().Sub(in.start).Milliseconds(), nil, cachedBlob)
		return routeDecision{hit: true, cachedBlob: cachedBlob, route: resolvedRoute{start: in.start}}, false, true
	}

	// Prefer upfront batch rescale (~1-1.5ms for cached <=32 KiB blobs) so corrupt/truncated
	// cached entries fail immediately and fall back cleanly to exact cache or direct synthesis
	// without pinning C codec handles across playback.
	if rescaled, err := r.rescaleOpusForProvider(in.norm.Provider, cachedBlob, in.gainRatio); err == nil {
		r.telemetry.RecordForGuild(in.guildID, in.norm.Provider, true, nil, r.nowFn().Sub(in.start).Milliseconds(), nil, rescaled)
		return routeDecision{hit: true, cachedBlob: rescaled, route: resolvedRoute{start: in.start}}, false, true
	} else if !errors.Is(err, ErrOpusRescaleUnsupported) {
		r.logger.Warn("failed to rescale cached opus blob; falling back to direct synthesis",
			slog.String("provider", in.norm.Provider),
			slog.Int("volume_percent", in.norm.VolumePercent),
			slog.Any("err", err),
		)
	} else if in.useStreamRescale {
		// Streaming-only rescaler (no batch rescaler registered): validate LE32 framing first.
		if err := validateLE32OpusStream(cachedBlob); err == nil {
			if fr, fErr := r.newStreamRescalerForProvider(in.norm.Provider, in.gainRatio); fErr == nil {
				r.telemetry.RecordForGuild(in.guildID, in.norm.Provider, true, nil, r.nowFn().Sub(in.start).Milliseconds(), nil, cachedBlob)
				return routeDecision{
					hit:         true,
					cachedBlob:  cachedBlob,
					hitRescaler: fr,
					route:       resolvedRoute{start: in.start, guildID: in.guildID, norm: in.norm},
				}, false, true
			} else if !errors.Is(fErr, ErrOpusRescaleUnsupported) {
				r.logger.Warn("failed to initialize streaming opus rescaler on cache hit; falling back",
					slog.String("provider", in.norm.Provider),
					slog.Int("volume_percent", in.norm.VolumePercent),
					slog.Any("err", fErr),
				)
			}
		}
	}

	// Fallback when rescaler cannot handle the cached stream: disable canonical volume path for this call.
	exactKey, _ := CacheKeyV3(in.norm)
	if exactBlob, exactOK := r.lookupCache(ctx, exactKey, in.now); exactOK {
		r.telemetry.RecordForGuild(in.guildID, in.norm.Provider, true, nil, r.nowFn().Sub(in.start).Milliseconds(), nil, exactBlob)
		return routeDecision{hit: true, cachedBlob: exactBlob, route: resolvedRoute{start: in.start}}, false, true
	}
	return routeDecision{}, true, false
}

func (r *Router) buildMissRoute(ctx context.Context, in *routeInput) routeDecision {
	// For live streaming providers (e.g. VOICEVOX) with streaming frame-level rescaling available,
	// synthesize canonical vol100 on misses so every volume shares one synthesis flight and one
	// vol100 cache entry with ~0ms extra TTFB. Non-streaming providers (Chibi/Open JTalk) and
	// PreferBuffered single-pass routes keep rescaledFlightStream so they retain
	// rescaleOrFallbackDirect without pinning C codec state.
	useStream := in.isStreamProv && !in.norm.PreferBuffered
	var frameRescaler OpusFrameRescaler
	directVolStream := false
	if in.forStreaming && !in.boosted && in.needsRescale && useStream {
		if in.useStreamRescale {
			fr, err := r.newStreamRescalerForProvider(in.norm.Provider, in.gainRatio)
			if err == nil {
				frameRescaler = fr
			} else {
				if !errors.Is(err, ErrOpusRescaleUnsupported) {
					r.logger.Warn("failed to initialize streaming opus rescaler; falling back to direct volume streaming",
						slog.String("provider", in.norm.Provider),
						slog.Int("volume_percent", in.norm.VolumePercent),
						slog.Any("err", err),
					)
				}
				directVolStream = true
			}
		} else {
			directVolStream = true
		}
	}

	exactCacheKey := in.cacheKey
	exactTextHash := in.textHash
	if directVolStream {
		exactCacheKey, exactTextHash = CacheKeyV3(in.norm)
		if exactBlob, exactOK := r.lookupCache(ctx, exactCacheKey, in.now); exactOK {
			r.telemetry.RecordForGuild(in.guildID, in.norm.Provider, true, nil, r.nowFn().Sub(in.start).Milliseconds(), nil, exactBlob)
			return routeDecision{hit: true, cachedBlob: exactBlob, route: resolvedRoute{start: in.start}}
		}
	}

	// Separate >20-rune streaming vs single-pass buffered singleflight keys so a long Discord
	// stream=true request never stalls behind a PreferBuffered (stream=false) single-pass flight
	// on the same text, while short <=20-rune phrases still coalesce across modes (H2).
	flightModeTag := ""
	if in.isStreamProv && in.runeCount >= minBurstBoostRunes {
		if useStream {
			flightModeTag = "|stream"
		} else {
			flightModeTag = "|buf"
		}
	}

	route := resolvedRoute{
		norm:          in.norm,
		runeCount:     in.runeCount,
		provider:      in.provider,
		isStreamProv:  in.isStreamProv,
		useStream:     useStream,
		boosted:       in.boosted,
		guildID:       in.guildID,
		start:         in.start,
		now:           in.now,
		cacheKey:      in.cacheKey,
		textHash:      in.textHash,
		frameRescaler: frameRescaler,
	}
	switch {
	case in.boosted:
		route.synthReq = in.norm
		route.synthReq.SpeedScale = ClampSpeedScale(in.norm.SpeedScale * in.norm.SpeedBoostMultiplier)
		// Key includes effective speed & volume so boosted misses never collide with normal cache flights.
		route.flightKey = fmt.Sprintf("boost|%s|spd%.2f|vol%d%s", in.cacheKey, route.synthReq.SpeedScale, route.synthReq.VolumePercent, flightModeTag)
		route.shouldCache = false
		route.rescaleAfter = false
	case directVolStream:
		route.synthReq = in.norm
		route.cacheKey = exactCacheKey
		route.textHash = exactTextHash
		route.flightKey = fmt.Sprintf("direct|%s|spd%.2f|vol%d%s", exactCacheKey, route.synthReq.SpeedScale, route.synthReq.VolumePercent, flightModeTag)
		route.shouldCache = r.store != nil && in.runeCount <= maxCacheableChunkRunes
		route.rescaleAfter = false
	default:
		route.synthReq = in.lookupReq
		route.flightKey = fmt.Sprintf("norm|%s|spd%.2f|vol%d%s", in.cacheKey, route.synthReq.SpeedScale, route.synthReq.VolumePercent, flightModeTag)
		route.shouldCache = r.store != nil && in.runeCount <= maxCacheableChunkRunes
		route.rescaleAfter = in.needsRescale && frameRescaler == nil
	}
	return routeDecision{route: route}
}

// SentenceSplitHits returns the cumulative count of multi-sentence buffered syntheses that
// reused >= 1 confirmed L1 cached sentence via prosody-safe terminal splitting (H6).
func (r *Router) SentenceSplitHits() int64 {
	if r == nil {
		return 0
	}
	return r.sentenceSplitHits.Load()
}

// AudioCacheEvictions returns cumulative L1 audio cache evictions reported by the backing store (C8).
func (r *Router) AudioCacheEvictions() int64 {
	if r == nil || r.store == nil {
		return 0
	}
	if hs, ok := r.store.(store.AudioCacheKeyHintStore); ok {
		return hs.AudioCacheEvictions()
	}
	return 0
}

// Synthesize resolves cache first (never waking voicevox-go on cache hit), coalesces concurrent
// identical misses across guilds via waiter-refcounted singleflight, shares canonical vol100
// entries across guilds via fast in-process Opus rescaling, and persists eligible results.
func (r *Router) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	dec, err := r.resolveCacheOrRoute(ctx, req, false)
	if err != nil {
		return nil, false, err
	}
	if dec.hit {
		return dec.cachedBlob, true, nil
	}
	if dec.route.norm.PreferBuffered && !dec.route.boosted {
		if blob, allHits, handled, sErr := r.trySentenceSplitL1Synthesize(ctx, dec.route); sErr != nil {
			if ctx.Err() != nil {
				return nil, false, sErr
			}
			r.logger.Warn("sentence-split L1 synthesis failed; falling back to single-pass synthesis",
				slog.String("provider", dec.route.norm.Provider),
			)
		} else if handled {
			return blob, allHits, nil
		}
	}
	return r.synthesizeBufferedRoute(ctx, dec.route)
}

// SynthesizeStream resolves cache first (returning an immediately ready OpusStream without waking
// sleeping workers) and streams progressive Opus frames directly from StreamingSpeechProviders
// while coalescing concurrent identical misses across guilds.
func (r *Router) SynthesizeStream(ctx context.Context, req SynthesisRequest) (OpusStream, bool, error) {
	dec, err := r.resolveCacheOrRoute(ctx, req, true)
	if err != nil {
		return nil, false, err
	}
	if dec.hit {
		ready := newReadyOpusStream(dec.cachedBlob, dec.route.start)
		if dec.hitRescaler != nil {
			// Cache hit request was already counted by resolveCacheOrRoute; only record the rescale error.
			onErr := func(_ error) {
				r.telemetry.RecordErrorOnly(dec.route.guildID, dec.route.norm.Provider)
			}
			return newStreamingRescaleStream(ctx, ready, dec.hitRescaler, nil, onErr), true, nil
		}
		return ready, true, nil
	}

	route := dec.route
	if route.norm.PreferBuffered && !route.boosted {
		if blob, allHits, handled, sErr := r.trySentenceSplitL1Synthesize(ctx, route); sErr != nil {
			if ctx.Err() != nil {
				if route.frameRescaler != nil {
					route.frameRescaler.Close()
				}
				return nil, false, sErr
			}
			r.logger.Warn("sentence-split L1 stream synthesis failed; falling back to single-pass synthesis",
				slog.String("provider", route.norm.Provider),
			)
		} else if handled {
			if route.frameRescaler != nil {
				route.frameRescaler.Close()
			}
			return newReadyOpusStream(blob, route.start), allHits, nil
		}
	}
	f, joined, err := r.acquireStreamFlight(ctx, route)
	if err != nil {
		if route.frameRescaler != nil {
			route.frameRescaler.Close()
		}
		return nil, false, err
	}
	if route.rescaleAfter {
		return newRescaledFlightStream(r, ctx, route, f, joined), joined, nil
	}
	var follower *followerTelemetry
	if joined {
		follower = newFollowerTelemetry(r, f, route.guildID, route.synthReq.Provider, route.start)
	}
	if route.frameRescaler != nil {
		// Pass nil ctx and nil follower telemetry to inner flightStreamReader so streamingRescaleStream
		// owns both the single context.AfterFunc and follower outcome reporting without downcasting.
		// Leader flight already counts the logical request in runStreamFlight, so leader rescale failures
		// increment only the error counter without double-counting requests.
		rd := newFlightStreamReader(r, nil, route.flightKey, f, nil)
		onLeaderErr := func(_ error) {
			r.telemetry.RecordErrorOnly(route.guildID, route.synthReq.Provider)
		}
		return newStreamingRescaleStream(ctx, rd, route.frameRescaler, follower, onLeaderErr), joined, nil
	}
	return newFlightStreamReader(r, ctx, route.flightKey, f, follower), joined, nil
}

func (r *Router) hasKnownSegmentL1(cacheKey string) bool {
	if cacheKey == "" {
		return false
	}
	if r.cacheWriteCh != nil {
		r.inFlightMu.RLock()
		pending, ok := r.inFlightWrites[cacheKey]
		r.inFlightMu.RUnlock()
		if ok && len(pending.blob) > 0 {
			return true
		}
	}
	if r.store != nil {
		if hs, ok := r.store.(store.AudioCacheKeyHintStore); ok {
			return hs.HasKnownCacheKey(cacheKey)
		}
	}
	return false
}

// trySentenceSplitL1Synthesize implements H6: splits strictly on sentence-terminal boundaries ONLY
// when at least one segment is already a confirmed L1 cache hit (checked via zero-I/O O(1) prefix
// hints and verified against L1 before synthesizing any missed segments), synthesizing missed
// segments independently (warming L1) and joining canonical Opus blobs with 12 DTX silence frames.
func (r *Router) trySentenceSplitL1Synthesize(ctx context.Context, route resolvedRoute) ([]byte, bool, bool, error) {
	if r.store == nil {
		return nil, false, false, nil
	}
	segments := SplitSentenceTerminal(route.norm.Text)
	if len(segments) < 2 {
		return nil, false, false, nil
	}

	type segSpec struct {
		req      SynthesisRequest
		cacheKey string
	}
	specs := make([]segSpec, len(segments))
	hitHints := 0
	for i, segText := range segments {
		segReq := route.synthReq
		segReq.Text = segText
		segReq.PreferBuffered = true
		segReq.SpeedBoostMultiplier = 1.0
		segReq = NormalizeRequest(segReq)
		segKey, _ := CacheKeyV3(segReq)
		specs[i] = segSpec{req: segReq, cacheKey: segKey}
		if r.hasKnownSegmentL1(segKey) {
			hitHints++
		}
	}
	// Strict H6 invariant: never split when 0 segments are confirmed in L1.
	if hitHints == 0 {
		return nil, false, false, nil
	}

	// Pass 1: resolve all L1 hits upfront before synthesizing any missed segment so false-positive
	// prefix hints or concurrent evictions fall back to single-pass synthesis with zero wasted work.
	blobs := make([][]byte, len(specs))
	realHits := 0
	for i, spec := range specs {
		if cachedBlob, ok := r.lookupCache(ctx, spec.cacheKey, route.now); ok {
			blobs[i] = cachedBlob
			realHits++
		}
	}
	if realHits == 0 {
		return nil, false, false, nil
	}

	allHits := realHits == len(specs)
	recordedSubTelemetry := false
	for i, spec := range specs {
		if len(blobs[i]) > 0 {
			continue
		}
		segDec, err := r.resolveCacheOrRoute(ctx, spec.req, false)
		if err != nil {
			return nil, false, false, err
		}
		if segDec.hit {
			recordedSubTelemetry = true
			blobs[i] = segDec.cachedBlob
			continue
		}
		segBlob, coalescedHit, err := r.synthesizeBufferedRoute(ctx, segDec.route)
		if err != nil {
			return nil, false, false, err
		}
		recordedSubTelemetry = true
		if !coalescedHit {
			allHits = false
		}
		blobs[i] = segBlob
	}

	joined, err := JoinLE32OpusWithSilence(blobs, sentenceSplitSilenceFrames)
	if err != nil {
		return nil, false, false, err
	}
	r.sentenceSplitHits.Add(1)
	outBlob := joined
	outHit := allHits
	if route.rescaleAfter {
		rescaled, hit, rErr := r.rescaleOrFallbackDirect(ctx, route, joined, allHits)
		if rErr != nil {
			return nil, false, false, rErr
		}
		outBlob = rescaled
		outHit = hit
	}
	if outHit && !recordedSubTelemetry {
		// Record a single logical cache hit for the full joined utterance when every segment hit L1
		// directly and no sub-segment route already recorded telemetry.
		r.telemetry.RecordForGuild(route.guildID, route.norm.Provider, true, nil, r.nowFn().Sub(route.start).Milliseconds(), nil, outBlob)
	}
	return outBlob, outHit, true, nil
}

func (r *Router) synthesizeBufferedRoute(ctx context.Context, route resolvedRoute) ([]byte, bool, error) {
	opusBlob, coalescedHit, err := r.synthesizeCoalesced(ctx, route)
	if err != nil {
		return nil, false, err
	}
	if route.rescaleAfter {
		return r.rescaleOrFallbackDirect(ctx, route, opusBlob, coalescedHit)
	}
	return opusBlob, coalescedHit, nil
}

func (r *Router) rescaleOrFallbackDirect(ctx context.Context, route resolvedRoute, opusBlob []byte, coalescedHit bool) ([]byte, bool, error) {
	rescaled, rErr := r.rescaleOpusForProvider(route.norm.Provider, opusBlob, float64(route.norm.VolumePercent)/float64(DefaultVolumePercent))
	if rErr == nil {
		return rescaled, coalescedHit, nil
	}
	if !errors.Is(rErr, ErrOpusRescaleUnsupported) {
		r.logger.Warn("failed to rescale synthesized opus blob; falling back to direct synthesis",
			slog.String("provider", route.norm.Provider),
			slog.Int("volume_percent", route.norm.VolumePercent),
			slog.Any("err", rErr),
		)
	}
	directStart := r.nowFn()
	var sink *SynthesisMetrics
	directCtx, directCancel := withDefaultTimeout(ctx, fallbackDirectTimeout)
	defer directCancel()
	if r.telemetry != nil {
		sink = &SynthesisMetrics{}
		directCtx = withMetricsSink(directCtx, sink)
	}
	directBlob, dErr := route.provider.SynthesizeRaw(directCtx, route.norm)
	r.telemetry.RecordForGuild(route.guildID, route.norm.Provider, false, dErr, r.nowFn().Sub(directStart).Milliseconds(), sink, directBlob)
	if dErr != nil {
		return nil, false, dErr
	}
	return directBlob, false, nil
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

func (r *Router) acquireStreamFlight(ctx context.Context, route resolvedRoute) (*streamFlight, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	r.flightsMu.Lock()
	f, joined := r.flights[route.flightKey]
	if joined {
		f.waiters++
	} else {
		fCtx, fCancel := context.WithTimeout(context.Background(), synthFlightMaxBudget)
		f = newStreamFlight(fCtx, fCancel, route.runeCount, route.start, r.nowFn)
		r.flights[route.flightKey] = f
		go r.runStreamFlight(route, f)
	}
	r.flightsMu.Unlock()
	return f, joined, nil
}

func (r *Router) synthesizeCoalesced(ctx context.Context, route resolvedRoute) ([]byte, bool, error) {
	f, joined, err := r.acquireStreamFlight(ctx, route)
	if err != nil {
		return nil, false, err
	}

	select {
	case <-f.done:
		r.releaseFlightWaiter(route.flightKey, f)
		raw, fErr := f.snapshotResult()
		if fErr != nil {
			if joined && !isBenignWaiterCancel(f, fErr) {
				r.telemetry.RecordForGuild(route.guildID, route.synthReq.Provider, false, fErr, r.nowFn().Sub(route.start).Milliseconds(), nil, nil)
			}
			return nil, false, fErr
		}
		if joined {
			// Followers reuse the leader's inference without double-counting SynthMsSum or VVMLoads.
			r.telemetry.RecordForGuild(route.guildID, route.synthReq.Provider, true, nil, r.nowFn().Sub(route.start).Milliseconds(), nil, raw)
			return raw, true, nil
		}
		return raw, false, nil
	case <-ctx.Done():
		r.releaseFlightWaiter(route.flightKey, f)
		return nil, false, ctx.Err()
	}
}

func isBenignWaiterCancel(f *streamFlight, err error) bool {
	if f == nil || err == nil || !f.canceledByWaiters.Load() {
		return false
	}
	return errors.Is(err, context.Canceled) || errors.Is(f.ctx.Err(), context.Canceled)
}

func (r *Router) releaseFlightWaiter(flightKey string, f *streamFlight) {
	var cancel context.CancelFunc
	r.flightsMu.Lock()
	if f.waiters > 0 {
		f.waiters--
	}
	if f.waiters == 0 && r.flights[flightKey] == f {
		delete(r.flights, flightKey)
		if !f.finished.Load() {
			f.canceledByWaiters.Store(true)
			cancel = f.cancel
		}
	}
	r.flightsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Router) runStreamFlight(route resolvedRoute, f *streamFlight) {
	defer f.cancel()

	sink := &SynthesisMetrics{}
	synthCtx := withMetricsSink(f.ctx, sink)
	synthCtx = withStreamPrebufferSetter(synthCtx, f.setPrebufferTarget)

	var err error
	if sp, ok := route.provider.(StreamingSpeechProvider); ok && route.useStream {
		sink.Streamed = true
		err = sp.SynthesizeStream(synthCtx, route.synthReq, f.appendFrame)
	} else {
		var blob []byte
		blob, err = route.provider.SynthesizeRaw(synthCtx, route.synthReq)
		if err == nil {
			f.setBlob(blob)
		}
	}

	raw, frames := f.finalizeBuffer(err)
	wallMs := r.nowFn().Sub(route.start).Milliseconds()
	if sink.Streamed && f.prebufferReached.Load() {
		sink.TTFBMs = f.ttfbMs.Load()
		sink.TTFBKnown = true
	}

	if err != nil {
		// Remove failed flights from the coalescing map before waking waiters so
		// incoming callers never attach to an already-failed flight.
		r.flightsMu.Lock()
		if r.flights[route.flightKey] == f {
			delete(r.flights, route.flightKey)
		}
		r.flightsMu.Unlock()
	}

	r.recordFlightTelemetry(route, f, sink, raw, frames, wallMs, err)

	if err == nil && route.shouldCache && len(raw) > 0 && len(raw) <= maxCacheableOpusBytes {
		r.enqueueCacheWrite(f.ctx, route.synthReq, route.cacheKey, route.textHash, raw, route.now)
	}

	if err == nil {
		r.flightsMu.Lock()
		if r.flights[route.flightKey] == f {
			delete(r.flights, route.flightKey)
		}
		r.flightsMu.Unlock()
	}

	f.markDone(err)
	close(f.done)
}

func (r *Router) recordFlightTelemetry(
	route resolvedRoute,
	f *streamFlight,
	sink *SynthesisMetrics,
	raw []byte,
	frames int,
	wallMs int64,
	err error,
) {
	if err != nil {
		if isBenignWaiterCancel(f, err) {
			// Benign waiter-driven cancel (e.g. /skip mid-stream or deploy-drain requeue):
			// never inflate error counters. If playback had already committed (prebuffer reached),
			// record the partial non-error request; if canceled pre-commit, skip recording entirely.
			if f.prebufferReached.Load() && frames > 0 {
				partialSink := *sink
				if partialSink.AudioMs <= 0 {
					partialSink.AudioMs = int64(frames * opusFrameDurationMs)
				}
				if partialSink.SynthMs <= 0 && partialSink.QueryMs <= 0 && partialSink.OpusMs <= 0 {
					partialSink.SynthMs = max(wallMs-partialSink.LoadMs-partialSink.SemWaitMs-partialSink.SpawnMs, 0)
				}
				r.telemetry.RecordForGuild(route.guildID, route.synthReq.Provider, false, nil, wallMs, &partialSink, raw)
			}
			return
		}
		r.telemetry.RecordForGuild(route.guildID, route.synthReq.Provider, false, err, wallMs, sink, nil)
		return
	}

	r.telemetry.RecordForGuild(route.guildID, route.synthReq.Provider, false, nil, wallMs, sink, raw)
	r.logSlowSynthesisIfNeeded(route, sink, frames, wallMs)
}

func (r *Router) logSlowSynthesisIfNeeded(route resolvedRoute, sink *SynthesisMetrics, frames int, wallMs int64) {
	if r.logger == nil || sink == nil {
		return
	}
	audioMs := sink.AudioMs
	if audioMs <= 0 && frames > 0 {
		audioMs = int64(frames * opusFrameDurationMs)
	}
	synthTotalMs := sink.QueryMs + sink.SynthMs + sink.OpusMs
	if synthTotalMs <= 0 {
		synthTotalMs = max(wallMs-sink.LoadMs-sink.SemWaitMs-sink.SpawnMs, 0)
	}
	var rtf float64
	if audioMs > 0 {
		rtf = float64(synthTotalMs) / float64(audioMs)
	}

	slow := false
	if sink.Streamed {
		slow = sink.TTFBMs > slowStreamTTFBThresholdMs || (audioMs >= slowStreamMinAudioForRTFMs && rtf > slowStreamRTFThreshold)
	} else {
		slow = wallMs > slowBufferedWallThresholdMs
	}
	if !slow {
		return
	}

	// Strictly privacy-safe attributes only (never log utterance text, hashes, or user IDs).
	r.logger.Warn("slow tts synthesis",
		slog.String("provider", route.synthReq.Provider),
		slog.Int("chunk_runes", route.runeCount),
		slog.Bool("streamed", sink.Streamed),
		slog.Bool("slot_hit", sink.SlotHit),
		slog.Int64("sem_wait_ms", sink.SemWaitMs),
		slog.Int64("spawn_ms", sink.SpawnMs),
		slog.Int64("load_ms", sink.LoadMs),
		slog.Int64("query_ms", sink.QueryMs),
		slog.Int64("synth_ms", sink.SynthMs),
		slog.Int64("opus_ms", sink.OpusMs),
		slog.Int64("audio_ms", audioMs),
		slog.Int64("ttfb_ms", sink.TTFBMs),
		slog.Int64("wall_ms", wallMs),
		slog.Float64("rtf", round3(rtf)),
	)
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
		wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := r.store.PutAudioCache(wCtx, entry, r.maxCache); err != nil {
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

// ObserveStreamUnderrun forwards streaming playback underrun feedback to the target provider
// so adaptive prebuffering can temporarily widen its safety margin without background timers.
func (r *Router) ObserveStreamUnderrun(provider string) {
	if r == nil {
		return
	}
	if p, ok := r.providers[provider]; ok {
		if obs, ok := p.(providerUnderrunObserver); ok {
			obs.ObserveStreamUnderrun()
		}
	}
}

var (
	_ Synthesizer          = (*Router)(nil)
	_ StreamingSynthesizer = (*Router)(nil)
	_ UnderrunObserver     = (*Router)(nil)
)
