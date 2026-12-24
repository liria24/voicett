package speech

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"
)

const (
	DefaultChibiModelsDir       = "/var/lib/chibi"
	DefaultChibiTTSFile         = "chibi-tts-int8.gguf"
	DefaultChibiYomiFile        = "chibi-yomi-int8.gguf"
	DefaultChibiWordsFile       = "words.tsv"
	DefaultChibiIdleTTL         = 20 * time.Second
	DefaultChibiStopGrace       = 3 * time.Second
	DefaultSingleEngineCooldown = 20 * time.Second
	DefaultChibiMaxConc         = 2
	defaultChibiPitchRange      = 1.0
	chibiExpectedRate           = 24000
)

// ChibiConfig configures the lazy-loaded Chibi-TTS + Chibi-Yomi provider (out-of-process
// chibi-worker subprocess when WorkerBin is present, or in-process CGO/test opener otherwise).
type ChibiConfig struct {
	ModelsDir      string
	WorkerBin      string
	SocketPath     string
	TTSModelFile   string
	YomiModelFile  string
	WordsFile      string
	IdleTTL        time.Duration
	StopGrace      time.Duration
	MaxConcurrency int
	LogLevel       slog.Level
	OpusEncoder    OpusEncoder
	BeforeLoad     func(ctx context.Context)

	supervisor *ChibiSupervisor
	opener     chibiOpener
	nowFn      func() time.Time
}

// ChibiProvider synthesizes Japanese speech using Chibi-TTS + Chibi-Yomi via the on-demand
// `chibi-worker` UDS subprocess when available (or in-process mmap fallback), automatically
// unloading/exiting after idle TTL or zero active voice channels.
type ChibiProvider struct {
	ttsPath     string
	yomiPath    string
	wordsPath   string
	idleTTL     time.Duration
	stopGrace   time.Duration
	sem         chan struct{}
	encoder     OpusEncoder
	ownsEncoder bool
	supervisor  *ChibiSupervisor
	beforeLoad  func(ctx context.Context)
	opener      chibiOpener
	nowFn       func() time.Time
	logger      *slog.Logger

	loadSF singleflight.Group

	mu            sync.Mutex
	engine        chibiEngine
	inFlight      int
	lastActivity  time.Time
	unloadPending bool
	closed        bool
	idleTimer     *time.Timer
	idleGen       uint64
	stopTimer     *time.Timer
	stopGen       uint64
}

