package workerkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	DefaultSocketMode = os.FileMode(0o600)

	MaxRequestBodyBytes  = 8 * 1024
	MaxTextRunes         = 100
	MaxTextBytes         = 1024
	MaxBufferedOpusBytes = 64 * 1024

	ServerReadHeaderTimeout = 5 * time.Second
	ServerReadTimeout       = 10 * time.Second
	ServerWriteTimeout      = 60 * time.Second
	ServerIdleTimeout       = 30 * time.Second
	ShutdownTimeout         = 5 * time.Second
)

// BaseConfig holds common Unix-domain-socket worker settings loaded from environment variables.
type BaseConfig struct {
	SocketPath string
	SocketMode os.FileMode
	IdleTTL    time.Duration
	WatchStdin bool
	LogLevel   slog.Level
}

// LoadBaseConfig parses <envPrefix>_UNIX_SOCKET, <envPrefix>_UNIX_SOCKET_MODE,
// <envPrefix>_IDLE_EXIT_TTL, <envPrefix>_WATCH_STDIN, and <envPrefix>_LOG_LEVEL.
func LoadBaseConfig(envPrefix string, defaultIdleTTL time.Duration) (BaseConfig, error) {
	sockEnv := envPrefix + "_UNIX_SOCKET"
	sockPath := strings.TrimSpace(os.Getenv(sockEnv))
	if sockPath == "" {
		return BaseConfig{}, fmt.Errorf("%s is required", sockEnv)
	}

	sockMode := DefaultSocketMode
	modeEnv := envPrefix + "_UNIX_SOCKET_MODE"
	if raw := strings.TrimSpace(os.Getenv(modeEnv)); raw != "" {
		parsed, err := strconv.ParseUint(raw, 8, 32)
		if err != nil {
			return BaseConfig{}, fmt.Errorf("invalid %s %q: %w", modeEnv, raw, err)
		}
		sockMode = os.FileMode(parsed) & os.ModePerm
	}

	idleTTL := defaultIdleTTL
	ttlEnv := envPrefix + "_IDLE_EXIT_TTL"
	if raw := strings.TrimSpace(os.Getenv(ttlEnv)); raw != "" {
		var d time.Duration
		if secs, err := strconv.Atoi(raw); err == nil {
			d = time.Duration(secs) * time.Second
		} else {
			d, err = time.ParseDuration(raw)
			if err != nil {
				return BaseConfig{}, fmt.Errorf("invalid %s %q: %w", ttlEnv, raw, err)
			}
		}
		if d <= 0 {
			return BaseConfig{}, fmt.Errorf("invalid %s %q: must be positive", ttlEnv, raw)
		}
		idleTTL = d
	}

	watchStdin := false
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envPrefix + "_WATCH_STDIN"))) {
	case "1", "true", "yes", "on":
		watchStdin = true
	}

	lvl := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envPrefix + "_LOG_LEVEL"))) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}

	return BaseConfig{
		SocketPath: sockPath,
		SocketMode: sockMode,
		IdleTTL:    idleTTL,
		WatchStdin: watchStdin,
		LogLevel:   lvl,
	}, nil
}

// UnloadRequest is the JSON payload accepted by worker POST /v1/unload endpoints.
type UnloadRequest struct {
	All          bool `json:"all"`
	ExitWhenIdle bool `json:"exit_when_idle"`
}

// Lifecycle manages draining state, in-flight request tracking, and the event-driven idle timer
// shared across UDS TTS workers.
type Lifecycle struct {
	idleTTL     time.Duration
	triggerExit func()

	draining     atomic.Bool
	mu           sync.Mutex
	nowFn        func() time.Time
	inFlight     int
	lastActivity time.Time
	idleTimer    *time.Timer
	idleTimerGen uint64
}

// NewLifecycle creates a Lifecycle initialized to the current wall clock.
func NewLifecycle(idleTTL time.Duration, triggerExit func()) *Lifecycle {
	if triggerExit == nil {
		triggerExit = func() {}
	}
	return &Lifecycle{
		idleTTL:      idleTTL,
		triggerExit:  triggerExit,
		nowFn:        time.Now,
		lastActivity: time.Now(),
	}
}

