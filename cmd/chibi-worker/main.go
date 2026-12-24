package main

import (
	"cmp"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/workerkit"
)

const (
	defaultModelsDir = "/var/lib/chibi"
	defaultTTSFile   = "chibi-tts-int8.gguf"
	defaultYomiFile  = "chibi-yomi-int8.gguf"
	defaultWordsFile = "words.tsv"
	defaultIdleTTL   = 20 * time.Second

	maxTextRunes = workerkit.MaxTextRunes
	maxTextBytes = workerkit.MaxTextBytes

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
	workerkit.BaseConfig
	TTSPath   string
	YomiPath  string
	WordsPath string
}

func loadWorkerConfig() (workerConfig, error) {
	base, err := workerkit.LoadBaseConfig("CHIBI", defaultIdleTTL)
	if err != nil {
		return workerConfig{}, err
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
		BaseConfig: base,
		TTSPath:    filepath.Join(modelsDir, ttsFile),
		YomiPath:   filepath.Join(modelsDir, yomiFile),
		WordsPath:  wordsPath,
	}, nil
}

type ttsRequest struct {
	Text       string  `json:"text"`
	VoiceID    string  `json:"voice_id"`
	SpeedScale float64 `json:"speed_scale"`
	PitchScale float64 `json:"pitch_scale"`
	VolumeGain float64 `json:"volume_gain"`
}

type workerServer struct {
	engine    chibiWorkerEngine
	lifecycle *workerkit.Lifecycle
	logger    *slog.Logger
}

func newWorkerServer(engine chibiWorkerEngine, idleTTL time.Duration, logger *slog.Logger, triggerExit func()) *workerServer {
	if logger == nil {
		logger = slog.Default()
	}
	return &workerServer{
		engine:    engine,
		lifecycle: workerkit.NewLifecycle(idleTTL, triggerExit),
		logger:    logger,
	}
}

func (s *workerServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		workerkit.HandleHealth(s.lifecycle, w, r)
	})
	mux.HandleFunc("POST /v1/prewarm", func(w http.ResponseWriter, r *http.Request) {
		workerkit.HandlePrewarm(s.lifecycle, w, r)
	})
	mux.HandleFunc("POST /v1/tts", s.handleTTS)
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		workerkit.HandleUnload(s.lifecycle, nil, w, r)
	})
	return mux
}

func (s *workerServer) handleTTS(w http.ResponseWriter, r *http.Request) {
	if s.lifecycle.IsDraining() {
		workerkit.WriteDrainingError(w)
		return
	}

	var req ttsRequest
	if !workerkit.ReadJSONBody(w, r, &req, false) {
		return
	}

	text := strings.TrimSpace(req.Text)
	if text == "" {
		workerkit.WriteJSONError(w, http.StatusBadRequest, "empty_text", "text must not be empty")
		return
	}
	if utf8.RuneCountInString(text) > maxTextRunes || len(text) > maxTextBytes {
		workerkit.WriteJSONError(w, http.StatusBadRequest, "text_too_long", "text exceeds length limit")
		return
	}

	voiceID := strings.ToLower(strings.TrimSpace(req.VoiceID))
	speed := workerkit.ClampFloat(req.SpeedScale, minSpeedScale, maxSpeedScale, 1.0)
	pitch := workerkit.ClampFloat(req.PitchScale, minPitchScale, maxPitchScale, 0.0)
	gain := workerkit.ClampFloat(req.VolumeGain, minVolumeGain, maxVolumeGain, 0.40)

	if !s.lifecycle.TryAcquire() {
		workerkit.WriteDrainingError(w)
		return
	}
	defer s.lifecycle.Release()

	opusWriter := workerkit.NewOpusResponseWriter(w)
	err := s.engine.SynthesizeStream(
		voiceID,
		text,
		speed,
		pitch,
		gain,
		nil,
		opusWriter.WriteChunk,
	)
	if err != nil {
		if !opusWriter.Streamed() {
			s.logger.Error("chibi-worker synthesis failed", slog.Any("err", err))
			workerkit.WriteJSONError(w, http.StatusInternalServerError, "synthesis_failed", "speech synthesis failed")
		} else {
			s.logger.Warn("chibi-worker streaming interrupted", slog.Any("err", err))
		}
		return
	}
	opusWriter.Finish()
}

func newWorkerHTTPServer(handler http.Handler) *http.Server {
	return workerkit.NewHTTPServer(handler)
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

	err = workerkit.RunUnixServer(
		cfg.BaseConfig,
		logger,
		func(triggerStop func()) (http.Handler, *workerkit.Lifecycle, error) {
			ws := newWorkerServer(engine, cfg.IdleTTL, logger, triggerStop)
			return ws.handler(), ws.lifecycle, nil
		},
		func() {
			logger.Info("chibi-worker listening",
				slog.String("socket", cfg.SocketPath),
				slog.String("tts_model", cfg.TTSPath),
				slog.String("idle_ttl", cfg.IdleTTL.String()),
			)
		},
	)
	if err != nil {
		logger.Error("chibi-worker server failed", slog.Any("err", err))
		os.Exit(1)
	}
}
