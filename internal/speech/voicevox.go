package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/store"
	"golang.org/x/sync/singleflight"
)

const (
	maxSynthesisWAVBytes              int64 = 16 * 1024 * 1024
	maxSynthesisOpusBytes             int64 = 8 * 1024 * 1024
	defaultVoicevoxBitrate                  = 24000
	defaultCatalogSyncTTL                   = 6 * time.Hour
	defaultCatalogSyncInitialBackoff        = 30 * time.Second
	defaultCatalogSyncMaxBackoff            = 10 * time.Minute
	defaultVoicevoxBufferedRPCTimeout       = 60 * time.Second
	defaultVoicevoxPrewarmRPCTimeout        = 30 * time.Second
	defaultVoicevoxControlRPCTimeout        = 15 * time.Second

	// DefaultPrewarmCooldown suppresses duplicate prewarms for the same style_id.
	DefaultPrewarmCooldown = 30 * time.Second
)

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// VoicevoxClient communicates with liry24/voicevox-go via its 1-RTT POST /v1/tts Opus endpoint,
// dynamic GET /speakers catalog sync, and smart /v1/prewarm + /v1/unload lifecycle hooks.
type VoicevoxClient struct {
	baseURL      string
	apiKey       string
	httpClient   *http.Client
	supervisor   *VoicevoxSupervisor
	pool         *VoicevoxPool
	wakeup       *WakeupGate
	catalog      *SpeakerCatalog
	prewarm      *PrewarmTracker
	store        store.AudioCacheStore
	maxCache     int64
	catalogTTL   time.Duration
	logger       *slog.Logger
	nowFn        func() time.Time
	beforeLoad   func(ctx context.Context)
	onModelUsed  func(modelKey string)
	policyWarned atomic.Bool
	syncSF       singleflight.Group
	synthSem     chan struct{}

	catalogSyncInFlight       atomic.Bool
	catalogSyncMu             sync.Mutex
	catalogSyncFailures       int
	catalogSyncNextAllowed    time.Time
	catalogSyncInitialBackoff time.Duration
	catalogSyncMaxBackoff     time.Duration

	activityMu       sync.Mutex
	inFlight         int
	synthInFlight    int
	lastActivity     time.Time
	lastUnderrunNano atomic.Int64
}

// VoicevoxOption customizes VoicevoxClient.
type VoicevoxOption func(*VoicevoxClient)

// WithCacheLimit overrides the byte ceiling in tts_cache.db.
func WithCacheLimit(maxBytes int64) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if maxBytes > 0 {
			c.maxCache = maxBytes
		}
	}
}

// WithVoicevoxHTTPClient overrides the HTTP client shared with WakeupGate.
func WithVoicevoxHTTPClient(client *http.Client) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if client != nil {
			c.httpClient = client
		}
	}
}

// WithVoicevoxAPIKey configures optional Bearer token authentication matching VV_API_KEY.
func WithVoicevoxAPIKey(apiKey string) VoicevoxOption {
	return func(c *VoicevoxClient) {
		c.apiKey = strings.TrimSpace(apiKey)
	}
}

// WithSpeakerCatalog attaches a dynamic SpeakerCatalog updated whenever voicevox-go wakes.
func WithSpeakerCatalog(cat *SpeakerCatalog) VoicevoxOption {
	return func(c *VoicevoxClient) {
		c.catalog = cat
	}
}

// WithPrewarmTracker attaches a PrewarmTracker updated on synthesis, prewarm, and unload.
func WithPrewarmTracker(tracker *PrewarmTracker) VoicevoxOption {
	return func(c *VoicevoxClient) {
		c.prewarm = tracker
	}
}

// WithVoicevoxSupervisor switches VoicevoxClient into embedded UNIX-domain-socket subprocess mode.
func WithVoicevoxSupervisor(sup *VoicevoxSupervisor) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if sup != nil {
			c.supervisor = sup
			c.pool = nil
			c.baseURL = "http://unix"
			c.httpClient = sup.HTTPClient()
		}
	}
}