// IsDraining reports whether the worker is shutting down and must reject new work.
func (l *Lifecycle) IsDraining() bool {
	return l.draining.Load()
}

// MarkDraining marks the worker as draining.
func (l *Lifecycle) MarkDraining() {
	l.draining.Store(true)
}

// SetClock overrides the clock and lastActivity timestamp for deterministic unit tests.
func (l *Lifecycle) SetClock(nowFn func() time.Time, lastActivity time.Time) {
	l.mu.Lock()
	if nowFn != nil {
		l.nowFn = nowFn
	}
	l.lastActivity = lastActivity
	l.mu.Unlock()
}

// IdleTimerState returns whether the idle timer is currently armed and its generation counter.
func (l *Lifecycle) IdleTimerState() (armed bool, gen uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.idleTimer != nil, l.idleTimerGen
}

// TryAcquire admits an in-flight request if the worker is not draining.
func (l *Lifecycle) TryAcquire() bool {
	l.mu.Lock()
	if l.draining.Load() {
		l.mu.Unlock()
		return false
	}
	l.inFlight++
	l.lastActivity = l.nowFn()
	l.stopIdleTimerLocked()
	l.mu.Unlock()
	return true
}

// Release completes an in-flight request and re-arms the idle timer when idle.
func (l *Lifecycle) Release() {
	l.mu.Lock()
	if l.inFlight > 0 {
		l.inFlight--
	}
	l.lastActivity = l.nowFn()
	if l.inFlight == 0 && !l.draining.Load() {
		l.armIdleTimerLocked()
	}
	l.mu.Unlock()
}

// TouchActivity refreshes lastActivity and re-arms the idle timer if idle.
// Returns false if the worker is already draining.
func (l *Lifecycle) TouchActivity() bool {
	l.mu.Lock()
	if l.draining.Load() {
		l.mu.Unlock()
		return false
	}
	l.lastActivity = l.nowFn()
	if l.inFlight == 0 {
		l.armIdleTimerLocked()
	}
	l.mu.Unlock()
	return true
}

// BeginExitDrain atomically marks draining and cancels any pending idle timer.
func (l *Lifecycle) BeginExitDrain() {
	l.mu.Lock()
	l.draining.Store(true)
	l.stopIdleTimerLocked()
	l.mu.Unlock()
}

// TriggerExit invokes the configured shutdown callback.
func (l *Lifecycle) TriggerExit() {
	l.triggerExit()
}

func (l *Lifecycle) armIdleTimerLocked() {
	if l.idleTTL <= 0 || l.draining.Load() {
		return
	}
	l.stopIdleTimerLocked()
	gen := l.idleTimerGen
	l.idleTimer = time.AfterFunc(l.idleTTL, func() {
		l.onIdleTimerFired(gen)
	})
}

func (l *Lifecycle) onIdleTimerFired(gen uint64) {
	l.mu.Lock()
	if l.idleTimerGen != gen || l.draining.Load() || l.inFlight > 0 {
		l.mu.Unlock()
		return
	}
	if rem := l.idleTTL - l.nowFn().Sub(l.lastActivity); rem > 0 {
		l.idleTimer = time.AfterFunc(rem, func() {
			l.onIdleTimerFired(gen)
		})
		l.mu.Unlock()
		return
	}
	l.draining.Store(true)
	l.idleTimer = nil
	l.mu.Unlock()
	l.triggerExit()
}

func (l *Lifecycle) stopIdleTimerLocked() {
	l.idleTimerGen++
	if l.idleTimer != nil {
		l.idleTimer.Stop()
		l.idleTimer = nil
	}
}

// StartIdleTimer arms the event-driven idle timer if the worker is idle and not draining.
func (l *Lifecycle) StartIdleTimer() {
	l.mu.Lock()
	if l.inFlight == 0 && !l.draining.Load() {
		l.armIdleTimerLocked()
	}
	l.mu.Unlock()
}

// StopIdleTimer disarms the idle timer.
func (l *Lifecycle) StopIdleTimer() {
	l.mu.Lock()
	l.stopIdleTimerLocked()
	l.mu.Unlock()
}

// CommonRoutesOptions configures routes registered by RegisterCommonRoutes.
type CommonRoutesOptions struct {
	EnablePrewarm bool
	HandleTTS     http.HandlerFunc
	OnUnloadAll   func()
}