// NewChibiProvider creates a ChibiProvider in unloaded state (zero mapped model memory).
func NewChibiProvider(cfg ChibiConfig, logger *slog.Logger) *ChibiProvider {
	if logger == nil {
		logger = slog.Default()
	}
	modelsDir := cmp.Or(strings.TrimSpace(cfg.ModelsDir), DefaultChibiModelsDir)
	ttsFile := cmp.Or(strings.TrimSpace(cfg.TTSModelFile), DefaultChibiTTSFile)
	yomiFile := cmp.Or(strings.TrimSpace(cfg.YomiModelFile), DefaultChibiYomiFile)
	wordsFile := cmp.Or(strings.TrimSpace(cfg.WordsFile), DefaultChibiWordsFile)
	idleTTL := cfg.IdleTTL
	if idleTTL <= 0 {
		idleTTL = DefaultChibiIdleTTL
	}
	stopGrace := cfg.StopGrace
	if stopGrace <= 0 {
		stopGrace = DefaultChibiStopGrace
	}
	maxConc := cfg.MaxConcurrency
	if maxConc < 1 || maxConc > 4 {
		maxConc = DefaultChibiMaxConc
	}
	enc := cfg.OpusEncoder
	ownsEnc := false
	if enc == nil {
		enc = NewOpusEncoder()
		ownsEnc = true
	}
	opener := cfg.opener
	if opener == nil {
		opener = openNativeChibiEngine
	}
	nowFn := cfg.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	wordsPath := ""
	if wordsFile != "none" && wordsFile != "" {
		wordsPath = filepath.Join(modelsDir, wordsFile)
	}

	l := logger.With(slog.String("component", "speech-chibi"))
	sup := cfg.supervisor
	if sup == nil && cfg.opener == nil {
		if wb := strings.TrimSpace(cfg.WorkerBin); wb != "" && !strings.EqualFold(wb, "none") {
			if fi, err := os.Stat(wb); err == nil && !fi.IsDir() {
				sup = NewChibiSupervisor(ChibiSupervisorConfig{
					BinaryPath:    wb,
					SocketPath:    cfg.SocketPath,
					ModelsDir:     modelsDir,
					TTSModelFile:  ttsFile,
					YomiModelFile: yomiFile,
					WordsFile:     wordsFile,
					IdleTTL:       idleTTL,
					StopGrace:     stopGrace,
					LogLevel:      cfg.LogLevel,
				}, logger)
			} else {
				l.Debug("chibi-worker binary not found; falling back to in-process chibi engine", slog.String("worker_bin", wb))
			}
		}
	}

	return &ChibiProvider{
		ttsPath:     filepath.Join(modelsDir, ttsFile),
		yomiPath:    filepath.Join(modelsDir, yomiFile),
		wordsPath:   wordsPath,
		idleTTL:     idleTTL,
		stopGrace:   stopGrace,
		sem:         make(chan struct{}, maxConc),
		encoder:     enc,
		ownsEncoder: ownsEnc,
		supervisor:  sup,
		beforeLoad:  cfg.BeforeLoad,
		opener:      opener,
		nowFn:       nowFn,
		logger:      l,
	}
}

// Name returns ProviderChibi.
func (p *ChibiProvider) Name() string {
	return ProviderChibi
}

// UsingWorker reports whether this provider dispatches synthesis to the out-of-process chibi-worker subprocess.
func (p *ChibiProvider) UsingWorker() bool {
	return p != nil && p.supervisor != nil
}

// Supervisor returns the managed ChibiSupervisor (nil when using in-process fallback).
func (p *ChibiProvider) Supervisor() *ChibiSupervisor {
	if p == nil {
		return nil
	}
	return p.supervisor
}

// IsLoaded reports whether Chibi models are currently mapped (or chibi-worker is running).
func (p *ChibiProvider) IsLoaded() bool {
	if p == nil {
		return false
	}
	if p.supervisor != nil {
		return p.supervisor.IsRunning()
	}
	p.mu.Lock()
	loaded := p.engine != nil
	p.mu.Unlock()
	return loaded
}

// Prewarm loads the Chibi models on demand without blocking on synthesis, then arms the idle timer.
func (p *ChibiProvider) Prewarm(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if p.supervisor != nil {
		return p.prewarmWorker(ctx)
	}
	eng, release, err := p.ensureLoaded(ctx)
	if err != nil {
		return err
	}
	release(eng, true)
	return nil
}

func (p *ChibiProvider) beginWorkerActivity() func() {
	now := p.nowFn()
	p.mu.Lock()
	p.inFlight++
	p.lastActivity = now
	p.mu.Unlock()
	return func() {
		doneAt := p.nowFn()
		p.mu.Lock()
		if p.inFlight > 0 {
			p.inFlight--
		}
		p.lastActivity = doneAt
		p.mu.Unlock()
	}
}

func (p *ChibiProvider) prewarmWorker(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.supervisor.IsRunning() && p.beforeLoad != nil {
		p.beforeLoad(ctx)
	}
	endActivity := p.beginWorkerActivity()
	defer endActivity()

	wasRunning := p.supervisor.IsRunning()
	gen, err := p.supervisor.ensureRunningGen(ctx)
	if err != nil {
		return err
	}
	if !wasRunning {
		return nil
	}
	if err := p.postWorkerPrewarm(ctx); err != nil {
		if ctx.Err() == nil && isEmbeddedRetryable(err) {
			if recErr := p.supervisor.RecoverFromError(ctx, gen); recErr != nil {
				return recErr
			}
			return nil
		}
		return err
	}
	return nil
}