// WithVoicevoxPool switches VoicevoxClient into embedded multi-process pool mode (strict c=1 per worker).
func WithVoicevoxPool(pool *VoicevoxPool) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if pool != nil && pool.Primary() != nil {
			c.pool = pool
			c.supervisor = pool.Primary()
			c.baseURL = "http://unix"
			c.httpClient = pool.Primary().HTTPClient()
		}
	}
}

// WithVoicevoxClock overrides the clock used by VoicevoxClient (primarily for tests).
func WithVoicevoxClock(now func() time.Time) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if now != nil {
			c.nowFn = now
		}
	}
}

// WithVoicevoxBeforeLoad registers a hook called before waking or spawning voicevox-go
// (e.g. to unload an idle peer engine in single-engine mode).
func WithVoicevoxBeforeLoad(fn func(ctx context.Context)) VoicevoxOption {
	return func(c *VoicevoxClient) {
		c.beforeLoad = fn
	}
}

// WithVoicevoxOnModelUsed registers a callback notified with a model key (X-VV-Model-Id,
// speaker UUID, or style ID fallback) after each synthesis or prewarm.
func WithVoicevoxOnModelUsed(fn func(modelKey string)) VoicevoxOption {
	return func(c *VoicevoxClient) {
		c.onModelUsed = fn
	}
}

// WithVoicevoxMaxConcurrency bounds concurrent POST /v1/tts synthesis requests sent to voicevox-go
// so simultaneous ONNX vocoder peak RAM stays bounded and VVM slots remain evictable under multi-VC load.
func WithVoicevoxMaxConcurrency(maxConc int) VoicevoxOption {
	return func(c *VoicevoxClient) {
		if maxConc >= 1 && maxConc <= 8 {
			c.synthSem = make(chan struct{}, maxConc)
		}
	}
}

// NewVoicevoxClient creates a voicevox-go client backed by WakeupGate and tts_cache.db.
func NewVoicevoxClient(
	baseURL string,
	wakeup *WakeupGate,
	st store.AudioCacheStore,
	logger *slog.Logger,
	opts ...VoicevoxOption,
) *VoicevoxClient {
	if logger == nil {
		logger = slog.Default()
	}
	client := NewVoicevoxHTTPClient()
	if wakeup != nil && wakeup.httpClient != nil {
		client = wakeup.httpClient
	}
	c := &VoicevoxClient{
		baseURL:                   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient:                client,
		wakeup:                    wakeup,
		store:                     st,
		maxCache:                  DefaultTTSCacheMaxBytes,
		catalogTTL:                defaultCatalogSyncTTL,
		catalogSyncInitialBackoff: defaultCatalogSyncInitialBackoff,
		catalogSyncMaxBackoff:     defaultCatalogSyncMaxBackoff,
		logger:                    logger.With(slog.String("component", "speech-voicevox")),
		nowFn:                     time.Now,
		synthSem:                  make(chan struct{}, DefaultVoicevoxMaxConcurrency),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.supervisor != nil && c.beforeLoad != nil {
		c.supervisor.SetBeforeStart(c.beforeLoad)
	}
	return c
}

// Name returns ProviderVoicevox.
func (c *VoicevoxClient) Name() string {
	return ProviderVoicevox
}

// Synthesize is a convenience wrapper routing through tts_cache.db and VoicevoxClient.
func (c *VoicevoxClient) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	req.Provider = ProviderVoicevox
	r := NewRouter(c.store, c.logger, []RouterOption{
		WithRouterCacheLimit(c.maxCache),
		WithRouterClock(c.nowFn),
		WithSyncCacheWrites(),
	}, c)
	return r.Synthesize(ctx, req)
}