// RegisterCommonRoutes wires GET /health, optional POST /v1/prewarm, POST /v1/tts, and POST /v1/unload.
func RegisterCommonRoutes(mux *http.ServeMux, lc *Lifecycle, opts CommonRoutesOptions) {
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		HandleHealth(lc, w, r)
	})
	if opts.EnablePrewarm {
		mux.HandleFunc("POST /v1/prewarm", func(w http.ResponseWriter, r *http.Request) {
			HandlePrewarm(lc, w, r)
		})
	}
	if opts.HandleTTS != nil {
		mux.HandleFunc("POST /v1/tts", opts.HandleTTS)
	}
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		HandleUnload(lc, opts.OnUnloadAll, w, r)
	})
}

// ValidateTTSText checks non-empty text within MaxTextRunes / MaxTextBytes, writing a 400 JSON error on failure.
func ValidateTTSText(w http.ResponseWriter, text string) bool {
	if text == "" {
		WriteJSONError(w, http.StatusBadRequest, "empty_text", "text must not be empty")
		return false
	}
	if utf8.RuneCountInString(text) > MaxTextRunes || len(text) > MaxTextBytes {
		WriteJSONError(w, http.StatusBadRequest, "text_too_long", "text exceeds length limit")
		return false
	}
	return true
}

// FinishOpusResponse finalizes an OpusResponseWriter or logs/writes a 500 JSON error if synthesis failed.
func FinishOpusResponse(w http.ResponseWriter, ow *OpusResponseWriter, logger *slog.Logger, workerName string, err error) {
	if err != nil {
		if !ow.Streamed() {
			logger.Error(workerName+" synthesis failed", slog.Any("err", err))
			WriteJSONError(w, http.StatusInternalServerError, "synthesis_failed", "speech synthesis failed")
		} else {
			logger.Warn(workerName+" streaming interrupted", slog.Any("err", err))
		}
		return
	}
	ow.Finish()
}

// HandleHealth serves GET /health for UDS workers.
func HandleHealth(lc *Lifecycle, w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if lc.IsDraining() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"worker_draining"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// HandlePrewarm serves POST /v1/prewarm for UDS workers.
func HandlePrewarm(lc *Lifecycle, w http.ResponseWriter, _ *http.Request) {
	if !lc.TouchActivity() {
		WriteDrainingError(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// HandleUnload serves POST /v1/unload for UDS workers.
// When req.All is true and onUnloadAll is non-nil, onUnloadAll is called.
// The worker drains and triggers exit ONLY when req.ExitWhenIdle is true.
func HandleUnload(lc *Lifecycle, onUnloadAll func(), w http.ResponseWriter, r *http.Request) {
	var req UnloadRequest
	if !ReadJSONBody(w, r, &req, true) {
		return
	}

	if req.All && onUnloadAll != nil {
		onUnloadAll()
	}

	if req.ExitWhenIdle {
		lc.BeginExitDrain()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"exiting":true}`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go lc.TriggerExit()
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"exiting":false}`))
}

// ReadJSONBody reads up to MaxRequestBodyBytes from r.Body and decodes JSON into dst.
// On failure it writes an appropriate 400/413 JSON error response and returns false.
func ReadJSONBody(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBodyBytes+1))
	if err != nil {
		WriteJSONError(w, http.StatusBadRequest, "invalid_request", "failed to read request body")
		return false
	}
	if len(body) > MaxRequestBodyBytes {
		WriteJSONError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds 8 KiB limit")
		return false
	}
	if allowEmpty && len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, dst); err != nil {
		WriteJSONError(w, http.StatusBadRequest, "invalid_json", "invalid JSON payload")
		return false
	}
	return true
}

// WriteDrainingError responds with 503 worker_draining and Connection: close.
func WriteDrainingError(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	WriteJSONError(w, http.StatusServiceUnavailable, "worker_draining", "worker is draining")
}

// WriteJSONError writes a standard JSON error envelope.
func WriteJSONError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":  code,
		"detail": detail,
	})
}

// ClampFloat clamps v to [minV, maxV], substituting def for NaN/Inf.
func ClampFloat(v, minV, maxV, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return min(max(v, minV), maxV)
}