func (p *ChibiProvider) postWorkerPrewarm(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/prewarm", nil)
	if err != nil {
		return err
	}
	resp, err := p.supervisor.HTTPClient().Do(req)
	if err != nil {
		return &voicevoxTransportError{op: "chibi /v1/prewarm", err: err}
	}
	defer drainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &voicevoxHTTPError{
			op:     "chibi /v1/prewarm",
			status: resp.StatusCode,
			body:   strings.TrimSpace(string(body)),
		}
	}
	return nil
}

type chibiWorkerTTSRequest struct {
	Text       string  `json:"text"`
	VoiceID    string  `json:"voice_id"`
	SpeedScale float64 `json:"speed_scale"`
	PitchScale float64 `json:"pitch_scale"`
	VolumeGain float64 `json:"volume_gain"`
}

func (p *ChibiProvider) synthesizeViaWorker(ctx context.Context, text string, norm SynthesisRequest) ([]byte, error) {
	if !p.supervisor.IsRunning() && p.beforeLoad != nil {
		p.beforeLoad(ctx)
	}
	endActivity := p.beginWorkerActivity()
	defer endActivity()

	synthStart := p.nowFn()
	gen, err := p.supervisor.ensureRunningGen(ctx)
	if err != nil {
		return nil, err
	}

	opusBlob, err := p.postWorkerTTS(ctx, text, norm)
	if err != nil && ctx.Err() == nil && isEmbeddedRetryable(err) {
		if recErr := p.supervisor.RecoverFromError(ctx, gen); recErr != nil {
			return nil, recErr
		}
		opusBlob, err = p.postWorkerTTS(ctx, text, norm)
	}
	if err != nil {
		return nil, err
	}
	if sink := metricsSinkFromContext(ctx); sink != nil {
		sink.SynthMs = p.nowFn().Sub(synthStart).Milliseconds()
	}
	return opusBlob, nil
}

