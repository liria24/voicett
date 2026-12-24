package main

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
	defaultModelsDir  = "/var/lib/chibi"
	defaultTTSFile    = "chibi-tts-int8.gguf"
	defaultYomiFile   = "chibi-yomi-int8.gguf"
	defaultWordsFile  = "words.tsv"
	defaultSocketMode = os.FileMode(0o600)
	defaultIdleTTL    = 20 * time.Second

	maxRequestBodyBytes  = 8 * 1024
	maxTextRunes         = 100
	maxTextBytes         = 1024
	maxBufferedOpusBytes = 64 * 1024

	serverReadHeaderTimeout = 5 * time.Second
	serverReadTimeout       = 10 * time.Second
	serverWriteTimeout      = 60 * time.Second
	serverIdleTimeout       = 30 * time.Second

	minSpeedScale = 0.50
	maxSpeedScale = 2.00
	minPitchScale = -6.0
	maxPitchScale = 6.0
	minVolumeGain = 0.0
	maxVolumeGain = 2.0
)

type chibiWorkerEngine interface {
	SynthesizeStream(
		voiceID string,
		text string,
		speed float64,
		pitchSemitones float64,
		gain float64,
		startResponse func(),
		writeChunk func([]byte) error,
	) error
	Close() error
}

type workerConfig struct {
	SocketPath string
	SocketMode os.FileMode
	TTSPath    string
	YomiPath   string
	WordsPath  string
	IdleTTL    time.Duration
	WatchStdin bool
	LogLevel   slog.Level
}

func loadWorkerConfig() (workerConfig, error) {
	sockPath := strings.TrimSpace(os.Getenv("CHIBI_UNIX_SOCKET"))
	if sockPath == "" {
		return workerConfig{}, errors.New("CHIBI_UNIX_SOCKET is required")
	}

	sockMode := defaultSocketMode
	if raw := strings.TrimSpace(os.Getenv("CHIBI_UNIX_SOCKET_MODE")); raw != "" {
		parsed, err := strconv.ParseUint(raw, 8, 32)
		if err != nil {
			return workerConfig{}, fmt.Errorf("invalid CHIBI_UNIX_SOCKET_MODE %q: %w", raw, err)
		}
		sockMode = os.FileMode(parsed) & os.ModePerm
	}

	idleTTL := defaultIdleTTL
	if raw := strings.TrimSpace(os.Getenv("CHIBI_IDLE_EXIT_TTL")); raw != "" {
		var d time.Duration
		if secs, err := strconv.Atoi(raw); err == nil {
			d = time.Duration(secs) * time.Second
		} else {
			d, err = time.ParseDuration(raw)
			if err != nil {
				return workerConfig{}, fmt.Errorf("invalid CHIBI_IDLE_EXIT_TTL %q: %w", raw, err)
			}
		}
		if d <= 0 {
			return workerConfig{}, fmt.Errorf("invalid CHIBI_IDLE_EXIT_TTL %q: must be positive", raw)
		}
		idleTTL = d
	}

	watchStdin := false
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CHIBI_WATCH_STDIN"))) {
	case "1", "true", "yes", "on":
		watchStdin = true
	}

	lvl := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CHIBI_LOG_LEVEL"))) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}

	modelsDir := cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_MODELS_DIR")), defaultModelsDir)
	ttsFile := cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_TTS_MODEL_FILE")), defaultTTSFile)
	yomiFile := cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_YOMI_MODEL_FILE")), defaultYomiFile)
	wordsFile := cmp.Or(strings.TrimSpace(os.Getenv("CHIBI_WORDS_FILE")), defaultWordsFile)
	wordsPath := ""
	if wordsFile != "" && !strings.EqualFold(wordsFile, "none") {
		wordsPath = filepath.Join(modelsDir, wordsFile)
	}

	return workerConfig{
		SocketPath: sockPath,
		SocketMode: sockMode,
		TTSPath:    filepath.Join(modelsDir, ttsFile),
		YomiPath:   filepath.Join(modelsDir, yomiFile),
		WordsPath:  wordsPath,
		IdleTTL:    idleTTL,
		WatchStdin: watchStdin,
		LogLevel:   lvl,
	}, nil
}

type ttsRequest struct {
	Text       string  `json:"text"`
	VoiceID    string  `json:"voice_id"`
	SpeedScale float64 `json:"speed_scale"`
	PitchScale float64 `json:"pitch_scale"`
	VolumeGain float64 `json:"volume_gain"`
}

type unloadRequest struct {
	All          bool `json:"all"`
	ExitWhenIdle bool `json:"exit_when_idle"`
}