// OpusResponseWriter buffers small length-prefixed Opus responses (up to MaxBufferedOpusBytes)
// so they can be sent with an explicit Content-Length header, seamlessly falling back to
// flushed chunked streaming when larger responses exceed the buffer budget.
type OpusResponseWriter struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	buffered bytes.Buffer
	streamed bool
}

// NewOpusResponseWriter creates an OpusResponseWriter wrapping w.
func NewOpusResponseWriter(w http.ResponseWriter) *OpusResponseWriter {
	flusher, _ := w.(http.Flusher)
	return &OpusResponseWriter{
		w:       w,
		flusher: flusher,
	}
}

// Streamed reports whether response headers have already been flushed to the client.
func (ow *OpusResponseWriter) Streamed() bool {
	return ow.streamed
}

func (ow *OpusResponseWriter) flushHeaders() {
	ow.streamed = true
	ow.w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
	ow.w.Header().Set("Cache-Control", "no-store")
	ow.w.WriteHeader(http.StatusOK)
}

// WriteChunk accepts a chunk of LE32 length-prefixed Opus frames.
func (ow *OpusResponseWriter) WriteChunk(chunk []byte) error {
	if len(chunk) == 0 {
		return nil
	}
	if !ow.streamed {
		if ow.buffered.Len()+len(chunk) <= MaxBufferedOpusBytes {
			_, _ = ow.buffered.Write(chunk)
			return nil
		}
		ow.flushHeaders()
		if ow.buffered.Len() > 0 {
			if _, err := ow.w.Write(ow.buffered.Bytes()); err != nil {
				return err
			}
			ow.buffered.Reset()
		}
	}
	if _, err := ow.w.Write(chunk); err != nil {
		return err
	}
	if ow.flusher != nil {
		ow.flusher.Flush()
	}
	return nil
}

// Finish flushes any buffered response with an explicit Content-Length header.
func (ow *OpusResponseWriter) Finish() {
	if ow.streamed {
		return
	}
	ow.w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
	ow.w.Header().Set("Cache-Control", "no-store")
	ow.w.Header().Set("Content-Length", strconv.Itoa(ow.buffered.Len()))
	ow.w.WriteHeader(http.StatusOK)
	if ow.buffered.Len() > 0 {
		_, _ = ow.w.Write(ow.buffered.Bytes())
	}
}

// NewHTTPServer builds an *http.Server with standard worker timeout settings.
func NewHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: ServerReadHeaderTimeout,
		ReadTimeout:       ServerReadTimeout,
		WriteTimeout:      ServerWriteTimeout,
		IdleTimeout:       ServerIdleTimeout,
	}
}

// RunUnixServer prepares the Unix domain socket, wires SIGINT/SIGTERM and optional stdin EOF
// watchers, runs the event-driven idle timer, serves HTTP requests, and performs graceful shutdown.
func RunUnixServer(
	cfg BaseConfig,
	logger *slog.Logger,
	buildServer func(triggerStop func()) (http.Handler, *Lifecycle, error),
	onListening func(),
) error {
	if logger == nil {
		logger = slog.Default()
	}
	if err := os.MkdirAll(filepath.Dir(cfg.SocketPath), 0o700); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	_ = os.Remove(cfg.SocketPath)

	ln, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket %q: %w", cfg.SocketPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(cfg.SocketPath)
	}()
	if err := os.Chmod(cfg.SocketPath, cfg.SocketMode); err != nil {
		return fmt.Errorf("chmod unix socket %q: %w", cfg.SocketPath, err)
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() { close(stopCh) })
	}

	handler, lc, err := buildServer(triggerStop)
	if err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			lc.MarkDraining()
			triggerStop()
		case <-stopCh:
		}
	}()

	if cfg.WatchStdin {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			lc.MarkDraining()
			triggerStop()
		}()
	}

	lc.StartIdleTimer()
	defer lc.StopIdleTimer()

	srv := NewHTTPServer(handler)
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("unix socket server error", slog.Any("err", serveErr))
			triggerStop()
		}
	}()

	if onListening != nil {
		onListening()
	}

	<-stopCh
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	_ = srv.Shutdown(ctx)
	return nil
}