func (p *ChibiProvider) postWorkerTTS(ctx context.Context, text string, norm SynthesisRequest) ([]byte, error) {
	payload := chibiWorkerTTSRequest{
		Text:       text,
		VoiceID:    norm.VoiceID,
		SpeedScale: norm.SpeedScale,
		PitchScale: norm.PitchScale,
		VolumeGain: EffectiveVolumeGain(norm.VolumePercent),
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("chibi marshal /v1/tts: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/tts", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-length-prefixed-opus")

	resp, err := p.supervisor.HTTPClient().Do(req)
	if err != nil {
		return nil, &voicevoxTransportError{op: "chibi /v1/tts", err: err}
	}
	defer drainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, &voicevoxHTTPError{
			op:     "chibi /v1/tts",
			status: resp.StatusCode,
			body:   strings.TrimSpace(string(body)),
		}
	}

	raw, err := readBoundedOpusBody(resp.Body, resp.ContentLength, maxSynthesisOpusBytes)
	if err != nil {
		if !errors.Is(err, errOpusBodyTooLarge) {
			return nil, &voicevoxTransportError{op: "chibi /v1/tts", err: err}
		}
		return nil, err
	}
	return normalizeOpusResponse(resp.Header.Get("Content-Type"), raw)
}

// SynthesizeRaw synthesizes a single normalized text chunk into 4-byte LE length-prefixed 48 kHz Opus frames.
func (p *ChibiProvider) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	norm := req
	norm.Provider = ProviderChibi
	norm = NormalizeRequest(norm)
	if norm.Text == "" {
		return nil, errors.New("chibi: empty synthesis text")
	}
	if utf8.RuneCountInString(norm.Text) > HardMaxChunkRunes {
		return nil, fmt.Errorf("chibi: chunk exceeds hard cap (%d runes)", HardMaxChunkRunes)
	}

	text := preprocessChibiText(norm.Text)
	if text == "" {
		return nil, errors.New("chibi: empty synthesis text after normalization")
	}

	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if p.supervisor != nil {
		return p.synthesizeViaWorker(ctx, text, norm)
	}

	eng, release, err := p.ensureLoaded(ctx)
	if err != nil {
		return nil, err
	}
	defer release(eng, true)

	voiceIdx := resolveChibiVoiceIndex(eng.Voices(), norm.VoiceID)
	pitchShift := float32(norm.PitchScale * math.Ln2 / 12.0)

	if sr := eng.SampleRate(); sr != 0 && sr != chibiExpectedRate {
		return nil, fmt.Errorf("chibi: unexpected sample rate %d (expected %d)", sr, chibiExpectedRate)
	}
	gain := EffectiveVolumeGain(norm.VolumePercent)
	synthStart := p.nowFn()
	if opusEng, ok := eng.(chibiOpusSynthesizer); ok {
		opusBlob, err := opusEng.SynthesizeToOpus(text, voiceIdx, float32(norm.SpeedScale), pitchShift, defaultChibiPitchRange, 0, gain, p.encoder)
		if err != nil {
			return nil, fmt.Errorf("chibi synthesize: %w", err)
		}
		if sink := metricsSinkFromContext(ctx); sink != nil {
			sink.SynthMs = p.nowFn().Sub(synthStart).Milliseconds()
		}
		return opusBlob, nil
	}

	samples, err := eng.Synthesize(text, voiceIdx, float32(norm.SpeedScale), pitchShift, defaultChibiPitchRange, 0)
	if err != nil {
		return nil, fmt.Errorf("chibi synthesize: %w", err)
	}
	if len(samples) == 0 {
		return nil, errors.New("chibi: empty PCM output")
	}
	opusBlob, err := p.encoder.EncodeFloat32_24kMono(samples, gain)
	if err != nil {
		return nil, fmt.Errorf("chibi opus encode: %w", err)
	}
	if sink := metricsSinkFromContext(ctx); sink != nil {
		sink.SynthMs = p.nowFn().Sub(synthStart).Milliseconds()
	}
	return opusBlob, nil
}

func resolveChibiVoiceIndex(voices []string, want string) int {
	target := strings.ToLower(strings.TrimSpace(want))
	for i, v := range voices {
		if strings.ToLower(strings.TrimSpace(v)) == target {
			return i
		}
	}
	for i, v := range voices {
		if strings.ToLower(strings.TrimSpace(v)) == DefaultChibiVoiceID {
			return i
		}
	}
	return 0
}

func (p *ChibiProvider) ensureLoaded(ctx context.Context) (chibiEngine, func(chibiEngine, bool), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, errors.New("chibi: provider is closed")
	}
	if p.engine != nil {
		eng := p.engine
		p.inFlight++
		p.lastActivity = p.nowFn()
		p.unloadPending = false
		p.cancelStopTimerLocked()
		p.mu.Unlock()
		return eng, p.releaseEngine, nil
	}
	p.mu.Unlock()

	ch := p.loadSF.DoChan("load", func() (any, error) {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, errors.New("chibi: provider is closed")
		}
		if p.engine != nil {
			eng := p.engine
			p.mu.Unlock()
			return eng, nil
		}
		p.mu.Unlock()

		// Invoke single-engine mutual exclusion hook outside p.mu to prevent cross-provider deadlocks.
		if p.beforeLoad != nil {
			p.beforeLoad(context.Background())
		}

		eng, err := p.opener(p.ttsPath, p.yomiPath, p.wordsPath)
		if err != nil {
			return nil, err
		}

		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = eng.Close()
			return nil, errors.New("chibi: provider is closed")
		}
		if p.engine != nil {
			existing := p.engine
			p.mu.Unlock()
			_ = eng.Close()
			return existing, nil
		}
		p.engine = eng
		p.lastActivity = p.nowFn()
		p.unloadPending = false
		p.resetIdleTimerLocked()
		p.mu.Unlock()
		p.logger.Info("chibi models mapped on demand",
			slog.Int("sample_rate", eng.SampleRate()),
			slog.Int("voices", len(eng.Voices())),
		)
		return eng, nil
	})

	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, nil, res.Err
		}
	}

	p.mu.Lock()
	if p.closed || p.engine == nil {
		p.mu.Unlock()
		return nil, nil, errors.New("chibi: engine unloaded during startup")
	}
	eng := p.engine
	p.inFlight++
	p.lastActivity = p.nowFn()
	p.unloadPending = false
	p.cancelStopTimerLocked()
	p.mu.Unlock()
	return eng, p.releaseEngine, nil
}