type v1TTSRequest struct {
	Text            string  `json:"text"`
	StyleID         int     `json:"style_id"`
	SpeedScale      float64 `json:"speed_scale"`
	PitchScale      float64 `json:"pitch_scale"`
	IntonationScale float64 `json:"intonation_scale"`
	VolumeScale     float64 `json:"volume_scale"`
	OutputFormat    string  `json:"output_format"`
	OpusBitrate     int     `json:"opus_bitrate"`
	Stream          bool    `json:"stream,omitempty"`
}

func (c *VoicevoxClient) activeInFlight() int {
	c.activityMu.Lock()
	n := c.inFlight
	c.activityMu.Unlock()
	return n
}

// IsAwake reports whether any voicevox-go worker is currently running (embedded) or recently awake (remote)
// without ever waking a sleeping process or server.
func (c *VoicevoxClient) IsAwake() bool {
	if c == nil || c.baseURL == "" {
		return false
	}
	if c.pool != nil {
		return c.pool.IsAnyRunning()
	}
	if c.supervisor != nil {
		return c.supervisor.IsRunning()
	}
	return c.wakeup != nil && c.wakeup.IsRecentlyAwake()
}

// IsBusy reports whether any real synthesis RPC is currently in flight (excluding prewarms).
func (c *VoicevoxClient) IsBusy() bool {
	if c == nil {
		return false
	}
	c.activityMu.Lock()
	busy := c.synthInFlight > 0
	c.activityMu.Unlock()
	return busy
}

func (c *VoicevoxClient) beginActivity() func() {
	return c.beginActivityKind(false)
}

func (c *VoicevoxClient) beginSynthActivity() func() {
	return c.beginActivityKind(true)
}

func (c *VoicevoxClient) beginActivityKind(synth bool) func() {
	c.activityMu.Lock()
	c.inFlight++
	if synth {
		c.synthInFlight++
	}
	c.lastActivity = c.nowFn()
	c.activityMu.Unlock()
	return func() {
		c.activityMu.Lock()
		if c.inFlight > 0 {
			c.inFlight--
		}
		if synth && c.synthInFlight > 0 {
			c.synthInFlight--
		}
		c.lastActivity = c.nowFn()
		c.activityMu.Unlock()
	}
}

// TryUnloadIfIdleFor unloads/stops voicevox-go only when awake/running, idle (no in-flight requests),
// and unused for at least minIdle. Returns true if an unload/stop was performed.
func (c *VoicevoxClient) TryUnloadIfIdleFor(ctx context.Context, minIdle time.Duration) bool {
	if c == nil || c.baseURL == "" {
		return false
	}
	if c.pool != nil {
		if !c.pool.IsAnyRunning() {
			return false
		}
	} else if c.supervisor != nil && !c.supervisor.IsRunning() {
		return false
	} else if c.supervisor == nil && (c.wakeup == nil || !c.wakeup.IsRecentlyAwake()) {
		return false
	}
	c.activityMu.Lock()
	if c.inFlight > 0 || (minIdle > 0 && !c.lastActivity.IsZero() && c.nowFn().Sub(c.lastActivity) < minIdle) {
		c.activityMu.Unlock()
		return false
	}
	c.activityMu.Unlock()

	if c.pool != nil {
		return c.pool.TryStopAllIfRunning(ctx)
	}
	if c.supervisor != nil {
		return c.supervisor.TryStopIfRunning(ctx)
	}
	if err := c.UnloadAll(ctx); err == nil {
		return true
	}
	return false
}

// ScheduleIdleStop implements IdleManagedProvider.
func (c *VoicevoxClient) ScheduleIdleStop(ctx context.Context) {
	if c == nil {
		return
	}
	if c.pool != nil {
		c.pool.ScheduleStop()
		return
	}
	if c.supervisor != nil {
		c.supervisor.ScheduleStop()
		return
	}
	if err := c.UnloadAll(ctx); err != nil {
		c.logger.Debug("voicevox /v1/unload failed on zero active sessions", slog.Any("err", err))
	}
}