type workerServer struct {
	engine      chibiWorkerEngine
	idleTTL     time.Duration
	logger      *slog.Logger
	nowFn       func() time.Time
	triggerExit func()

	draining     atomic.Bool
	inFlightMu   sync.Mutex
	inFlight     int
	lastActivity time.Time
	idleTimer    *time.Timer
	idleTimerGen uint64
}

func newWorkerServer(engine chibiWorkerEngine, idleTTL time.Duration, logger *slog.Logger, triggerExit func()) *workerServer {
	if logger == nil {
		logger = slog.Default()
	}
	if triggerExit == nil {
		triggerExit = func() {}
	}
	return &workerServer{
		engine:       engine,
		idleTTL:      idleTTL,
		logger:       logger,
		nowFn:        time.Now,
		triggerExit:  triggerExit,
		lastActivity: time.Now(),
	}
}

func (s *workerServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /v1/prewarm", s.handlePrewarm)
	mux.HandleFunc("POST /v1/tts", s.handleTTS)
	mux.HandleFunc("POST /v1/unload", s.handleUnload)
	return mux
}

func (s *workerServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if s.draining.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"worker_draining"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (s *workerServer) handlePrewarm(w http.ResponseWriter, _ *http.Request) {
	s.inFlightMu.Lock()
	if s.draining.Load() {
		s.inFlightMu.Unlock()
		w.Header().Set("Connection", "close")
		writeJSONError(w, http.StatusServiceUnavailable, "worker_draining", "worker is draining")
		return
	}
	s.lastActivity = s.nowFn()
	if s.inFlight == 0 {
		s.armIdleTimerLocked()
	}
	s.inFlightMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (s *workerServer) handleTTS(w http.ResponseWriter, r *http.Request) {
	if s.draining.Load() {
		w.Header().Set("Connection", "close")
		writeJSONError(w, http.StatusServiceUnavailable, "worker_draining", "worker is draining")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "failed to read request body")
		return
	}
	if len(body) > maxRequestBodyBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds 8 KiB limit")
		return
	}

	var req ttsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "invalid JSON payload")
		return
	}

	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeJSONError(w, http.StatusBadRequest, "empty_text", "text must not be empty")
		return
	}
	if utf8.RuneCountInString(text) > maxTextRunes || len(text) > maxTextBytes {
		writeJSONError(w, http.StatusBadRequest, "text_too_long", "text exceeds length limit")
		return
	}

	voiceID := strings.ToLower(strings.TrimSpace(req.VoiceID))
	speed := clampFloat(req.SpeedScale, minSpeedScale, maxSpeedScale, 1.0)
	pitch := clampFloat(req.PitchScale, minPitchScale, maxPitchScale, 0.0)
	gain := clampFloat(req.VolumeGain, minVolumeGain, maxVolumeGain, 0.40)

	s.inFlightMu.Lock()
	if s.draining.Load() {
		s.inFlightMu.Unlock()
		w.Header().Set("Connection", "close")
		writeJSONError(w, http.StatusServiceUnavailable, "worker_draining", "worker is draining")
		return
	}
	s.inFlight++
	s.lastActivity = s.nowFn()
	s.stopIdleTimerLocked()
	s.inFlightMu.Unlock()
	defer func() {
		s.inFlightMu.Lock()
		if s.inFlight > 0 {
			s.inFlight--
		}
		s.lastActivity = s.nowFn()
		if s.inFlight == 0 && !s.draining.Load() {
			s.armIdleTimerLocked()
		}
		s.inFlightMu.Unlock()
	}()

	flusher, _ := w.(http.Flusher)
	var buffered bytes.Buffer
	streamed := false
	flushHeaders := func() {
		streamed = true
		w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	}
	err = s.engine.SynthesizeStream(
		voiceID,
		text,
		speed,
		pitch,
		gain,
		nil,
		func(chunk []byte) error {
			if len(chunk) == 0 {
				return nil
			}
			if !streamed {
				if buffered.Len()+len(chunk) <= maxBufferedOpusBytes {
					_, _ = buffered.Write(chunk)
					return nil
				}
				flushHeaders()
				if buffered.Len() > 0 {
					if _, wErr := w.Write(buffered.Bytes()); wErr != nil {
						return wErr
					}
					buffered.Reset()
				}
			}
			if _, wErr := w.Write(chunk); wErr != nil {
				return wErr
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		},
	)
	if err != nil {
		if !streamed {
			s.logger.Error("chibi-worker synthesis failed", slog.Any("err", err))
			writeJSONError(w, http.StatusInternalServerError, "synthesis_failed", "speech synthesis failed")
		} else {
			s.logger.Warn("chibi-worker streaming interrupted", slog.Any("err", err))
		}
		return
	}
	if !streamed {
		w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(buffered.Len()))
		w.WriteHeader(http.StatusOK)
		if buffered.Len() > 0 {
			_, _ = w.Write(buffered.Bytes())
		}
	}
}