func (p *ChibiProvider) releaseEngine(eng chibiEngine, hadActivity bool) {
	var toClose chibiEngine
	p.mu.Lock()
	if p.inFlight > 0 {
		p.inFlight--
	}
	if p.engine == eng {
		if hadActivity {
			p.lastActivity = p.nowFn()
		}
		if p.unloadPending && p.inFlight == 0 {
			toClose = p.engine
			p.engine = nil
			p.unloadPending = false
			p.cancelIdleTimerLocked()
			p.cancelStopTimerLocked()
		} else if hadActivity && !p.unloadPending {
			p.resetIdleTimerLocked()
		}
	}
	p.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
		p.logger.Info("chibi models unmapped")
	}
}

func (p *ChibiProvider) resetIdleTimerLocked() {
	if p.idleTTL <= 0 || p.closed || p.engine == nil {
		return
	}
	if p.idleTimer != nil {
		p.idleTimer.Stop()
	}
	p.idleGen++
	gen := p.idleGen
	p.idleTimer = time.AfterFunc(p.idleTTL, func() {
		p.unloadIfIdleGen(gen)
	})
}

func (p *ChibiProvider) cancelIdleTimerLocked() {
	p.idleGen++
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
}

func (p *ChibiProvider) cancelStopTimerLocked() {
	p.stopGen++
	if p.stopTimer != nil {
		p.stopTimer.Stop()
		p.stopTimer = nil
	}
}

func (p *ChibiProvider) unloadIfIdleGen(gen uint64) {
	var toClose chibiEngine
	p.mu.Lock()
	if p.idleGen != gen || p.engine == nil {
		p.mu.Unlock()
		return
	}
	p.idleTimer = nil
	if p.inFlight > 0 {
		p.unloadPending = true
		p.mu.Unlock()
		return
	}
	toClose = p.engine
	p.engine = nil
	p.unloadPending = false
	p.cancelStopTimerLocked()
	p.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
		p.logger.Info("chibi models unmapped after idle TTL")
	}
}

func (p *ChibiProvider) unloadIfStopGen(gen uint64) {
	var toClose chibiEngine
	p.mu.Lock()
	if p.stopGen != gen || p.engine == nil {
		p.mu.Unlock()
		return
	}
	p.stopTimer = nil
	if p.inFlight > 0 {
		p.unloadPending = true
		p.mu.Unlock()
		return
	}
	toClose = p.engine
	p.engine = nil
	p.unloadPending = false
	p.cancelIdleTimerLocked()
	p.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
		p.logger.Info("chibi models unmapped after zero active voice channels")
	}
}

