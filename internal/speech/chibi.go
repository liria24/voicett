package speech

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
)

var errChibiWorkerUnavailable = errors.New("chibi: chibi-worker binary is not configured")

// ChibiConfig configures the lazy-loaded out-of-process Chibi-TTS + Chibi-Yomi provider.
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
	BeforeLoad     func(ctx context.Context)

	supervisor *ChibiSupervisor
	nowFn      func() time.Time
}

// ChibiProvider synthesizes Japanese speech using Chibi-TTS + Chibi-Yomi via the on-demand
// `chibi-worker` UDS subprocess, automatically exiting after idle TTL or zero active voice channels.
type ChibiProvider struct {
	sem        chan struct{}
	supervisor *ChibiSupervisor
	nowFn      func() time.Time
	logger     *slog.Logger

	mu            sync.Mutex
	inFlight      int
	synthInFlight int
	lastActivity  time.Time
	closed        bool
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
	nowFn := cfg.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	l := logger.With(slog.String("component", "speech-chibi"))
	sup := cfg.supervisor
	if sup == nil {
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
				l.Debug("chibi-worker binary not found; chibi provider unavailable", slog.String("worker_bin", wb))
			}
		}
	}

	if sup != nil && cfg.BeforeLoad != nil {
		sup.SetBeforeStart(cfg.BeforeLoad)
	}

	return &ChibiProvider{
		sem:        make(chan struct{}, maxConc),
		supervisor: sup,
		nowFn:      nowFn,
		logger:     l,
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

// Supervisor returns the managed ChibiSupervisor (nil when chibi-worker is not configured).
func (p *ChibiProvider) Supervisor() *ChibiSupervisor {
	if p == nil {
		return nil
	}
	return p.supervisor
}

// IsLoaded reports whether chibi-worker is currently running.
func (p *ChibiProvider) IsLoaded() bool {
	return p != nil && p.supervisor != nil && p.supervisor.IsRunning()
}

// IsBusy reports whether a Chibi synthesis call is currently in flight without waking the worker.
func (p *ChibiProvider) IsBusy() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	busy := p.synthInFlight > 0
	p.mu.Unlock()
	return busy
}

func (p *ChibiProvider) isClosed() bool {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	return closed
}

// Prewarm starts chibi-worker on demand without blocking on synthesis.
func (p *ChibiProvider) Prewarm(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.isClosed() {
		return errors.New("chibi: provider is closed")
	}
	if p.supervisor == nil {
		return errChibiWorkerUnavailable
	}
	return p.prewarmWorker(ctx)
}

// SynthesizeRaw synthesizes a single normalized text chunk into 4-byte LE length-prefixed 24 kHz Opus frames.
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

	if p.isClosed() {
		return nil, errors.New("chibi: provider is closed")
	}
	if p.supervisor == nil {
		return nil, errChibiWorkerUnavailable
	}
	return p.synthesizeViaWorker(ctx, text, norm)
}

// ScheduleUnload schedules stopping chibi-worker after StopGrace.
func (p *ChibiProvider) ScheduleUnload() {
	if p == nil || p.supervisor == nil {
		return
	}
	p.supervisor.ScheduleStop()
}

// CancelScheduledUnload cancels a pending zero-VC stop timer (called when joining a VC).
func (p *ChibiProvider) CancelScheduledUnload() {
	if p == nil || p.supervisor == nil {
		return
	}
	p.supervisor.CancelScheduledStop()
}

// UnloadNow immediately stops chibi-worker if running.
func (p *ChibiProvider) UnloadNow() {
	if p == nil || p.supervisor == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = p.supervisor.TryStopIfRunning(ctx)
}

// TryUnloadIfIdleFor immediately stops chibi-worker only when running, idle (no in-flight calls),
// and unused for at least minIdle.
func (p *ChibiProvider) TryUnloadIfIdleFor(minIdle time.Duration) bool {
	if p == nil || p.supervisor == nil || !p.supervisor.IsRunning() {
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

// ScheduleIdleStop implements IdleManagedProvider.
func (p *ChibiProvider) ScheduleIdleStop(_ context.Context) {
	p.ScheduleUnload()
}

// CancelIdleStop implements IdleManagedProvider.
func (p *ChibiProvider) CancelIdleStop() {
	p.CancelScheduledUnload()
}

// TryEvictIfIdleFor implements EvictableEngine without waking a stopped worker.
func (p *ChibiProvider) TryEvictIfIdleFor(_ context.Context, minIdle time.Duration) bool {
	return p.TryUnloadIfIdleFor(minIdle)
}

var (
	_ IdleManagedProvider = (*ChibiProvider)(nil)
	_ EvictableEngine     = (*ChibiProvider)(nil)
)

// Close marks the provider closed and shuts down chibi-worker if running.
func (p *ChibiProvider) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	if p.supervisor == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return p.supervisor.Shutdown(ctx)
}