// CancelIdleStop implements IdleManagedProvider.
func (c *VoicevoxClient) CancelIdleStop() {
	if c == nil {
		return
	}
	if c.pool != nil {
		c.pool.CancelScheduledStop()
		return
	}
	if c.supervisor != nil {
		c.supervisor.CancelScheduledStop()
	}
}

// TryEvictIfIdleFor implements EvictableEngine without waking a sleeping engine.
func (c *VoicevoxClient) TryEvictIfIdleFor(ctx context.Context, minIdle time.Duration) bool {
	return c.TryUnloadIfIdleFor(ctx, minIdle)
}

var (
	_ IdleManagedProvider     = (*VoicevoxClient)(nil)
	_ EvictableEngine         = (*VoicevoxClient)(nil)
	_ StreamingSpeechProvider = (*VoicevoxClient)(nil)
)

// SynthesizeRaw sends a 1-RTT POST /v1/tts request to voicevox-go and returns 4-byte LE
// length-prefixed Opus frames ready for disgo voice.NewOpusReader.
func (c *VoicevoxClient) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	norm, err := c.validateSynthesisRequest(req)
	if err != nil {
		return nil, err
	}

	if c.supervisor == nil && c.beforeLoad != nil && (c.wakeup == nil || !c.wakeup.IsRecentlyAwake()) {
		c.beforeLoad(ctx)
	}
	endActivity := c.beginSynthActivity()
	defer endActivity()

	targetSup := c.supervisor
	targetHTTP := c.httpClient
	var lease *VoicevoxPoolLease
	synthOK := false
	if c.pool != nil {
		semStart := c.nowFn()
		var lErr error
		lease, lErr = c.pool.Acquire(ctx, norm.StyleID)
		if lErr != nil {
			return nil, lErr
		}
		defer func() { lease.Release(norm.StyleID, synthOK) }()
		if sink := metricsSinkFromContext(ctx); sink != nil {
			sink.SemWaitMs = c.nowFn().Sub(semStart).Milliseconds()
		}
		targetSup = lease.Supervisor()
		targetHTTP = lease.HTTPClient()
	} else if c.synthSem != nil {
		semStart := c.nowFn()
		select {
		case c.synthSem <- struct{}{}:
			defer func() { <-c.synthSem }()
			if sink := metricsSinkFromContext(ctx); sink != nil {
				sink.SemWaitMs = c.nowFn().Sub(semStart).Milliseconds()
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	gen, err := c.ensureReadyOn(ctx, targetSup)
	if err != nil {
		return nil, err
	}

	opusBlob, modelID, err := c.postV1TTSOn(ctx, targetHTTP, norm)
	if err != nil {
		if targetSup != nil {
			if ctx.Err() == nil && isEmbeddedRetryable(err) {
				if recErr := targetSup.RecoverFromError(ctx, gen); recErr != nil {
					return nil, recErr
				}
				opusBlob, modelID, err = c.postV1TTSOn(ctx, targetHTTP, norm)
			}
		} else if c.wakeup != nil && isRemoteRetryable(err) {
			c.wakeup.MarkPossiblySleeping()
			if wakeErr := c.wakeup.EnsureAwake(ctx); wakeErr != nil {
				return nil, wakeErr
			}
			opusBlob, modelID, err = c.postV1TTSOn(ctx, targetHTTP, norm)
		}
		if err != nil {
			return nil, err
		}
	}

	synthOK = true
	c.recordSynthesisSuccessOn(targetSup, modelID, norm.StyleID)
	return opusBlob, nil
}

// SynthesizeStream sends a streaming POST /v1/tts request to voicevox-go and invokes onFrame
// for each raw Opus packet payload as soon as it arrives over HTTP chunked encoding.
// Activity and concurrency leases remain held until EOF or error; retries only occur before
// any frame has been emitted to onFrame.
func (c *VoicevoxClient) SynthesizeStream(ctx context.Context, req SynthesisRequest, onFrame func(opusFrame []byte) error) error {
	if onFrame == nil {
		return errors.New("speech: nil stream frame callback")
	}
	norm, err := c.validateSynthesisRequest(req)
	if err != nil {
		return err
	}

	if c.supervisor == nil && c.beforeLoad != nil && (c.wakeup == nil || !c.wakeup.IsRecentlyAwake()) {
		c.beforeLoad(ctx)
	}
	endActivity := c.beginSynthActivity()
	defer endActivity()

	targetSup := c.supervisor
	targetHTTP := c.httpClient
	var lease *VoicevoxPoolLease
	synthOK := false
	if c.pool != nil {
		semStart := c.nowFn()
		var lErr error
		lease, lErr = c.pool.Acquire(ctx, norm.StyleID)
		if lErr != nil {
			return lErr
		}
		defer func() { lease.Release(norm.StyleID, synthOK) }()
		if sink := metricsSinkFromContext(ctx); sink != nil {
			sink.SemWaitMs = c.nowFn().Sub(semStart).Milliseconds()
		}
		targetSup = lease.Supervisor()
		targetHTTP = lease.HTTPClient()
	} else if c.synthSem != nil {
		semStart := c.nowFn()
		select {
		case c.synthSem <- struct{}{}:
			defer func() { <-c.synthSem }()
			if sink := metricsSinkFromContext(ctx); sink != nil {
				sink.SemWaitMs = c.nowFn().Sub(semStart).Milliseconds()
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	gen, err := c.ensureReadyOn(ctx, targetSup)
	if err != nil {
		return err
	}

	modelID, emittedAny, err := c.postV1TTSStreamOn(ctx, targetHTTP, norm, onFrame)
	if err != nil && !emittedAny {
		if targetSup != nil {
			if ctx.Err() == nil && isEmbeddedRetryable(err) {
				if recErr := targetSup.RecoverFromError(ctx, gen); recErr != nil {
					return recErr
				}
				modelID, _, err = c.postV1TTSStreamOn(ctx, targetHTTP, norm, onFrame)
			}
		} else if c.wakeup != nil && isRemoteRetryable(err) {
			c.wakeup.MarkPossiblySleeping()
			if wakeErr := c.wakeup.EnsureAwake(ctx); wakeErr != nil {
				return wakeErr
			}
			modelID, _, err = c.postV1TTSStreamOn(ctx, targetHTTP, norm, onFrame)
		}
	}
	if err != nil {
		return err
	}

	synthOK = true
	c.recordSynthesisSuccessOn(targetSup, modelID, norm.StyleID)
	return nil
}

func (c *VoicevoxClient) validateSynthesisRequest(req SynthesisRequest) (SynthesisRequest, error) {
	norm := req
	norm.Provider = ProviderVoicevox
	norm = NormalizeRequest(norm)
	if norm.Text == "" {
		return SynthesisRequest{}, errors.New("speech: empty synthesis text")
	}
	if utf8.RuneCountInString(norm.Text) > HardMaxChunkRunes {
		return SynthesisRequest{}, fmt.Errorf("speech: chunk exceeds hard cap (%d runes)", HardMaxChunkRunes)
	}
	if norm.StyleID < 0 {
		return SynthesisRequest{}, fmt.Errorf("speech: invalid voicevox style_id %d", norm.StyleID)
	}
	if c.baseURL == "" {
		return SynthesisRequest{}, errors.New("speech: VOICEVOX_URL is not configured")
	}
	return norm, nil
}

func (c *VoicevoxClient) ensureReadyOn(ctx context.Context, sup *VoicevoxSupervisor) (uint64, error) {
	spawnStart := c.nowFn()
	var gen uint64
	if sup != nil {
		var err error
		gen, err = sup.ensureRunningGen(ctx)
		if err != nil {
			return 0, err
		}
	} else if c.wakeup != nil {
		if err := c.wakeup.EnsureAwake(ctx); err != nil {
			return 0, err
		}
	}
	if sink := metricsSinkFromContext(ctx); sink != nil {
		sink.SpawnMs = c.nowFn().Sub(spawnStart).Milliseconds()
	}
	return gen, nil
}

func (c *VoicevoxClient) recordSynthesisSuccessOn(sup *VoicevoxSupervisor, modelID string, styleID int) {
	if sup != nil {
		sup.MarkWorkSucceeded()
	} else if c.wakeup != nil {
		c.wakeup.MarkAwake()
	}
	if c.prewarm != nil {
		c.prewarm.RecordActivity(styleID)
	}
	c.notifyModelUsed(modelID, styleID)
	c.SyncCatalogIfNeeded()
}

func (c *VoicevoxClient) notifyModelUsed(modelID string, styleID int) {
	if c.onModelUsed == nil {
		return
	}
	key := strings.TrimSpace(modelID)
	if key == "" && c.catalog != nil {
		if st, ok := c.catalog.Lookup(styleID); ok && st.SpeakerUUID != "" {
			key = st.SpeakerUUID
		}
	}
	if key == "" {
		key = fmt.Sprintf("style:%d", styleID)
	}
	c.onModelUsed(key)
}

func (c *VoicevoxClient) postV1TTSOn(ctx context.Context, httpClient *http.Client, norm SynthesisRequest) ([]byte, string, error) {
	reqCtx, cancel := withDefaultTimeout(ctx, defaultVoicevoxBufferedRPCTimeout)
	defer cancel()

	payload := v1TTSRequest{
		Text:            norm.Text,
		StyleID:         norm.StyleID,
		SpeedScale:      norm.SpeedScale,
		PitchScale:      norm.PitchScale,
		IntonationScale: 1.0,
		VolumeScale:     EffectiveVolumeGain(norm.VolumePercent),
		OutputFormat:    "length_prefixed_opus",
		OpusBitrate:     defaultVoicevoxBitrate,
		Stream:          true,
	}

	opusBlob, hdr, trailer, err := postUDSTTS(
		reqCtx,
		httpClient,
		c.baseURL+"/v1/tts",
		"voicevox /v1/tts",
		payload,
		"application/x-opus-le32, application/x-length-prefixed-opus, application/x-opus-framed",
		c.applyAuth,
	)
	if err != nil {
		return nil, "", err
	}

	modelID := headerOrTrailer(hdr, trailer, "X-VV-Model-Id")
	if sink := metricsSinkFromContext(ctx); sink != nil {
		populateVoicevoxMetrics(sink, hdr, trailer)
	}
	return opusBlob, modelID, nil
}

// ObserveStreamUnderrun records the timestamp of a streaming playback underrun so subsequent
// utterances within adaptiveUnderrunBoostCooldown automatically prebuffer 48 frames (960 ms).
func (c *VoicevoxClient) ObserveStreamUnderrun() {
	if c == nil {
		return
	}
	c.lastUnderrunNano.Store(c.nowFn().UnixNano())
}

func (c *VoicevoxClient) hasRecentUnderrun() bool {
	if c == nil {
		return false
	}
	last := c.lastUnderrunNano.Load()
	if last == 0 {
		return false
	}
	now := c.nowFn().UnixNano()
	return now >= last && time.Duration(now-last) < adaptiveUnderrunBoostCooldown
}

// likelyMultiSentenceInternalSplit reports whether text exceeds voicevox-go's internal chunk
// merge cap (68 runes) and contains an internal sentence boundary, which causes voicevox-go
// to emit Chunk 1 as a single 195-frame (2.08 s) batch requiring a 48-frame prebuffer margin.
func likelyMultiSentenceInternalSplit(text string) bool {
	if utf8.RuneCountInString(text) <= voicevoxInternalSplitMergeCapRunes {
		return false
	}
	trimmed := strings.TrimRight(text, "。！？!?．.\r\n \t")
	return strings.ContainsAny(trimmed, "。！？!?．\n")
}

func (c *VoicevoxClient) postV1TTSStreamOn(ctx context.Context, httpClient *http.Client, norm SynthesisRequest, onFrame func([]byte) error) (string, bool, error) {
	reqCtx, cancel := withDefaultTimeout(ctx, synthFlightMaxBudget)
	defer cancel()

	payload := v1TTSRequest{
		Text:            norm.Text,
		StyleID:         norm.StyleID,
		SpeedScale:      norm.SpeedScale,
		PitchScale:      norm.PitchScale,
		IntonationScale: 1.0,
		VolumeScale:     EffectiveVolumeGain(norm.VolumePercent),
		OutputFormat:    "length_prefixed_opus",
		OpusBitrate:     defaultVoicevoxBitrate,
		Stream:          true,
	}

	setPrebuffer := streamPrebufferSetterFromContext(ctx)
	var onHeader func(http.Header)
	if setPrebuffer != nil {
		onHeader = func(h http.Header) {
			raw := strings.TrimSpace(h.Get("X-VV-First-Slice-Synth-Ms"))
			if raw == "" {
				return
			}
			firstSliceMs, parseErr := strconv.ParseInt(raw, 10, 64)
			if parseErr != nil || firstSliceMs < 0 {
				return
			}
			target := streamPrebufferFastFrames
			if firstSliceMs > adaptivePrebufferSlowSliceMs ||
				c.activeInFlight() >= 2 ||
				c.hasRecentUnderrun() ||
				likelyMultiSentenceInternalSplit(norm.Text) {
				target = streamPrebufferSafeFrames
			}
			setPrebuffer(target)
		}
	}

	hdr, trailer, emittedAny, err := postUDSTTSStream(
		reqCtx,
		httpClient,
		c.baseURL+"/v1/tts",
		"voicevox /v1/tts",
		payload,
		"application/x-opus-le32, application/x-length-prefixed-opus, application/x-opus-framed",
		c.applyAuth,
		onHeader,
		onFrame,
	)
	if hdr != nil {
		if sink := metricsSinkFromContext(ctx); sink != nil {
			populateVoicevoxMetrics(sink, hdr, trailer)
			sink.Streamed = true
		}
	}
	if err != nil {
		return "", emittedAny, err
	}

	modelID := headerOrTrailer(hdr, trailer, "X-VV-Model-Id")
	return modelID, emittedAny, nil
}

func (c *VoicevoxClient) applyAuth(req *http.Request) {
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
}

func headerOrTrailer(h, tr http.Header, key string) string {
	if v := h.Get(key); v != "" {
		return v
	}
	return tr.Get(key)
}

func parseHeaderInt64(h, tr http.Header, key string) int64 {
	raw := strings.TrimSpace(headerOrTrailer(h, tr, key))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func populateVoicevoxMetrics(sink *SynthesisMetrics, h, tr http.Header) {
	sink.LoadMs = parseHeaderInt64(h, tr, "X-VV-Load-Ms")
	sink.QueryMs = parseHeaderInt64(h, tr, "X-VV-Query-Ms")
	sink.SynthMs = parseHeaderInt64(h, tr, "X-VV-Synth-Ms")
	sink.OpusMs = parseHeaderInt64(h, tr, "X-VV-Opus-Ms")
	sink.AudioMs = parseHeaderInt64(h, tr, "X-VV-Audio-Ms")
	if raw := strings.TrimSpace(headerOrTrailer(h, tr, "X-VV-First-Slice-Synth-Ms")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
			sink.FirstSliceSynthMs = v
			sink.FirstSliceSynthKnown = true
		}
	}
	if hit := strings.TrimSpace(headerOrTrailer(h, tr, "X-VV-Slot-Hit")); hit == "1" || hit == "0" {
		sink.SlotHit = hit == "1"
		sink.SlotHitKnown = true
	}
	sink.ModelID = strings.TrimSpace(headerOrTrailer(h, tr, "X-VV-Model-Id"))
}