// ScheduleUnload schedules unmapping Chibi models (or stopping chibi-worker) after StopGrace.
func (p *ChibiProvider) ScheduleUnload() {
	if p == nil {
		return
	}
	if p.supervisor != nil {
		p.supervisor.ScheduleStop()
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.engine == nil {
		return
	}
	if p.stopTimer != nil {
		p.stopTimer.Stop()
	}
	p.stopGen++
	gen := p.stopGen
	p.stopTimer = time.AfterFunc(p.stopGrace, func() {
		p.unloadIfStopGen(gen)
	})
}

// CancelScheduledUnload cancels a pending zero-VC unload timer (called when joining a VC).
func (p *ChibiProvider) CancelScheduledUnload() {
	if p == nil {
		return
	}
	if p.supervisor != nil {
		p.supervisor.CancelScheduledStop()
		return
	}
	p.mu.Lock()
	p.cancelStopTimerLocked()
	p.mu.Unlock()
}

// UnloadNow immediately unmaps Chibi models (or stops chibi-worker) if idle, or defers until in-flight calls complete.
func (p *ChibiProvider) UnloadNow() {
	if p == nil {
		return
	}
	if p.supervisor != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = p.supervisor.TryStopIfRunning(ctx)
		return
	}
	var toClose chibiEngine
	p.mu.Lock()
	p.cancelIdleTimerLocked()
	p.cancelStopTimerLocked()
	if p.engine != nil {
		if p.inFlight > 0 {
			p.unloadPending = true
		} else {
			toClose = p.engine
			p.engine = nil
			p.unloadPending = false
		}
	}
	p.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
		p.logger.Info("chibi models unmapped")
	}
}

// TryUnloadIfIdleFor immediately unmaps Chibi models (or stops chibi-worker) only when loaded,
// idle (no in-flight calls), and unused for at least minIdle.
func (p *ChibiProvider) TryUnloadIfIdleFor(minIdle time.Duration) bool {
	if p == nil {
		return false
	}
	if p.supervisor != nil {
		if !p.supervisor.IsRunning() {
			return false
		}
		p.mu.Lock()
		if p.inFlight > 0 || (minIdle > 0 && !p.lastActivity.IsZero() && p.nowFn().Sub(p.lastActivity) < minIdle) {
			p.mu.Unlock()
			return false
		}
		p.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if p.supervisor.TryStopIfRunning(ctx) {
			p.logger.Info("chibi-worker stopped for single-engine mode")
			return true
		}
		return false
	}
	var toClose chibiEngine
	p.mu.Lock()
	if p.engine == nil || p.inFlight > 0 {
		p.mu.Unlock()
		return false
	}
	if minIdle > 0 && !p.lastActivity.IsZero() && p.nowFn().Sub(p.lastActivity) < minIdle {
		p.mu.Unlock()
		return false
	}
	toClose = p.engine
	p.engine = nil
	p.unloadPending = false
	p.cancelIdleTimerLocked()
	p.cancelStopTimerLocked()
	p.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
		p.logger.Info("chibi models unmapped for single-engine mode")
		return true
	}
	return false
}

// ScheduleIdleStop implements IdleManagedProvider.
func (p *ChibiProvider) ScheduleIdleStop(_ context.Context) {
	p.ScheduleUnload()
}

// CancelIdleStop implements IdleManagedProvider.
func (p *ChibiProvider) CancelIdleStop() {
	p.CancelScheduledUnload()
}

// TryEvictIfIdleFor implements EvictableEngine without waking unloaded models.
func (p *ChibiProvider) TryEvictIfIdleFor(_ context.Context, minIdle time.Duration) bool {
	return p.TryUnloadIfIdleFor(minIdle)
}

var (
	_ IdleManagedProvider = (*ChibiProvider)(nil)
	_ EvictableEngine     = (*ChibiProvider)(nil)
)

// Close marks the provider closed, stops chibi-worker (or unmaps in-process models),
// and closes its OpusEncoder if owned by this provider.
func (p *ChibiProvider) Close() error {
	if p == nil {
		return nil
	}
	var errs []error
	if p.supervisor != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.supervisor.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
		cancel()
	}
	var toClose chibiEngine
	p.mu.Lock()
	p.closed = true
	p.cancelIdleTimerLocked()
	p.cancelStopTimerLocked()
	if p.engine != nil {
		if p.inFlight > 0 {
			p.unloadPending = true
		} else {
			toClose = p.engine
			p.engine = nil
			p.unloadPending = false
		}
	}
	p.mu.Unlock()

	if toClose != nil {
		if err := toClose.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if p.ownsEncoder {
		if cl, ok := p.encoder.(io.Closer); ok {
			if err := cl.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