func (s *workerServer) handleUnload(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "failed to read request body")
		return
	}
	if len(body) > maxRequestBodyBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds 8 KiB limit")
		return
	}
	var req unloadRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", "invalid JSON payload")
			return
		}
	}

	if req.ExitWhenIdle {
		s.inFlightMu.Lock()
		s.draining.Store(true)
		s.stopIdleTimerLocked()
		s.inFlightMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"exiting":true}`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		go s.triggerExit()
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"exiting":false}`))
}

func (s *workerServer) armIdleTimerLocked() {
	if s.idleTTL <= 0 || s.draining.Load() {
		return
	}
	s.stopIdleTimerLocked()
	gen := s.idleTimerGen
	s.idleTimer = time.AfterFunc(s.idleTTL, func() {
		s.onIdleTimerFired(gen)
	})
}

func (s *workerServer) onIdleTimerFired(gen uint64) {
	s.inFlightMu.Lock()
	if s.idleTimerGen != gen || s.draining.Load() || s.inFlight > 0 {
		s.inFlightMu.Unlock()
		return
	}
	if rem := s.idleTTL - s.nowFn().Sub(s.lastActivity); rem > 0 {
		s.idleTimer = time.AfterFunc(rem, func() {
			s.onIdleTimerFired(gen)
		})
		s.inFlightMu.Unlock()
		return
	}
	s.draining.Store(true)
	s.idleTimer = nil
	s.inFlightMu.Unlock()
	s.triggerExit()
}

func (s *workerServer) stopIdleTimerLocked() {
	s.idleTimerGen++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
}

func (s *workerServer) startIdleTimer() {
	s.inFlightMu.Lock()
	if s.inFlight == 0 && !s.draining.Load() {
		s.armIdleTimerLocked()
	}
	s.inFlightMu.Unlock()
}

func (s *workerServer) stopIdleTimer() {
	s.inFlightMu.Lock()
	s.stopIdleTimerLocked()
	s.inFlightMu.Unlock()
}

func (s *workerServer) shouldIdleExit() bool {
	if s.idleTTL <= 0 {
		return false
	}
	s.inFlightMu.Lock()
	defer s.inFlightMu.Unlock()
	if s.inFlight > 0 {
		return false
	}
	return s.nowFn().Sub(s.lastActivity) >= s.idleTTL
}

func clampFloat(v, minV, maxV, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func writeJSONError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":  code,
		"detail": detail,
	})
}

func newWorkerHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
}

func main() {
	cfg, err := loadWorkerConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "chibi-worker config error: %v\n", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	engine, err := openNativeEngine(cfg.TTSPath, cfg.YomiPath, cfg.WordsPath)
	if err != nil {
		logger.Error("failed to open Chibi-TTS engine", slog.Any("err", err))
		os.Exit(1)
	}
	defer func() { _ = engine.Close() }()

	if err := os.MkdirAll(filepath.Dir(cfg.SocketPath), 0o700); err != nil {
		logger.Error("failed to create socket dir", slog.Any("err", err))
		os.Exit(1)
	}
	_ = os.Remove(cfg.SocketPath)

	ln, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		logger.Error("failed to listen on unix socket", slog.String("socket", cfg.SocketPath), slog.Any("err", err))
		os.Exit(1)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(cfg.SocketPath)
	}()
	if err := os.Chmod(cfg.SocketPath, cfg.SocketMode); err != nil {
		logger.Error("failed to chmod unix socket", slog.String("socket", cfg.SocketPath), slog.Any("err", err))
		os.Exit(1)
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() { close(stopCh) })
	}

	ws := newWorkerServer(engine, cfg.IdleTTL, logger, triggerStop)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-sigCh:
			ws.draining.Store(true)
			triggerStop()
		case <-stopCh:
		}
	}()

	if cfg.WatchStdin {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			ws.draining.Store(true)
			triggerStop()
		}()
	}

	ws.startIdleTimer()
	defer ws.stopIdleTimer()

	srv := newWorkerHTTPServer(ws.handler())
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("unix socket server error", slog.Any("err", err))
			triggerStop()
		}
	}()

	logger.Info("chibi-worker listening",
		slog.String("socket", cfg.SocketPath),
		slog.String("tts_model", cfg.TTSPath),
		slog.String("idle_ttl", cfg.IdleTTL.String()),
	)

	<-stopCh
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
